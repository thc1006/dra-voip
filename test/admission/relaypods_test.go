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

package admission

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// relayPodJSON is a relay Pod as hack/demo/manifests writes it.
const relayPodJSON = `{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "relay-1", "namespace": "relay-a"},
"spec": {"hostNetwork": true, "restartPolicy": "Never", "automountServiceAccountToken": false,
  "securityContext": {"runAsUser": 10001, "runAsGroup": 10001, "runAsNonRoot": true, "seccompProfile": {"type": "RuntimeDefault"}},
  "resourceClaims": [{"name": "endpoint", "resourceClaimTemplateName": "relay-endpoint"}],
  "volumes": [{"name": "voip-relay", "emptyDir": {}}, {"name": "run", "emptyDir": {}}],
  "initContainers": [{"name": "install", "image": "voip-relay@sha256:1111111111111111111111111111111111111111111111111111111111111111",
    "command": ["voip-relay", "install", "/opt/voip-relay/voip-relay"], "volumeMounts": [{"name": "voip-relay", "mountPath": "/opt/voip-relay"}],
    "securityContext": {"allowPrivilegeEscalation": false, "capabilities": {"drop": ["ALL"]}}}],
  "containers": [{"name": "relay", "image": "rtpengine@sha256:2222222222222222222222222222222222222222222222222222222222222222",
    "command": ["/opt/voip-relay/voip-relay", "run", "--demo-media"], "resources": {"claims": [{"name": "endpoint"}]},
    "volumeMounts": [{"name": "voip-relay", "mountPath": "/opt/voip-relay"}, {"name": "run", "mountPath": "/run/voip-relay"}],
    "readinessProbe": {"exec": {"command": ["/opt/voip-relay/voip-relay", "probe"]}, "periodSeconds": 2},
    "securityContext": {"allowPrivilegeEscalation": false, "capabilities": {"drop": ["ALL"]}}}]}}`

// relayContainersJSON is the chart value that lets relayPodJSON's
// containers run, and its relay with another image.
const relayContainersJSON = `[
{"image": "voip-relay@sha256:1111111111111111111111111111111111111111111111111111111111111111",
  "command": ["voip-relay", "install", "/opt/voip-relay/voip-relay"], "init": true},
{"image": "rtpengine@sha256:2222222222222222222222222222222222222222222222222222222222222222",
  "command": ["/opt/voip-relay/voip-relay", "run", "--demo-media"], "readinessProbe": ["/opt/voip-relay/voip-relay", "probe"]},
{"image": "rtpengine@sha256:3333333333333333333333333333333333333333333333333333333333333333",
  "command": ["/opt/voip-relay/voip-relay", "run", "--demo-media"], "readinessProbe": ["/opt/voip-relay/voip-relay", "probe"]}]`

// relayPod returns the relay Pod in ns, changed by edit.
func relayPod(t *testing.T, ns string, edit func(spec map[string]any)) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(relayPodJSON), &p); err != nil {
		t.Fatal(err)
	}
	p["metadata"].(map[string]any)["namespace"] = ns
	if edit != nil {
		edit(p["spec"].(map[string]any))
	}
	return p
}

// container returns the container named name of spec, init containers
// included.
func container(spec map[string]any, name string) map[string]any {
	for _, list := range []string{"containers", "initContainers"} {
		cs, _ := spec[list].([]any)
		for _, c := range cs {
			if c.(map[string]any)["name"] == name {
				return c.(map[string]any)
			}
		}
	}
	return nil
}

