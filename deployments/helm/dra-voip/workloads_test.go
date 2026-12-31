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

package chart

import (
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// With node.handover dra-voip-node knows its Pod, keeps its record in a
// volume of the Pod and is probed by the Pod's name. A later change of
// maxSurge leaves the Pods alone.
func TestDaemonSetHandover(t *testing.T) {
	const dir = "/run/dra-voip-pod"
	var before corev1.PodTemplateSpec // with node.handover and maxSurge 0
	for _, c := range []struct {
		on                 bool
		surge, unavailable string
	}{{false, "0", "1"}, {true, "0", "1"}, {true, "1", "0"}, {true, "10%", "0"}} {
		on, surge := c.on, c.surge
		args := []string{"--set", "witness.source=none", "--set", "node.handover=" + strconv.FormatBool(on),
			"--set", "node.updateStrategy.maxSurge=" + surge, "--set", "node.updateStrategy.maxUnavailable=" + c.unavailable}
		var ds appsv1.DaemonSet
		get(t, mustRender(t, args...), "DaemonSet", "dra-voip-node", &ds)
		if r := ds.Spec.UpdateStrategy.RollingUpdate; r == nil || r.MaxSurge == nil || *r.MaxSurge != intstr.Parse(surge) {
			t.Errorf("handover %v, maxSurge %s: rolling update %+v", on, surge, r)
		}
		if on && surge == "0" {
			before = ds.Spec.Template
		} else if on && !reflect.DeepEqual(ds.Spec.Template, before) {
			t.Errorf("maxSurge %s changes the Pod template", surge)
		}
		p := ds.Spec.Template.Spec
		c := p.Containers[0]
		if got := slices.Contains(c.Args, "--handover-dir="+dir); got != on {
			t.Errorf("handover %v, maxSurge %s: args %q", on, surge, c.Args)
		}
		if got := slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool {
			return e.Name == "POD_UID" && e.ValueFrom.FieldRef.FieldPath == "metadata.uid"
		}); got != on {
			t.Errorf("handover %v, maxSurge %s: env %+v", on, surge, c.Env)
		}
		probe := c.ReadinessProbe
		if on && (probe.Exec == nil || !slices.Equal(probe.Exec.Command, []string{"/usr/local/bin/dra-voip-node", "probe", "--handover-dir=" + dir})) || !on && probe.HTTPGet == nil {
			t.Errorf("handover %v, maxSurge %s: readiness probe %+v", on, surge, probe)
		}
		mounted := slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == "handover" && m.MountPath == dir })
		volume := slices.ContainsFunc(p.Volumes, func(v corev1.Volume) bool { return v.Name == "handover" && v.EmptyDir != nil })
		if mounted != on || volume != on {
			t.Errorf("handover %v, maxSurge %s: handover mounted %v, an emptyDir %v; want %v", on, surge, mounted, volume, on)
		}
	}
}

