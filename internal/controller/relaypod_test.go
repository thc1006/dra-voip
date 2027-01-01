/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/relay"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// readyDir holds voip-relay's ready socket.
var readyDir = path.Dir(relay.ReadySocket)

var images = RelayPod{RelayImage: "relay@sha256:01", RTPengineImage: "rtpengine@sha256:02", Rules: "rules-1"}

func TestRelayPod(t *testing.T) {
	demo, p2, accept := images, images, images
	demo.DemoMedia, demo.TolerationSeconds = true, 60
	p2.Protocol, p2.Grace = 2, 600
	p2.Tolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
	p2.Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m")}
	accept.Protocol, accept.AcceptRTPengine, accept.Grace = 2, "12.5.1.31-1+deb13u1", 90
	for _, tc := range []struct {
		p     RelayPod
		nodes []string
		run   []string
	}{
		{images, nil, []string{relayBin, "run"}},
		{images, []string{}, []string{relayBin, "run"}},
		{demo, []string{"worker", "worker2"}, []string{relayBin, "run", "--demo-media"}},
		{p2, nil, []string{relayBin, "run", "--protocol=2", "--termination-grace-period=600"}},
		{accept, nil, []string{relayBin, "run", "--protocol=2", "--termination-grace-period=90", "--accept-rtpengine-version=12.5.1.31-1+deb13u1"}},
	} {
		pod := tc.p.pod("voip-ns1", "relay-1", tc.nodes, "u1/7")
		s := pod.Spec
		// A relay of protocol 2 drains on SIGTERM within its grace period.
		if g := s.TerminationGracePeriodSeconds; (g != nil) != (tc.p.Protocol == 2) || g != nil && *g != tc.p.Grace {
			t.Errorf("%v: grace period %v", tc.run, g)
		}
		var tol []corev1.Toleration
		for _, key := range []string{"node.kubernetes.io/not-ready", "node.kubernetes.io/unreachable"} {
			tol = append(tol, corev1.Toleration{Key: key, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &tc.p.TolerationSeconds})
		}
		tol = append(tol, tc.p.Tolerations...)
		if !reflect.DeepEqual(s.Tolerations, tol) {
			t.Errorf("%v: tolerations %+v, want %+v", tc.run, s.Tolerations, tol)
		}
		relay, install := s.Containers[0], s.InitContainers[0]
		switch {
		case pod.Name != "relay-1" || pod.Namespace != "voip-ns1" || !maps.Equal(pod.Annotations, map[string]string{admittedByAnnotation: "u1/7",
			"cluster-autoscaler.kubernetes.io/safe-to-evict": "false", "karpenter.sh/do-not-disrupt": "true"}):
			t.Errorf("%v: metadata %+v", tc.run, pod.ObjectMeta)
		// The scheduler allocates the claim, so neither nodeName nor a
		// schedulerName of its own.
		case s.NodeName != "" || s.SchedulerName != "" || !s.HostNetwork || s.RestartPolicy != corev1.RestartPolicyNever:
			t.Errorf("%v: spec %+v", tc.run, s)
		case s.AutomountServiceAccountToken == nil || *s.AutomountServiceAccountToken:
			t.Errorf("%v: automountServiceAccountToken %v, want false", tc.run, s.AutomountServiceAccountToken)
		case *s.SecurityContext.RunAsUser != 10001 || *s.SecurityContext.RunAsGroup != 10001:
			t.Errorf("%v: security %+v", tc.run, s.SecurityContext)
		case *s.ResourceClaims[0].ResourceClaimTemplateName != templateName || relay.Resources.Claims[0].Name != s.ResourceClaims[0].Name:
			t.Errorf("%v: claims %+v and %+v", tc.run, s.ResourceClaims, relay.Resources.Claims)
		case !maps.Equal(relay.Resources.Requests, tc.p.Resources.Requests):
			t.Errorf("%v: requests %v, want %v", tc.run, relay.Resources.Requests, tc.p.Resources.Requests)
		case install.Image != tc.p.RelayImage || !slices.Equal(install.Command, []string{"voip-relay", "install", relayBin}):
			t.Errorf("%v: init container %+v", tc.run, install)
		case relay.Image != tc.p.RTPengineImage || !slices.Equal(relay.Command, tc.run):
			t.Errorf("relay container %+v, want command %q", relay, tc.run)
		case relay.VolumeMounts[1].MountPath != readyDir:
			t.Errorf("%v: mounts %+v, want the run volume at %s", tc.run, relay.VolumeMounts, readyDir)
		case relay.ReadinessProbe.PeriodSeconds != 2:
			t.Errorf("%v: readiness probe %+v, want one every 2 s", tc.run, relay.ReadinessProbe)
		}
		if len(tc.nodes) == 0 && s.Affinity != nil {
			t.Errorf("%v: affinity %+v, want none for nodes %#v", tc.run, s.Affinity, tc.nodes)
		}
		if len(tc.nodes) == 0 {
			continue
		}
		if got := nodesOf(t, pod); !slices.Equal(got, tc.nodes) {
			t.Errorf("%v: node affinity to %q, want %q", tc.run, got, tc.nodes)
		}
	}
}

// nodesOf returns the Node name of each term of p's required node affinity,
// which must be one metadata.name In requirement of one value.
func nodesOf(t *testing.T, p *corev1.Pod) []string {
	t.Helper()
	var names []string
	for _, term := range p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		f := term.MatchFields
		if len(term.MatchExpressions) > 0 || len(f) != 1 || f[0].Key != metav1.ObjectNameField || f[0].Operator != corev1.NodeSelectorOpIn || len(f[0].Values) != 1 {
			t.Fatalf("term %+v of %s, want one metadata.name In with one value", term, p.Name)
		}
		names = append(names, f[0].Values[0])
	}
	return names
}