func TestManagedPodAdmission(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	list := collection("v1", "Pod", managed) + "?dryRun=All"
	const (
		consumer   = "exactly one container of a relay Pod, init containers included, uses a claim"
		restricted = "every container of a relay Pod sets allowPrivilegeEscalation false, drops ALL capabilities and has runAsNonRoot"
	)
	// again shares the relay's claim, as a second process would.
	again := func(spec map[string]any) {
		c := map[string]any{}
		for k, v := range container(spec, "relay") {
			c[k] = v
		}
		c["name"] = "again"
		spec["containers"] = append(spec["containers"].([]any), c)
	}

	untilDenied(t, ctl, http.MethodPost, list, relayPod(t, managed, func(spec map[string]any) {
		spec["resourceClaims"] = []any{map[string]any{"name": "endpoint", "resourceClaimName": "relay-1-endpoint"}}
	}), "a relay Pod gets its claim from a template, not by resourceClaimName")
	for _, edit := range []func(map[string]any){
		again,
		func(spec map[string]any) { delete(container(spec, "relay"), "resources") },
		func(spec map[string]any) {
			container(spec, "install")["resources"] = container(spec, "relay")["resources"]
		},
	} {
		denied(t, ctl, http.MethodPost, list, relayPod(t, managed, edit), consumer)
	}
	allowed(t, ctl, http.MethodPost, list, relayPod(t, managed, nil))
	allowed(t, admin, http.MethodPost, collection("v1", "Pod", unmanaged)+"?dryRun=All", relayPod(t, unmanaged, func(spec map[string]any) {
		again(spec)
		delete(spec, "hostNetwork")
	}))
	// Only voip-controller creates a relay, the cluster's administrators
	// included.
	for _, c := range []*client{admin, e.Admin()} {
		denied(t, c, http.MethodPost, list, relayPod(t, managed, nil), "only voip-controller creates Pods in a relay namespace")
	}

	// set returns an edit that sets key to v in the object at path below
	// the spec, made on the way.
	set := func(v any, path ...string) func(map[string]any) {
		return func(spec map[string]any) {
			m := spec
			if c := container(spec, path[0]); c != nil {
				m, path = c, path[1:]
			}
			for _, k := range path[:len(path)-1] {
				if m[k] == nil {
					m[k] = map[string]any{}
				}
				m = m[k].(map[string]any)
			}
			m[path[len(path)-1]] = v
		}
	}
	for _, c := range []struct {
		edit func(map[string]any)
		msg  string
	}{
		{set("OnFailure", "restartPolicy"), "a relay Pod has restartPolicy Never"},
		{set("Always", "install", "restartPolicy"), "a relay Pod has restartPolicy Never"},
		{set("Never", "relay", "restartPolicy"), "a relay Pod has restartPolicy Never"},
		{func(spec map[string]any) {
			set("Never", "relay", "restartPolicy")(spec)
			set([]any{map[string]any{"action": "RestartAllContainers", "exitCodes": map[string]any{"operator": "In", "values": []any{42}}}},
				"relay", "restartPolicyRules")(spec)
		}, "a relay Pod has restartPolicy Never"},
		{set(true, "shareProcessNamespace"), "a relay Pod shares no process namespace"},
		{set(true, "hostPID"), "a relay Pod shares no process namespace"},
		{set(true, "hostIPC"), "a relay Pod shares no process namespace"},
		{set(map[string]any{"podGroupName": "relays"}, "schedulingGroup"), "a relay Pod has no schedulingGroup"},
		{func(spec map[string]any) {
			set(true, "relay", "securityContext", "privileged")(spec)
			set(true, "relay", "securityContext", "allowPrivilegeEscalation")(spec)
		}, "no container of a relay Pod is privileged or adds capabilities"},
		{set([]any{"NET_RAW"}, "install", "securityContext", "capabilities", "add"), "no container of a relay Pod is privileged or adds capabilities"},
		{set(0, "relay", "securityContext", "runAsUser"), "every container of a relay Pod runs as user and group 10001"},
		{set(0, "securityContext", "runAsGroup"), "every container of a relay Pod runs as user and group 10001"},
		{set("Unconfined", "install", "securityContext", "seccompProfile", "type"), "every container of a relay Pod runs as user and group 10001"},
		{set(true, "relay", "securityContext", "allowPrivilegeEscalation"), restricted},
		{func(spec map[string]any) {
			delete(container(spec, "install")["securityContext"].(map[string]any), "allowPrivilegeEscalation")
		}, restricted},
		{set(map[string]any{}, "install", "securityContext", "capabilities"), restricted},
		{set([]any{"NET_RAW"}, "relay", "securityContext", "capabilities", "drop"), restricted},
		{set(false, "securityContext", "runAsNonRoot"), restricted},
		{set(false, "relay", "securityContext", "runAsNonRoot"), restricted},
		// The API takes Unmasked only with a user namespace.
		{func(spec map[string]any) {
			set("Unmasked", "relay", "securityContext", "procMount")(spec)
			spec["hostUsers"] = false
			delete(spec, "hostNetwork")
		}, "every container of a relay Pod has the Default procMount"},
		{set("Unconfined", "securityContext", "appArmorProfile", "type"), "no container of a relay Pod is AppArmor Unconfined"},
		{set("Unconfined", "relay", "securityContext", "appArmorProfile", "type"), "no container of a relay Pod is AppArmor Unconfined"},
		{set("spc_t", "securityContext", "seLinuxOptions", "type"), "a relay Pod sets no SELinux type, user or role"},
		{set("spc_t", "relay", "securityContext", "seLinuxOptions", "type"), "a relay Pod sets no SELinux type, user or role"},
		{set("system_u", "install", "securityContext", "seLinuxOptions", "user"), "a relay Pod sets no SELinux type, user or role"},
		{set("system_u", "securityContext", "seLinuxOptions", "user"), "a relay Pod sets no SELinux type, user or role"},
		{set("system_r", "securityContext", "seLinuxOptions", "role"), "a relay Pod sets no SELinux type, user or role"},
		{set("system_r", "relay", "securityContext", "seLinuxOptions", "role"), "a relay Pod sets no SELinux type, user or role"},
		{set([]any{10001, 10002}, "securityContext", "supplementalGroups"), "a relay Pod has no group but 10001"},
		{set(0, "securityContext", "fsGroup"), "a relay Pod has no group but 10001"},
		{set([]any{map[string]any{"name": "kernel.shm_rmid_forced", "value": "1"}}, "securityContext", "sysctls"), "a relay Pod sets no sysctls"},
		{set(true, "automountServiceAccountToken"), "a relay Pod has automountServiceAccountToken false"},
		{func(spec map[string]any) { delete(spec, "automountServiceAccountToken") }, "a relay Pod has automountServiceAccountToken false"},
	} {
		denied(t, ctl, http.MethodPost, list, relayPod(t, managed, c.edit), c.msg)
	}
	// What the Pod sets, a container may set again.
	allowed(t, ctl, http.MethodPost, list, relayPod(t, managed, func(spec map[string]any) {
		set(10001, "relay", "securityContext", "runAsUser")(spec)
		set("RuntimeDefault", "install", "securityContext", "seccompProfile", "type")(spec)
		set(false, "securityContext", "runAsNonRoot")(spec)
		set(true, "relay", "securityContext", "runAsNonRoot")(spec)
		set(true, "install", "securityContext", "runAsNonRoot")(spec)
	}))
}

