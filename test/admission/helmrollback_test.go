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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/thc1006/dra-voip/deployments/helm/dra-voip/helmtest"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Upgrades and rollbacks keep the same ControlTerm, and its term never goes
// down. The steps are docs/operations.md's way back to the install's
// revision, after a helm rollback to it failed.
func TestHelmKeepsControlTerm(t *testing.T) {
	for _, version := range []string{helmtest.Version, helmtest.Version3} {
		t.Run(version, func(t *testing.T) {
			bin := helmtest.Bin(t, filepath.Join("..", "..", "_output", "helm"), version)
			e := startEnv(t)
			createNamespaces(t, e)
			untilAuthorized(t, kubeadmAdmin(e), collection("v1", "Namespace", ""))
			kubeconfig := kubeconfig(t, e, "kubernetes-admin", adminGroup)
			run := func(args ...string) ([]byte, error) {
				return exec.CommandContext(t.Context(), bin, append(args, "--namespace", system, "--kubeconfig", kubeconfig)...).CombinedOutput()
			}
			helm := func(args ...string) []byte {
				t.Helper()
				out, err := run(args...)
				if err != nil {
					t.Fatalf("helm %q: %v: %s", args, err, out)
				}
				return out
			}

			helm(append(append([]string{"install", "dra-voip", chartDir}, chartValues...), withKamailio...)...)
			path := objectPath(controlTerm(0))
			untilAuthorized(t, ctlClient(e), path)
			var want v1alpha1.ControlTerm
			fromObject(t, getObject(t, ctlClient(e), path), &want)
			want.Spec.Term = 1
			allowed(t, ctlClient(e), http.MethodPut, path, &want)
			check := func(step string, added bool) {
				t.Helper()
				var got v1alpha1.ControlTerm
				fromObject(t, getObject(t, e.Admin(), path), &got)
				if got.UID != want.UID || got.Spec != want.Spec {
					t.Fatalf("after %s: ControlTerm %s with spec %+v, want %s with %+v", step, got.UID, got.Spec, want.UID, want.Spec)
				}
				var l rbacv1.RoleBindingList
				fromObject(t, getObject(t, e.Admin(), collection("rbac.authorization.k8s.io/v1", "RoleBinding", unmanaged)), &l)
				if len(l.Items) > 0 != added {
					t.Errorf("after %s: %d RoleBindings in %s, want some: %v", step, len(l.Items), unmanaged, added)
				}
			}

			// Made before the policies for relay Pods cover its namespace.
			running := pod(unmanaged, "relay-1")
			mustCreate(t, e.Admin(), running)
			helm("upgrade", "dra-voip", chartDir, "--reset-then-reuse-values", "--set", "managedNamespaces={"+managed+","+unmanaged+"}")
			check("the upgrade", true)
			if out, err := run("rollback", "dra-voip", "1"); err == nil || !strings.Contains(string(out), "kamailio-0") {
				t.Errorf("rollback to the install: %v, want it to fail at kamailio-0: %s", err, out)
			}
			check("the failed rollback", true)
			helm("rollback", "dra-voip", "2")
			check("the rollback to the upgrade", true)
			if out, err := run("upgrade", "dra-voip", chartDir, "--reset-then-reuse-values", "--set", "managedNamespaces={"+managed+"}"); err == nil ||
				!strings.Contains(string(out), "Pod "+unmanaged+"/relay-1 has not ended") {
				t.Errorf("upgrade without %s, where a Pod runs: %v, want it to name the Pod: %s", unmanaged, err, out)
			}
			check("the refused upgrade", true)
			ended := getObject(t, e.Admin(), objectPath(running))
			ended["status"] = map[string]any{"phase": "Failed"}
			allowed(t, e.Admin(), http.MethodPut, objectPath(running)+"/status", ended)
			values := filepath.Join(t.TempDir(), "values.yaml")
			if err := os.WriteFile(values, helm("get", "values", "dra-voip", "--revision", "1", "-o", "yaml"), 0o600); err != nil {
				t.Fatal(err)
			}
			helm("upgrade", "dra-voip", chartDir, "--reset-values", "-f", values)
			check("the upgrade with the install's values", false)
		})
	}
}