func TestDaemonSet(t *testing.T) {
	var ds appsv1.DaemonSet
	objs := mustRender(t, "--set", "witness.source=none", "--set", "managedNamespaces={relay-a,relay-b}")
	if ns := get(t, objs, "DaemonSet", "dra-voip-node", &ds); ns != namespace {
		t.Errorf("DaemonSet in %q, want %s", ns, namespace)
	}
	// At most one dra-voip-node per node, also during an upgrade.
	u := ds.Spec.UpdateStrategy
	if u.Type != appsv1.RollingUpdateDaemonSetStrategyType || u.RollingUpdate == nil || u.RollingUpdate.MaxSurge == nil ||
		*u.RollingUpdate.MaxSurge != intstr.FromInt32(0) || u.RollingUpdate.MaxUnavailable == nil ||
		*u.RollingUpdate.MaxUnavailable != intstr.FromInt32(1) {
		t.Errorf("update strategy %+v, want RollingUpdate with maxSurge 0 and maxUnavailable 1", u)
	}
	if ds.Spec.MinReadySeconds != 15 {
		t.Errorf("minReadySeconds %d, want 15", ds.Spec.MinReadySeconds)
	}
	// An older release's values keep maxSurge 0, which stays accepted.
	for _, surge := range []string{"0", "0%"} {
		var kept appsv1.DaemonSet
		get(t, mustRender(t, "--set", "witness.source=none", "--set", "node.updateStrategy.maxSurge="+surge), "DaemonSet", "dra-voip-node", &kept)
		if r := kept.Spec.UpdateStrategy.RollingUpdate; r == nil || r.MaxSurge == nil || *r.MaxSurge != intstr.FromInt32(0) {
			t.Errorf("rolling update %+v with node.updateStrategy.maxSurge=%s, want maxSurge 0", r, surge)
		}
	}
	var faster appsv1.DaemonSet
	get(t, mustRender(t, "--set", "witness.source=none", "--set", "node.updateStrategy.maxUnavailable=25%"), "DaemonSet", "dra-voip-node", &faster)
	if r := faster.Spec.UpdateStrategy.RollingUpdate; r == nil || r.MaxUnavailable == nil || *r.MaxUnavailable != intstr.FromString("25%") {
		t.Errorf("rolling update %+v with node.updateStrategy.maxUnavailable=25%%, want maxUnavailable 25%%", r)
	}
	p := ds.Spec.Template.Spec
	if !p.HostNetwork || !p.HostPID || p.PriorityClassName != "system-node-critical" || p.ServiceAccountName != "dra-voip-node" {
		t.Errorf("hostNetwork %v, hostPID %v, priorityClassName %q, serviceAccountName %q, want true, true, system-node-critical, dra-voip-node",
			p.HostNetwork, p.HostPID, p.PriorityClassName, p.ServiceAccountName)
	}
	if s := p.SecurityContext; s == nil || s.SeccompProfile == nil || s.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
		s.AppArmorProfile == nil || s.AppArmorProfile.Type != corev1.AppArmorProfileTypeUnconfined {
		got, _ := json.Marshal(s)
		t.Errorf("Pod securityContext %s, want seccomp RuntimeDefault and AppArmor Unconfined", got)
	}
	if len(p.Containers) != 1 || len(p.InitContainers) != 0 {
		t.Fatalf("%d containers and %d init containers, want one container", len(p.Containers), len(p.InitContainers))
	}
	c := p.Containers[0]
	// runAsUser is explicit and not the relays' 10001 in dra-voip-system.
	var caps []corev1.Capability
	for _, c := range hostcheck.Capabilities {
		caps = append(caps, corev1.Capability(c.Name))
	}
	if s := c.SecurityContext; s == nil || (s.Privileged != nil && *s.Privileged) || s.RunAsUser == nil || *s.RunAsUser != 0 ||
		s.AllowPrivilegeEscalation == nil || *s.AllowPrivilegeEscalation || s.ReadOnlyRootFilesystem == nil || !*s.ReadOnlyRootFilesystem ||
		s.Capabilities == nil || !slices.Equal(s.Capabilities.Drop, []corev1.Capability{"ALL"}) || !slices.Equal(s.Capabilities.Add, caps) {
		got, _ := json.Marshal(s)
		t.Errorf("securityContext %s, want runAsUser 0, not privileged, no privilege escalation, a read-only root file system, all capabilities dropped but %v", got, caps)
	}
	args := []string{"--witness-source=none", "--managed-namespaces=relay-a,relay-b"}
	if c.Image != nodeImage || !slices.Equal(c.Args, args) {
		t.Errorf("image %s, args %q, want %s, %q", c.Image, c.Args, nodeImage, args)
	}
	if len(c.Env) != 1 || c.Env[0].Name != "NODE_NAME" || c.Env[0].ValueFrom == nil || c.Env[0].ValueFrom.FieldRef == nil ||
		c.Env[0].ValueFrom.FieldRef.FieldPath != "spec.nodeName" {
		t.Errorf("env %+v, want NODE_NAME from spec.nodeName", c.Env)
	}
	r := c.Resources
	if r.Requests.Cpu().IsZero() || r.Requests.Memory().IsZero() || r.Limits.Cpu().IsZero() || r.Limits.Memory().IsZero() {
		t.Errorf("resources %+v, want CPU and memory requests and limits", r)
	}
	readyz := corev1.HTTPGetAction{Host: "127.0.0.1", Port: intstr.FromInt32(endpoint.NodeReadyzPort), Path: "/readyz"}
	if r := c.ReadinessProbe; r == nil || !reflect.DeepEqual(r.HTTPGet, &readyz) || r.PeriodSeconds != 5 || r.TimeoutSeconds != 2 ||
		r.FailureThreshold != 3 {
		t.Errorf("readinessProbe %+v, want GET http://127.0.0.1:%d/readyz every 5 s, 2 s timeout, 3 failures",
			c.ReadinessProbe, endpoint.NodeReadyzPort)
	}
	if c.LivenessProbe != nil || c.StartupProbe != nil {
		t.Errorf("liveness probe %+v, startup probe %+v, want none", c.LivenessProbe, c.StartupProbe)
	}
	hostPaths := map[string]*corev1.HostPathVolumeSource{}
	for _, v := range p.Volumes {
		hostPaths[v.Name] = cmp.Or(v.HostPath, &corev1.HostPathVolumeSource{})
	}
	mounts := map[string]*corev1.HostPathVolumeSource{}
	for _, m := range c.VolumeMounts {
		mounts[m.MountPath] = cmp.Or(hostPaths[m.Name], &corev1.HostPathVolumeSource{})
	}
	// product_uuid is read as /proc/1/root/sys/class/dmi/id/product_uuid
	// through hostPID, never from a mount: kind replaces the node's copy.
	want := []string{"/run/dra-voip", "/var/lib/dra-voip", "/var/lib/kubelet/plugins/dra.voip", "/var/lib/kubelet/plugins_registry", "/var/run/cdi"}
	if got := slices.Sorted(maps.Keys(mounts)); !slices.Equal(got, want) || len(p.Volumes) != len(want) {
		t.Errorf("mounts %v of %d volumes, want %v", got, len(p.Volumes), want)
	}
	// The kubelet's registration directory and the state directory must
	// exist already: the install creates /var/lib/dra-voip with mode 0700,
	// and a kubelet-created one would be 0755.
	for mount, host := range mounts {
		typ := corev1.HostPathDirectoryOrCreate
		if mount == "/var/lib/kubelet/plugins_registry" || mount == "/var/lib/dra-voip" {
			typ = corev1.HostPathDirectory
		}
		if got := cmp.Or(host.Type, new(corev1.HostPathType)); host.Path != mount || strings.HasPrefix(host.Path, "/sys") || *got != typ {
			t.Errorf("%s mounts host path %q of type %q, want the same path of type %q", mount, host.Path, *got, typ)
		}
	}
}