func TestImageAllowlist(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	list := collection("v1", "Pod", managed) + "?dryRun=All"
	const (
		msg     = "every container of a relay Pod runs an image, command, args and readiness probe that relayContainers lists"
		process = "a relay container has no lifecycle hooks, liveness or startup probe, env, envFrom or workingDir"
		volumes = "a relay Pod has only emptyDir volumes and the projected ServiceAccount token"
	)
	shell := map[string]any{"exec": map[string]any{"command": []any{"sh", "-c", "exec rtpengine --interface=10.0.0.1"}}}
	// mount returns an edit that adds volume v to the Pod and mounts it
	// over the relay's binary.
	mount := func(v map[string]any) func(map[string]any) {
		return func(spec map[string]any) {
			v["name"] = "other"
			spec["volumes"] = append(spec["volumes"].([]any), v)
			c := container(spec, "relay")
			c["volumeMounts"] = []any{map[string]any{"name": "other", "mountPath": "/opt/voip-relay"}}
		}
	}
	untilDenied(t, ctl, http.MethodPost, list, relayPod(t, managed, func(spec map[string]any) {
		container(spec, "relay")["image"] = "rtpengine@sha256:" + strings.Repeat("4", 64)
	}), msg)
	for _, edit := range []func(map[string]any){
		func(spec map[string]any) { container(spec, "relay")["image"] = "rtpengine:mr26.0.1.30" },
		func(spec map[string]any) { container(spec, "install")["image"] = container(spec, "relay")["image"] },
		func(spec map[string]any) {
			c := container(spec, "relay")
			c["command"] = append(c["command"].([]any), "--demo-authorize-twice")
		},
		func(spec map[string]any) { container(spec, "relay")["args"] = []any{"--demo-authorize-twice"} },
		func(spec map[string]any) { delete(container(spec, "install"), "command") },
		// The install entry is for init containers only.
		func(spec map[string]any) {
			c := maps.Clone(container(spec, "install"))
			c["name"] = "again"
			spec["containers"] = append(spec["containers"].([]any), c)
		},
		func(spec map[string]any) { container(spec, "relay")["readinessProbe"] = shell },
	} {
		denied(t, ctl, http.MethodPost, list, relayPod(t, managed, edit), msg)
	}
	for _, edit := range []func(map[string]any){
		func(spec map[string]any) { container(spec, "relay")["lifecycle"] = map[string]any{"postStart": shell} },
		func(spec map[string]any) { container(spec, "relay")["livenessProbe"] = shell },
		func(spec map[string]any) {
			container(spec, "relay")["env"] = []any{map[string]any{"name": "LD_PRELOAD", "value": "/run/voip-relay/x.so"}}
		},
		func(spec map[string]any) { container(spec, "install")["workingDir"] = "/tmp" },
	} {
		denied(t, ctl, http.MethodPost, list, relayPod(t, managed, edit), process)
	}
	for _, v := range []map[string]any{
		{"configMap": map[string]any{"name": "binary", "defaultMode": 0o755}},
		{"hostPath": map[string]any{"path": "/"}},
		{"projected": map[string]any{"sources": []any{map[string]any{"secret": map[string]any{"name": "s"}}}}},
	} {
		denied(t, ctl, http.MethodPost, list, relayPod(t, managed, mount(v)), volumes)
	}
	allowed(t, ctl, http.MethodPost, list, relayPod(t, managed, nil))
	allowed(t, admin, http.MethodPost, collection("v1", "Pod", unmanaged)+"?dryRun=All", pod(unmanaged, "p"))
}

