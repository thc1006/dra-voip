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
	"net/http"
	"testing"
)

// relayPodJSON is a relay Pod as hack/demo/manifests writes it.
const relayPodJSON = `{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "relay-1", "namespace": "relay-a"},
"spec": {"hostNetwork": true, "restartPolicy": "Never",
  "securityContext": {"runAsUser": 10001, "runAsGroup": 10001, "runAsNonRoot": true, "seccompProfile": {"type": "RuntimeDefault"}},
  "resourceClaims": [{"name": "endpoint", "resourceClaimTemplateName": "relay-endpoint"}],
  "initContainers": [{"name": "install", "image": "voip-relay@sha256:1111111111111111111111111111111111111111111111111111111111111111",
    "command": ["voip-relay", "install", "/opt/voip-relay/voip-relay"],
    "securityContext": {"allowPrivilegeEscalation": false, "capabilities": {"drop": ["ALL"]}}}],
  "containers": [{"name": "relay", "image": "rtpengine@sha256:2222222222222222222222222222222222222222222222222222222222222222",
    "command": ["/opt/voip-relay/voip-relay", "run", "--demo-media"], "resources": {"claims": [{"name": "endpoint"}]},
    "securityContext": {"allowPrivilegeEscalation": false, "capabilities": {"drop": ["ALL"]}}}]}}`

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
	install(t, e)
	admin := kubeadmAdmin(e)
	list := collection("v1", "Pod", managed) + "?dryRun=All"
	const consumer = "exactly one container of a relay Pod, init containers included, uses a claim"
	// again shares the relay's claim, as a second process would.
	again := func(spec map[string]any) {
		c := map[string]any{}
		for k, v := range container(spec, "relay") {
			c[k] = v
		}
		c["name"] = "again"
		spec["containers"] = append(spec["containers"].([]any), c)
	}

	untilDenied(t, admin, http.MethodPost, list, relayPod(t, managed, func(spec map[string]any) {
		spec["resourceClaims"] = []any{map[string]any{"name": "endpoint", "resourceClaimName": "relay-1-endpoint"}}
	}), "a relay Pod gets its claim from a template, not by resourceClaimName")
	for _, edit := range []func(map[string]any){
		again,
		func(spec map[string]any) { delete(container(spec, "relay"), "resources") },
		func(spec map[string]any) {
			container(spec, "install")["resources"] = container(spec, "relay")["resources"]
		},
	} {
		denied(t, admin, http.MethodPost, list, relayPod(t, managed, edit), consumer)
	}
	allowed(t, admin, http.MethodPost, list, relayPod(t, managed, nil))
	allowed(t, admin, http.MethodPost, collection("v1", "Pod", unmanaged)+"?dryRun=All", relayPod(t, unmanaged, again))
}