func TestControllerDeployment(t *testing.T) {
	var d appsv1.Deployment
	if ns := get(t, mustRender(t, "--set", "witness.source=none"), "Deployment", "voip-controller", &d); ns != namespace {
		t.Errorf("Deployment in %q, want %s", ns, namespace)
	}
	// With Recreate, an upgrade stops the old Pod first.
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 1 || d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("replicas %v, strategy %+v, want 1 and Recreate", d.Spec.Replicas, d.Spec.Strategy)
	}
	p := d.Spec.Template.Spec
	if p.ServiceAccountName != "voip-controller" || p.HostNetwork || p.HostPID || len(p.Volumes) != 0 {
		t.Errorf("serviceAccountName %q, hostNetwork %v, hostPID %v, volumes %v, want voip-controller and none of the others",
			p.ServiceAccountName, p.HostNetwork, p.HostPID, p.Volumes)
	}
	if len(p.Containers) != 1 || len(p.InitContainers) != 0 {
		t.Fatalf("%d containers and %d init containers, want one container", len(p.Containers), len(p.InitContainers))
	}
	c := p.Containers[0]
	args := []string{"--witness-source=none", "--health-port=8081"}
	if c.Image != controllerImage || !slices.Equal(c.Args, args) {
		t.Errorf("image %s, args %q, want %s, %q", c.Image, c.Args, controllerImage, args)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		if e.ValueFrom != nil && e.ValueFrom.FieldRef != nil && e.Value == "" {
			env[e.Name] = e.ValueFrom.FieldRef.FieldPath
		}
	}
	want := map[string]string{"POD_NAME": "metadata.name", "POD_NAMESPACE": "metadata.namespace", "POD_IP": "status.podIP"}
	if len(c.Env) != 3 || !maps.Equal(env, want) {
		t.Errorf("env %+v, want POD_NAME, POD_NAMESPACE and POD_IP from the downward API", c.Env)
	}
	if len(c.Ports) != 1 || c.Ports[0].Name != "health" || c.Ports[0].ContainerPort != 8081 {
		t.Errorf("ports %+v, want health 8081", c.Ports)
	}
	health := func(path string) *corev1.HTTPGetAction {
		return &corev1.HTTPGetAction{Path: path, Port: intstr.FromString("health")}
	}
	if r := c.ReadinessProbe; r == nil || !reflect.DeepEqual(r.HTTPGet, health("/readyz")) || r.PeriodSeconds != 5 {
		t.Errorf("readinessProbe %+v, want GET /readyz on port health every 5 s", r)
	}
	if l := c.LivenessProbe; l == nil || !reflect.DeepEqual(l.HTTPGet, health("/livez")) || l.PeriodSeconds != 10 ||
		l.TimeoutSeconds != 5 || l.FailureThreshold != 3 {
		t.Errorf("livenessProbe %+v, want GET /livez on port health every 10 s, 5 s timeout, 3 failures", l)
	}
	if c.StartupProbe != nil {
		t.Errorf("startup probe %+v, want none", c.StartupProbe)
	}
	// runAsUser is explicit and not the relays' 10001 in dra-voip-system.
	s := c.SecurityContext
	if s == nil || s.RunAsUser == nil || *s.RunAsUser == 0 || *s.RunAsUser == 10001 || s.RunAsNonRoot == nil || !*s.RunAsNonRoot ||
		(s.Privileged != nil && *s.Privileged) || s.AllowPrivilegeEscalation == nil || *s.AllowPrivilegeEscalation ||
		s.ReadOnlyRootFilesystem == nil || !*s.ReadOnlyRootFilesystem || s.Capabilities == nil ||
		!slices.Equal(s.Capabilities.Drop, []corev1.Capability{"ALL"}) || len(s.Capabilities.Add) != 0 {
		t.Errorf("securityContext %+v, want a non-root user other than 10001, no privileges, read-only root", s)
	}
	r := c.Resources
	if r.Requests.Cpu().IsZero() || r.Requests.Memory().IsZero() || r.Limits.Cpu().IsZero() || r.Limits.Memory().IsZero() {
		t.Errorf("resources %+v, want CPU and memory requests and limits", r)
	}
}