func TestPodUpdateKeepsImages(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	p := relayPod(t, managed, nil)
	path := objectPath(p)
	mustCreate(t, ctlClient(e), p)
	image := func(img string) map[string]any {
		obj := getObject(t, admin, path)
		container(obj["spec"].(map[string]any), "relay")["image"] = img
		return obj
	}
	// Neither a listed image nor another replaces the relay's.
	for _, digest := range []string{"3", "4"} {
		untilDenied(t, admin, http.MethodPut, path, image("rtpengine@sha256:"+strings.Repeat(digest, 64)),
			"the images of a relay Pod do not change")
	}

	// An upgrade that drops the relay's image from relayContainers leaves
	// its Pod updatable.
	vap := "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/relay-images.dra.voip"
	policy := getObject(t, e.Admin(), vap)
	policy["spec"].(map[string]any)["variables"].([]any)[0].(map[string]any)["expression"] = "[]"
	allowed(t, e.Admin(), http.MethodPut, vap, policy)
	untilDenied(t, ctlClient(e), http.MethodPost, collection("v1", "Pod", managed), relayPod(t, managed, nil),
		"every container of a relay Pod runs an image, command, args and readiness probe that relayContainers lists")
	labeled := getObject(t, admin, path)
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	allowed(t, admin, http.MethodPut, path, labeled)
}

// TestNoDeadline checks that no one gives a relay Pod a deadline, and that
// a Pod that had one before that rule can still be updated.
func TestNoDeadline(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	list, p := collection("v1", "Pod", managed), relayPod(t, managed, nil)
	path := objectPath(p)
	const name, msg = "relay-pods.dra.voip", "a relay Pod has no activeDeadlineSeconds"
	mustCreate(t, ctlClient(e), p)
	deadline := func(s int) map[string]any {
		return map[string]any{"spec": map[string]any{"activeDeadlineSeconds": s}}
	}
	untilDenied(t, admin, http.MethodPatch, path, deadline(600), msg)
	denied(t, ctlClient(e), http.MethodPost, list+"?dryRun=All", relayPod(t, managed, func(spec map[string]any) {
		spec["activeDeadlineSeconds"] = 600
	}), msg)

	bindings := "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings"
	b := getObject(t, e.Admin(), bindings+"/"+name)
	dropPolicy(t, e, name, admin, http.MethodPatch, path, deadline(600))
	allowed(t, admin, http.MethodPatch, path, deadline(600))
	b["metadata"] = map[string]any{"name": name}
	allowed(t, e.Admin(), http.MethodPost, bindings, b)
	untilDenied(t, admin, http.MethodPatch, path, deadline(500), msg)
	allowed(t, admin, http.MethodPatch, path, map[string]any{"metadata": map[string]any{"labels": map[string]any{"a": "b"}}})
}

