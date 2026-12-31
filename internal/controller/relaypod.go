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
	"context"
	"fmt"
	"path"
	"slices"

	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// The claim template of each managed namespace, its one request, the relay
// Pod's container that runs voip-relay, where its init container installs
// voip-relay, and the directory of relay.ReadySocket: internal/relay would
// link state.db and CDI in here.
const (
	templateName   = "relay-endpoint"
	requestName    = "endpoint"
	relayContainer = "relay"
	relayBin       = "/opt/voip-relay/voip-relay"
	relayRunDir    = "/run/voip-relay"
)

// Annotations that record, for diagnosis only, the ledger a template was
// created with and the ledger write that admitted a relay Pod.
const (
	ledgerUIDAnnotation  = "dra.voip/ledger-uid"
	admittedByAnnotation = "dra.voip/admitted-by-ledger"
)

// RelayPod is what the relay Pods run.
type RelayPod struct {
	// RelayImage installs voip-relay, which runs in RTPengineImage.
	RelayImage, RTPengineImage string
	// DemoMedia starts RTPengine without ConfirmStart, for demos and tests only.
	DemoMedia bool
	// Rules is the chart's hash of the admission rules of relay Pods. The
	// ledger takes a new relay name only with the current hash.
	Rules string
	// Protocol is the version of voip-relay's messages to dra-voip-node.
	Protocol int
	// AcceptRTPengine is an RTPengine version the relays run without the CVE check.
	AcceptRTPengine string
	// Grace is the grace period, in seconds, of a relay Pod of protocol 2:
	// the bound of a drain that starts with SIGTERM.
	Grace int64
	// TolerationSeconds is how long the Pods stay on a node that is not
	// ready or cannot be reached before Kubernetes deletes them.
	TolerationSeconds int64
	// Tolerations are the Pods' further tolerations.
	Tolerations []corev1.Toleration
	// Resources are those of the container that runs RTPengine; its claim is
	// added to them.
	Resources corev1.ResourceRequirements
}

// pod is relay name in namespace ns, on one of nodes if any.
func (p RelayPod) pod(ns, name string, nodes []string, admittedBy string) *corev1.Pod {
	uid := int64(10001) // authority.RelayUID, which builds only on Linux
	run := []string{relayBin, "run"}
	if p.DemoMedia {
		run = append(run, "--demo-media")
	}
	// Protocol 1 is voip-relay's default, so its command stays G1's.
	if p.Protocol == 2 {
		run = append(run, "--protocol=2")
		// The relay drains on SIGTERM within the grace period.
		run = append(run, fmt.Sprintf("--termination-grace-period=%d", p.Grace))
	}
	if p.AcceptRTPengine != "" {
		run = append(run, "--accept-rtpengine-version="+p.AcceptRTPengine)
	}
	bin := corev1.VolumeMount{Name: "voip-relay", MountPath: path.Dir(relayBin)}
	res := p.Resources
	res.Claims = []corev1.ResourceClaim{{Name: requestName}}
	sc := &corev1.SecurityContext{AllowPrivilegeEscalation: new(false), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}}
	pod := &corev1.Pod{
		// Cluster autoscalers do not evict a relay Pod to scale a node down.
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: map[string]string{admittedByAnnotation: admittedBy,
			"cluster-autoscaler.kubernetes.io/safe-to-evict": "false", "karpenter.sh/do-not-disrupt": "true"}},
		Spec: corev1.PodSpec{
			HostNetwork: true, RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: new(false),
			SecurityContext: &corev1.PodSecurityContext{RunAsUser: &uid, RunAsGroup: &uid, RunAsNonRoot: new(true),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			// Of two that match a taint Kubernetes takes the first.
			Tolerations: append([]corev1.Toleration{
				{Key: corev1.TaintNodeNotReady, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &p.TolerationSeconds},
				{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &p.TolerationSeconds}}, p.Tolerations...),
			ResourceClaims: []corev1.PodResourceClaim{{Name: requestName, ResourceClaimTemplateName: new(templateName)}},
			Volumes: []corev1.Volume{{Name: "voip-relay", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "run", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			InitContainers: []corev1.Container{{Name: "install", Image: p.RelayImage, Command: []string{"voip-relay", "install", relayBin},
				VolumeMounts: []corev1.VolumeMount{bin}, SecurityContext: sc}},
			Containers: []corev1.Container{{Name: relayContainer, Image: p.RTPengineImage, Command: run,
				Resources:       res,
				VolumeMounts:    []corev1.VolumeMount{bin, {Name: "run", MountPath: relayRunDir}},
				ReadinessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{relayBin, "probe"}}}, PeriodSeconds: 2},
				SecurityContext: sc}},
		},
	}
	if p.Protocol == 2 {
		pod.Spec.TerminationGracePeriodSeconds = new(p.Grace)
	}
	if len(nodes) > 0 {
		pod.Spec.Affinity = nodeAffinity(nodes)
	}
	return pod
}

// nodeAffinity keeps a Pod on one of nodes.
func nodeAffinity(nodes []string) *corev1.Affinity {
	// One term for each node: a field requirement takes one value.
	terms := make([]corev1.NodeSelectorTerm, len(nodes))
	for i, n := range nodes {
		terms[i].MatchFields = []corev1.NodeSelectorRequirement{{Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpIn, Values: []string{n}}}
	}
	return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: terms}}}
}

// claimTemplate asks for one device of the chart's DeviceClass, named after
// the driver, with no tolerations and no admin access.
func claimTemplate(ns, ledgerUID string) *resourcev1.ResourceClaimTemplate {
	return &resourcev1.ResourceClaimTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: templateName, Namespace: ns, Annotations: map[string]string{ledgerUIDAnnotation: ledgerUID}},
		Spec: resourcev1.ResourceClaimTemplateSpec{Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{
			Requests: []resourcev1.DeviceRequest{{Name: requestName, Exactly: &resourcev1.ExactDeviceRequest{DeviceClassName: endpoint.DriverName}}}}}},
	}
}

// relayPodOf returns the Pod of re's Pod UID on re's node, in one of
// namespaces, once its relay container runs and while it is not being
// deleted. It does not wait for the Pod to be Ready, which the relay needs
// only as a candidate, after its set is registered.
func relayPodOf(ctx context.Context, pods typedcorev1.PodsGetter, namespaces []string, re *v1alpha1.RelayEpoch) (*corev1.Pod, error) {
	opts := metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("spec.nodeName", re.Spec.Node).String()}
	for _, ns := range namespaces {
		l, err := pods.Pods(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(l.Items, func(p corev1.Pod) bool { return string(p.UID) == re.Spec.PodUID })
		if i < 0 {
			continue
		}
		p := &l.Items[i]
		if p.DeletionTimestamp != nil {
			return nil, fmt.Errorf("relay Pod %s/%s is being deleted", ns, p.Name)
		}
		if !slices.ContainsFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
			return s.Name == relayContainer && s.State.Running != nil
		}) {
			return nil, fmt.Errorf("relay Pod %s/%s: container %s is not running", ns, p.Name, relayContainer)
		}
		return p, nil
	}
	return nil, fmt.Errorf("no Pod of UID %s on node %s", re.Spec.PodUID, re.Spec.Node)
}
