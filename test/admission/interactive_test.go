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
	"testing"
)

// pod returns a Pod named name in ns with one container.
func pod(ns, name string) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": name, "namespace": ns},
		"spec": map[string]any{"containers": []any{map[string]any{"name": "c", "image": "busybox"}}}}
}

func TestInteractiveDenied(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	const msg = "no one execs into, attaches to or adds an ephemeral container to a Pod in a relay namespace"
	ephemeral := []any{map[string]any{"name": "debug", "image": "busybox"}}
	for _, ns := range []string{managed, unmanaged} {
		// The relay namespaces admit only relay Pods.
		p := relayPod(t, ns, nil)
		creator := e.Admin()
		if ns == managed {
			creator = ctlClient(e)
		}
		mustCreate(t, creator, p)
		path := objectPath(p)
		calls := []struct{ method, path string }{
			{http.MethodPost, path + "/exec?command=sh&stdout=true"},
			{http.MethodPost, path + "/attach?stdout=true"},
		}
		withDebug := getObject(t, e.Admin(), path)
		withDebug["spec"].(map[string]any)["ephemeralContainers"] = ephemeral
		if ns == managed {
			untilDenied(t, e.Admin(), http.MethodPut, path+"/ephemeralcontainers", withDebug, msg)
			for _, c := range calls {
				denied(t, kubeadmAdmin(e), c.method, c.path, nil, msg)
			}
			denied(t, kubeadmAdmin(e), http.MethodPut, path+"/ephemeralcontainers", withDebug, msg)
			continue
		}
		// Outside the relay namespaces the request gets past admission and
		// fails for want of a node.
		for _, c := range calls {
			if code, body := kubeadmAdmin(e).Do(t, c.method, c.path, nil); code == http.StatusUnprocessableEntity {
				t.Errorf("%s %s: %d %s, want it past admission", c.method, c.path, code, body)
			}
		}
		allowed(t, kubeadmAdmin(e), http.MethodPut, path+"/ephemeralcontainers", withDebug)
	}
}