// TestReadinessPeriod checks that a relay Pod is probed every 2 s, and that
// a Pod created before that rule can still be updated.
func TestReadinessPeriod(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	list := collection("v1", "Pod", managed)
	const msg = "a relay container's readiness probe runs every 2 s"
	every := func(s int) func(map[string]any) {
		return func(spec map[string]any) {
			container(spec, "relay")["readinessProbe"].(map[string]any)["periodSeconds"] = s
		}
	}
	untilDenied(t, ctl, http.MethodPost, list, relayPod(t, managed, every(10)), msg)
	// kube-apiserver sets the default of 10 s before admission.
	denied(t, ctl, http.MethodPost, list+"?dryRun=All", relayPod(t, managed, func(spec map[string]any) {
		delete(container(spec, "relay")["readinessProbe"].(map[string]any), "periodSeconds")
	}), msg)
	allowed(t, ctl, http.MethodPost, list+"?dryRun=All", relayPod(t, managed, nil))

	const name = "relay-images.dra.voip"
	bindings := "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings"
	b := getObject(t, e.Admin(), bindings+"/"+name)
	old := relayPod(t, managed, every(10))
	dropPolicy(t, e, name, ctl, http.MethodPost, list, old)
	mustCreate(t, ctl, old)
	b["metadata"] = map[string]any{"name": name}
	allowed(t, e.Admin(), http.MethodPost, bindings, b)
	untilDenied(t, ctl, http.MethodPost, list, relayPod(t, managed, every(10)), msg)
	labeled := getObject(t, admin, objectPath(old))
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	allowed(t, admin, http.MethodPut, objectPath(old), labeled)
}

func TestPodStatusKeepsMetadata(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	admin := kubeadmAdmin(e)
	const evict = "cluster-autoscaler.kubernetes.io/safe-to-evict"
	p := relayPod(t, managed, nil)
	p["metadata"].(map[string]any)["annotations"] = map[string]any{evict: "false"}
	path := objectPath(p)
	mustCreate(t, ctlClient(e), p)
	const msg = "the labels and annotations of a relay Pod do not change"
	evictable := getObject(t, admin, path)
	delete(evictable["metadata"].(map[string]any)["annotations"].(map[string]any), evict)
	untilDenied(t, admin, http.MethodPut, path+"/status", evictable, msg)
	denied(t, admin, http.MethodPut, path, evictable, msg)
	labeled := getObject(t, admin, path)
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	denied(t, admin, http.MethodPut, path+"/status", labeled, msg)

	// The kubelet's status updates pass, also when an upgrade adds a rule
	// to relay-pods that the Pod fails.
	vap := "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/relay-pods.dra.voip"
	policy := getObject(t, e.Admin(), vap)
	spec := policy["spec"].(map[string]any)
	spec["validations"] = append(spec["validations"].([]any), map[string]any{"expression": "false", "message": "added by an upgrade"})
	allowed(t, e.Admin(), http.MethodPut, vap, policy)
	untilDenied(t, admin, http.MethodPut, path, getObject(t, admin, path), "added by an upgrade")
	kubelet := e.As("system:node:worker-a", []string{"system:nodes", "system:masters"}, nil)
	ready := getObject(t, kubelet, path)
	ready["status"] = map[string]any{"phase": "Running", "conditions": []any{
		map[string]any{"type": "PodScheduled", "status": "True"},
		map[string]any{"type": "Initialized", "status": "True"},
		map[string]any{"type": "ContainersReady", "status": "True"},
		map[string]any{"type": "Ready", "status": "True"}}}
	allowed(t, kubelet, http.MethodPut, path+"/status", ready)
	got := getObject(t, admin, path)["metadata"].(map[string]any)["annotations"]
	if want := map[string]any{evict: "false"}; !reflect.DeepEqual(got, want) {
		t.Errorf("annotations after the status updates: %v, want %v", got, want)
	}

	other := pod(unmanaged, "p")
	mustCreate(t, admin, other)
	labeled = getObject(t, admin, objectPath(other))
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	allowed(t, admin, http.MethodPut, objectPath(other)+"/status", labeled)
}

// TestCreatorRuleNeedsRelayImage checks that without relay.image, when
// voip-controller creates no relays, the administrator still may.
func TestCreatorRuleNeedsRelayImage(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	list := collection("v1", "Pod", managed) + "?dryRun=All"
	// Once the relay Pods' rules apply, the administrator's relay passes them.
	untilDenied(t, admin, http.MethodPost, list, relayPod(t, managed, func(spec map[string]any) {
		spec["restartPolicy"] = "OnFailure"
	}), "a relay Pod has restartPolicy Never")
	allowed(t, admin, http.MethodPost, list, relayPod(t, managed, nil))
	tmpl := map[string]any{"apiVersion": "resource.k8s.io/v1", "kind": "ResourceClaimTemplate",
		"metadata": map[string]any{"name": "relay-endpoint", "namespace": managed},
		"spec": map[string]any{"spec": map[string]any{"devices": map[string]any{"requests": []any{
			map[string]any{"name": "endpoint", "exactly": map[string]any{"deviceClassName": "dra.voip"}}}}}}}
	allowed(t, admin, http.MethodPost, collection("resource.k8s.io/v1", "ResourceClaimTemplate", managed)+"?dryRun=All", tmpl)
}