func TestControllerPlacement(t *testing.T) {
	var d appsv1.Deployment
	get(t, mustRender(t, "--set", "witness.source=none"), "Deployment", "voip-controller", &d)
	if p := d.Spec.Template.Spec; p.NodeSelector != nil || p.Tolerations != nil {
		t.Errorf("default nodeSelector %v, tolerations %+v, want none rendered", p.NodeSelector, p.Tolerations)
	}
	const cp = "node-role.kubernetes.io/control-plane"
	var set appsv1.Deployment
	get(t, mustRender(t, "--set", "witness.source=none", "--set-json", `controller.nodeSelector={"`+cp+`": ""}`,
		"--set-json", `controller.tolerations=[{"key": "`+cp+`", "operator": "Exists", "effect": "NoSchedule"}]`), "Deployment", "voip-controller", &set)
	sel := map[string]string{cp: ""}
	tol := []corev1.Toleration{{Key: cp, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
	if p := set.Spec.Template.Spec; !maps.Equal(p.NodeSelector, sel) || !slices.Equal(p.Tolerations, tol) {
		t.Errorf("nodeSelector %v, tolerations %+v, want %v, %+v", p.NodeSelector, p.Tolerations, sel, tol)
	}
}

func TestNodeTolerations(t *testing.T) {
	taint := corev1.Toleration{Key: "media", Operator: corev1.TolerationOpExists}
	for set, want := range map[string][]corev1.Toleration{"[]": nil, "null": nil, `[{"key": "media", "operator": "Exists"}]`: {taint}} {
		var ds appsv1.DaemonSet
		get(t, mustRender(t, "--set-json", "node.tolerations="+set), "DaemonSet", "dra-voip-node", &ds)
		if got := ds.Spec.Template.Spec.Tolerations; !slices.Equal(got, want) {
			t.Errorf("node.tolerations %s: tolerations %+v, want %+v", set, got, want)
		}
	}
}

func TestWitnessSourceDefault(t *testing.T) {
	objs := mustRender(t)
	var ds appsv1.DaemonSet
	var d appsv1.Deployment
	get(t, objs, "DaemonSet", "dra-voip-node", &ds)
	get(t, objs, "Deployment", "voip-controller", &d)
	for _, args := range [][]string{ds.Spec.Template.Spec.Containers[0].Args, d.Spec.Template.Spec.Containers[0].Args} {
		if !slices.Contains(args, "--witness-source=kamailio") {
			t.Errorf("args %q, want --witness-source=kamailio among them", args)
		}
	}
}

func TestControllerRelays(t *testing.T) {
	bin := "/opt/voip-relay/voip-relay"
	install := []any{[]any{relayImage}, []any{"voip-relay", "install", bin}, []any{}, []any{}, []any{"init"}}
	hashes := map[string]string{}
	// The first case is a regression guard: G1's arguments and command.
	for _, set := range []string{"", "relay.demoMedia=true", "relay.protocol=2", "relay.protocol=2,relay.terminationGracePeriodSeconds=90", "relay.protocol=2,relay.acceptRTPengineVersion=12.5.1.31-1+deb13u1", "relay.startDeadlineSeconds=0", "relay.startDeadlineSeconds=null", "relay.maxStarts=5", "relay.maxStarts=null", "relay.tolerationSeconds=0", "relay.tolerationSeconds=null", "relay.tolerations[0].key=media", "relay.resources=null", "relay.resources.requests.cpu=2"} {
		args := []string{"--set-json", `managedNamespaces=["relay-a","relay-b"]`, "--set", "relay.image=" + relayImage,
			"--set", "relay.rtpengineImage=" + rtpengineImage, "--set", "relay.protocol=1"}
		wantArgs := []string{"--witness-source=kamailio", "--control-term=kamailio-0", "--health-port=8081",
			"--managed-namespaces=relay-a,relay-b", "--relay-image=" + relayImage, "--rtpengine-image=" + rtpengineImage}
		run := []any{bin, "run"}
		switch set {
		case "relay.demoMedia=true":
			wantArgs = append(wantArgs, "--relay-demo-media")
			run = append(run, "--demo-media")
		case "relay.protocol=2":
			wantArgs = append(wantArgs, "--relay-protocol=2", "--relay-termination-grace-period=600")
			run = append(run, "--protocol=2", "--termination-grace-period=600")
		case "relay.protocol=2,relay.terminationGracePeriodSeconds=90":
			wantArgs = append(wantArgs, "--relay-protocol=2", "--relay-termination-grace-period=90")
			run = append(run, "--protocol=2", "--termination-grace-period=90")
		case "relay.protocol=2,relay.acceptRTPengineVersion=12.5.1.31-1+deb13u1":
			wantArgs = append(wantArgs, "--relay-protocol=2", "--relay-termination-grace-period=600", "--relay-accept-rtpengine-version=12.5.1.31-1+deb13u1")
			run = append(run, "--protocol=2", "--termination-grace-period=600", "--accept-rtpengine-version=12.5.1.31-1+deb13u1")
		}
		res := []string{`--relay-resources={"requests":{"cpu":"100m","memory":"128Mi"}}`}
		deadline, starts, stay := "--relay-start-deadline=120s", "--relay-max-starts=3", "--relay-toleration-seconds=300"
		switch set {
		case "relay.startDeadlineSeconds=0":
			deadline = "--relay-start-deadline=0s"
		case "relay.maxStarts=5":
			starts = "--relay-max-starts=5"
		case "relay.tolerationSeconds=0":
			stay = "--relay-toleration-seconds=0"
		case "relay.tolerations[0].key=media":
			res = append([]string{`--relay-tolerations=[{"key":"media"}]`}, res...)
		case "relay.resources=null":
			res = nil
		case "relay.resources.requests.cpu=2":
			res = []string{`--relay-resources={"requests":{"cpu":2,"memory":"128Mi"}}`}
		}
		wantArgs = append(append(wantArgs, deadline, starts, stay), res...)
		if set != "" {
			args = append(args, "--set", set)
		}
		objs := mustRender(t, args...)
		var d appsv1.Deployment
		get(t, objs, "Deployment", "voip-controller", &d)
		got := d.Spec.Template.Spec.Containers[0].Args
		hashes[set] = relayRules(t, got)
		if got = got[:len(got)-1]; !slices.Equal(got, wantArgs) {
			t.Errorf("set %q: args %q, want %q and --relay-rules", set, got, wantArgs)
		}
		if set == "" {
			// Another controller image leaves the relay Pods' rules.
			var other appsv1.Deployment
			get(t, mustRender(t, append(args, "--set", "images.controller="+nodeImage)...), "Deployment", "voip-controller", &other)
			if h := relayRules(t, other.Spec.Template.Spec.Containers[0].Args); h != hashes[set] {
				t.Errorf("--relay-rules %s with another controller image, want %s", h, hashes[set])
			}
		}
		// The containers of relay come before relayContainers.
		var p admissionv1.ValidatingAdmissionPolicy
		get(t, objs, "ValidatingAdmissionPolicy", "relay-images.dra.voip", &p)
		var allowed []any
		if err := json.Unmarshal([]byte(p.Spec.Variables[0].Expression), &allowed); err != nil || p.Spec.Variables[0].Name != "allowed" {
			t.Fatalf("variable %+v: %v", p.Spec.Variables[0], err)
		}
		want := []any{install, []any{[]any{rtpengineImage}, run, []any{}, []any{bin, "probe"}, []any{}}, install}
		if !reflect.DeepEqual(allowed, want) {
			t.Errorf("set %q: allowed %v, want %v", set, allowed, want)
		}
	}
	// Each relay command has rules of its own.
	if def := hashes[""]; def == hashes["relay.demoMedia=true"] || def == hashes["relay.protocol=2"] || def == hashes["relay.protocol=2,relay.acceptRTPengineVersion=12.5.1.31-1+deb13u1"] {
		t.Errorf("--relay-rules %v: the same for relay commands that differ", hashes)
	}
}

// relayRules returns the hash of the last of args, --relay-rules.
func relayRules(t *testing.T, args []string) string {
	t.Helper()
	h, ok := strings.CutPrefix(args[len(args)-1], "--relay-rules=")
	if !ok || len(h) != 64 || strings.Trim(h, "0123456789abcdef") != "" {
		t.Fatalf("args %q, want --relay-rules=<sha256> last", args)
	}
	return h
}
