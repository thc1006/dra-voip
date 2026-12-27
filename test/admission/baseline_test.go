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
	"net/http"
	"slices"
	"testing"
)

const grant = "3f1e2d4c-5b6a-4978-8c9d-0e1f2a3b4c5d"

// baseline are the values of the chart for the baseline build.
var baseline = slices.Concat(withRelayImage, []string{"--set", "baseline=true"})

// baselinePod is the relay Pod as the baseline build of voip-controller
// makes it for worker-a, changed by edit.
func baselinePod(t *testing.T, edit func(meta, spec map[string]any)) map[string]any {
	t.Helper()
	p := relayPod(t, managed, func(spec map[string]any) {
		delete(spec, "resourceClaims")
		spec["schedulingGates"] = []any{map[string]any{"name": "dra.voip/baseline-grant"}}
		relay := container(spec, "relay")
		delete(relay, "resources")
		for name, dir := range map[string]string{"config": "claims", "journal": "journal"} {
			spec["volumes"] = append(spec["volumes"].([]any), map[string]any{"name": name,
				"hostPath": map[string]any{"path": "/var/lib/dra-voip/" + dir + "/" + grant, "type": "Directory"}})
		}
		relay["volumeMounts"] = append(relay["volumeMounts"].([]any), map[string]any{"name": "config", "mountPath": "/etc/dra-voip", "readOnly": true},
			map[string]any{"name": "journal", "mountPath": "/var/lib/dra-voip/journal"})
	})
	meta, spec := p["metadata"].(map[string]any), p["spec"].(map[string]any)
	meta["labels"] = map[string]any{"dra.voip/baseline-node": "worker-a"}
	meta["annotations"] = map[string]any{"dra.voip/block": "ep-1", "dra.voip/grant": grant}
	if edit != nil {
		edit(meta, spec)
	}
	return p
}

// volume returns the volume name of spec.
func volume(spec map[string]any, name string) map[string]any {
	i := slices.IndexFunc(spec["volumes"].([]any), func(v any) bool { return v.(map[string]any)["name"] == name })
	return spec["volumes"].([]any)[i].(map[string]any)
}

// With baseline, a relay Pod asks for its block with a grant of its own
// and no claim, and mounts nothing of the host but the grant's directories.
func TestBaselinePodAdmission(t *testing.T) {
	e := startEnv(t)
	install(t, e, baseline...)
	ctl, list := ctlClient(e), collection("v1", "Pod", managed)+"?dryRun=All"
	const names, paths = "a baseline relay Pod names its grant, block and node", "the only host paths of a baseline relay Pod"
	untilDenied(t, ctl, http.MethodPost, list, baselinePod(t, func(meta, _ map[string]any) { delete(meta, "annotations") }), names)
	for _, c := range []struct {
		edit func(meta, spec map[string]any)
		msg  string
	}{
		{func(_, spec map[string]any) {
			spec["resourceClaims"] = []any{map[string]any{"name": "endpoint", "resourceClaimTemplateName": "relay-endpoint"}}
		}, "a baseline relay Pod has no claim"},
		{func(meta, _ map[string]any) { meta["annotations"].(map[string]any)["dra.voip/grant"] = "../x" }, names},
		{func(meta, _ map[string]any) { delete(meta["annotations"].(map[string]any), "dra.voip/block") }, names},
		{func(meta, _ map[string]any) { delete(meta, "labels") }, names},
		{func(_, spec map[string]any) { delete(spec, "schedulingGates") }, names},
		{func(_, spec map[string]any) { volume(spec, "config")["hostPath"].(map[string]any)["path"] = "/etc" }, paths},
		{func(_, spec map[string]any) {
			volume(spec, "journal")["hostPath"].(map[string]any)["path"] = "/var/lib/dra-voip/journal"
		}, paths},
		{func(_, spec map[string]any) {
			for _, m := range container(spec, "relay")["volumeMounts"].([]any) {
				delete(m.(map[string]any), "readOnly")
			}
		}, paths},
	} {
		denied(t, ctl, http.MethodPost, list, baselinePod(t, c.edit), c.msg)
	}
	allowed(t, ctl, http.MethodPost, list, baselinePod(t, nil))
}

// Only the dra-voip-node of the Pod's node removes the gate, and it
// changes nothing else.
func TestBaselineGate(t *testing.T) {
	e := startEnv(t)
	install(t, e, baseline...)
	p := baselinePod(t, nil)
	path := objectPath(p)
	mustCreate(t, ctlClient(e), p)
	node := nodeAs(e, "worker-a")
	untilAuthorized(t, node, collection("v1", "Pod", managed))
	open := func(more map[string]any) map[string]any {
		spec := map[string]any{"schedulingGates": nil}
		for k, v := range more {
			spec[k] = v
		}
		return map[string]any{"spec": spec}
	}
	const gate, nothing = "only the dra-voip-node of a relay Pod's node removes its gate", "a dra-voip-node changes nothing of a relay Pod but its gate"
	untilDenied(t, kubeadmAdmin(e), http.MethodPatch, path, open(nil), gate)
	denied(t, nodeAs(e, "worker-b"), http.MethodPatch, path, open(nil), gate)
	denied(t, node, http.MethodPatch, path, open(map[string]any{"activeDeadlineSeconds": 5}), nothing)
	denied(t, node, http.MethodPatch, path, open(map[string]any{"nodeSelector": map[string]any{"a": "b"}}), nothing)
	// The API server itself refuses a patch that drops a toleration.
	tolerations, _ := getObject(t, e.Admin(), path)["spec"].(map[string]any)["tolerations"].([]any)
	denied(t, node, http.MethodPatch, path, open(map[string]any{"tolerations": append(tolerations, map[string]any{"operator": "Exists"})}), nothing)
	denied(t, node, http.MethodPatch, path, map[string]any{"metadata": map[string]any{"finalizers": []any{"example.com/a"}}}, nothing)
	allowed(t, node, http.MethodPatch, path, open(nil))
	if g, ok := getObject(t, e.Admin(), path)["spec"].(map[string]any)["schedulingGates"]; ok {
		t.Errorf("gates %v left", g)
	}
	denied(t, node, http.MethodPatch, path, map[string]any{"spec": map[string]any{"activeDeadlineSeconds": 5}}, nothing)
}

// Without baseline, a relay Pod mounts nothing of the host, and
// dra-voip-node reads no Pods.
func TestBaselineOff(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	list := collection("v1", "Pod", managed)
	untilDenied(t, ctlClient(e), http.MethodPost, list, relayPod(t, managed, func(spec map[string]any) {
		spec["volumes"] = append(spec["volumes"].([]any), map[string]any{"name": "config", "hostPath": map[string]any{"path": "/var/lib/dra-voip/claims/" + grant}})
	}), "a relay Pod has only emptyDir volumes and the projected ServiceAccount token")
	if code, body := nodeAs(e, "worker-a").Do(t, http.MethodGet, list, nil); code != http.StatusForbidden {
		t.Errorf("dra-voip-node lists Pods: %d %s, want 403", code, body)
	}
}