// allowed is whether p's required node affinity lets it run on n: every
// requirement of one term holds, each an In on a label or on the name.
func allowed(p *corev1.Pod, n *corev1.Node) bool {
	fails := func(v string, r corev1.NodeSelectorRequirement) bool { return !slices.Contains(r.Values, v) }
	terms := p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	return slices.ContainsFunc(terms, func(t corev1.NodeSelectorTerm) bool {
		return !slices.ContainsFunc(t.MatchFields, func(r corev1.NodeSelectorRequirement) bool { return fails(n.Name, r) }) &&
			!slices.ContainsFunc(t.MatchExpressions, func(r corev1.NodeSelectorRequirement) bool { return fails(n.Labels[r.Key], r) })
	})
}

// A relay's nodes are Node names, also where the hostname label differs.
func TestRelayPodOnNodeName(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a.example", Labels: map[string]string{corev1.LabelHostname: "host-a"}}}
	for name, want := range map[string]bool{node.Name: true, "host-a": false} {
		if got := allowed(images.pod("voip-ns1", "relay-1", []string{name}, "u1/7"), node); got != want {
			t.Errorf("a relay of node %q may run on Node %s with hostname host-a: %v, want %v", name, node.Name, got, want)
		}
	}
}

func TestClaimTemplate(t *testing.T) {
	tmpl := claimTemplate("voip-ns1", "u1")
	r := tmpl.Spec.Spec.Devices.Requests
	if tmpl.Name != templateName || tmpl.Namespace != "voip-ns1" || tmpl.Annotations[ledgerUIDAnnotation] != "u1" || len(r) != 1 {
		t.Fatalf("template %+v", tmpl)
	}
	if e := r[0].Exactly; e == nil || e.DeviceClassName != "dra.voip" || len(e.Tolerations) > 0 || e.AdminAccess != nil || r[0].Name != requestName {
		t.Errorf("request %+v, want one device of dra.voip with no tolerations and no admin access", r[0])
	}
}

const (
	claimUID = "0f0e0d0c-0b0a-4908-8706-050403020100"
	podUID   = "11111111-2222-4333-8444-555555555555"
	epoch    = "00112233445566778899aabbccddeeff"
	block    = "ep-0123456789abcdef01234567"
)

// relayEpoch is the RelayEpoch of set 7 for claimUID and podUID on
// worker-a, in phase.
func relayEpoch(phase string) v1alpha1.RelayEpoch {
	return v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"},
		Spec:   v1alpha1.RelayEpochSpec{Node: "worker-a", Block: block, Incarnation: 1, ClaimUID: claimUID, PodUID: podUID, Epoch: epoch, SetID: 7},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: phase}}}
}

// runningPod is the relay Pod of podUID in voip-ns1, its relay container
// running.
func runningPod() *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", UID: podUID},
		Spec: corev1.PodSpec{NodeName: "worker-a"},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: relayContainer,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
}

// relayPodOf finds the relay Pod of the epoch's Pod UID only in the
// managed namespaces, while its relay container runs and it is not being
// deleted.
func TestRelayPodOf(t *testing.T) {
	deleting := runningPod()
	deleting.DeletionTimestamp = &metav1.Time{}
	other := runningPod()
	other.Name, other.UID = "relay-2", "99999999-2222-4333-8444-555555555555"
	unmanaged := runningPod()
	unmanaged.Namespace = "other"
	waiting := runningPod()
	waiting.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}
	for _, c := range []struct {
		name string
		pods []runtime.Object
		err  string
	}{
		{name: "running", pods: []runtime.Object{other, runningPod()}},
		{name: "no Pod", err: "no Pod of UID " + podUID + " on node worker-a"},
		{name: "Pod of another UID", pods: []runtime.Object{other}, err: "no Pod of UID " + podUID},
		{name: "Pod not managed", pods: []runtime.Object{unmanaged}, err: "no Pod of UID " + podUID},
		{name: "Pod being deleted", pods: []runtime.Object{deleting}, err: "relay Pod voip-ns1/relay-1 is being deleted"},
		{name: "relay not started", pods: []runtime.Object{waiting}, err: "relay Pod voip-ns1/relay-1: container relay is not running"},
	} {
		re := relayEpoch("Registrable")
		p, err := relayPodOf(t.Context(), fake.NewClientset(c.pods...).CoreV1(), []string{"voip-ns0", "voip-ns1"}, &re)
		if c.err == "" && (err != nil || p.UID != podUID) || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: relayPodOf = %v, %v; want the Pod of %s or %q", c.name, p, err, podUID, c.err)
		}
	}
}

// Every container of a relay Pod runs as a user other than root, without
// capabilities or a way to gain any.
func TestRelayPodSecurity(t *testing.T) {
	p := images.pod("voip-ns1", "relay-1", nil, "uid-1/1")
	sc := p.Spec.SecurityContext
	if sc == nil || sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot || sc.RunAsUser == nil || *sc.RunAsUser == 0 ||
		sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("securityContext of the Pod %+v", sc)
	}
	for _, c := range slices.Concat(p.Spec.InitContainers, p.Spec.Containers) {
		sc := c.SecurityContext
		if sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation ||
			sc.Capabilities == nil || !slices.Equal(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) || len(sc.Capabilities.Add) != 0 {
			t.Errorf("securityContext of %s %+v", c.Name, sc)
		}
	}
}
