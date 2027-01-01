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
	"bytes"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/thc1006/dra-voip/deployments/helm/dra-voip/helmtest"
)

// The chart's namespace, the managed namespace it is installed with, and
// a namespace it does not manage.
const (
	system     = "dra-voip-system"
	managed    = "relay-a"
	unmanaged  = "other"
	kamailioNS = "kamailio"
)

// The identities of the chart's ServiceAccounts; the executor's exists with
// witness source kamailio.
var (
	nodeUser     = "system:serviceaccount:" + system + ":dra-voip-node"
	ctlUser      = "system:serviceaccount:" + system + ":voip-controller"
	executorUser = "system:serviceaccount:" + kamailioNS + ":voip-kamailio-executor"
)

// adminGroup is the chart's default adminGroup, bound to cluster-admin as
// kubeadm binds it.
const adminGroup = "kubeadm:cluster-admins"

// kubeadmAdmin returns a client authenticated as a member of adminGroup.
func kubeadmAdmin(e *env) *client { return e.As("kubernetes-admin", []string{adminGroup}, nil) }

// withRelayImage are the values with which voip-controller creates the
// relays, and so the only identity allowed to.
var withRelayImage = []string{"--set", "relay.image=relay@sha256:" + strings.Repeat("1", 64), "--set", "relay.protocol=1",
	"--set", "relay.rtpengineImage=rtpengine@sha256:" + strings.Repeat("2", 64)}

// ctlClient returns a client authenticated as voip-controller, the only
// identity the chart lets create relay Pods and their claim templates.
func ctlClient(e *env) *client { return e.As(ctlUser, []string{"system:serviceaccounts"}, nil) }

// chartDir is the chart's directory.
var chartDir = filepath.Join("..", "..", "deployments", "helm", "dra-voip")

// chartValues are the values install renders the chart with.
var chartValues = []string{"--set", "witness.source=none", "--set", "managedNamespaces={" + managed + "}",
	"--set", "images.node=node@sha256:" + strings.Repeat("0", 64), "--set", "images.controller=controller@sha256:" + strings.Repeat("0", 64),
	"--set-json", "relayContainers=" + relayContainersJSON}

// createNamespaces creates the four namespaces and adminGroup's binding.
// Without a controller manager, the Pods need their default ServiceAccount
// made by hand.
func createNamespaces(t *testing.T, e *env) {
	t.Helper()
	for _, ns := range []string{system, managed, unmanaged, kamailioNS} {
		mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns}})
		mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": "default", "namespace": ns}})
	}
	mustCreate(t, e.Admin(), map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
		"metadata": map[string]any{"name": adminGroup},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "cluster-admin"},
		"subjects": []any{map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Group", "name": adminGroup}}})
}

// install creates the four namespaces, adminGroup's binding and the
// chart's CRDs and objects in e, as helm install with witness.source none
// and args would.
func install(t *testing.T, e *env, args ...string) {
	t.Helper()
	helm := helmtest.Bin(t, filepath.Join("..", "..", "_output", "helm"), helmtest.Version)
	cmd := exec.CommandContext(t.Context(), helm, slices.Concat([]string{"template", "dra-voip", chartDir,
		"--namespace", system, "--kube-version", kubeVersion, "--include-crds"}, chartValues, args)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v: %s", err, stderr.Bytes())
	}
	createNamespaces(t, e)
	d := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	var crds []string
	for {
		var obj map[string]any
		err := d.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if obj == nil {
			continue
		}
		mustCreate(t, e.Admin(), obj)
		if obj["kind"] == "CustomResourceDefinition" {
			crds = append(crds, obj["metadata"].(map[string]any)["name"].(string))
		}
	}
	// A CRD serves its objects once its storage is ready, a moment after
	// it is established.
	for _, name := range crds {
		plural, group, _ := strings.Cut(name, ".")
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			code, body := e.Admin().Do(t, http.MethodGet, "/apis/"+group+"/v1alpha1/"+plural, nil)
			if code == http.StatusOK {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("list %s after 30 s: %d %s", plural, code, body)
			}
		}
	}
	// adminGroup's binding, and each of the chart's that a test relies on.
	untilAuthorized(t, kubeadmAdmin(e), collection("v1", "Namespace", ""))
	untilAuthorized(t, ctlClient(e), collection("dra.voip/v1alpha1", "SetAuthority", ""))
	untilAuthorized(t, ctlClient(e), collection("v1", "ConfigMap", managed))
	untilAuthorized(t, ctlClient(e), collection("coordination.k8s.io/v1", "Lease", system)+"/voip-controller")
	untilAuthorized(t, nodeAs(e, "worker-a"), collection("v1", "Node", ""))
	untilAuthorized(t, nodeAs(e, "worker-a"), collection("resource.k8s.io/v1", "ResourceClaim", managed))
}

// collection returns the path of the objects of kind in namespace ns.
func collection(apiVersion, kind, ns string) string {
	p := "/apis/" + apiVersion
	if !strings.Contains(apiVersion, "/") {
		p = "/api/" + apiVersion
	}
	if ns != "" {
		p += "/namespaces/" + ns
	}
	plural := strings.ToLower(kind)
	switch {
	case strings.HasSuffix(plural, "y") && !strings.HasSuffix(plural, "ay"):
		plural = strings.TrimSuffix(plural, "y") + "ies"
	case strings.HasSuffix(plural, "s"):
		plural += "es"
	default:
		plural += "s"
	}
	return p + "/" + plural
}

// objectPath returns the path of obj.
func objectPath(obj map[string]any) string {
	meta := obj["metadata"].(map[string]any)
	ns, _ := meta["namespace"].(string)
	return collection(obj["apiVersion"].(string), obj["kind"].(string), ns) + "/" + meta["name"].(string)
}

func mustCreate(t *testing.T, c *client, obj map[string]any) {
	t.Helper()
	p := objectPath(obj)
	if code, body := c.Do(t, http.MethodPost, p[:strings.LastIndex(p, "/")], obj); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", p, code, body)
	}
}

func TestInstall(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	ledger := collection("v1", "ConfigMap", managed) + "/voip-relays-ledger"
	// The chart's RBAC holds: the controller reads the ledger, the node
	// does not.
	if code, body := e.As(ctlUser, nil, nil).Do(t, http.MethodGet, ledger, nil); code != http.StatusOK {
		t.Errorf("voip-controller gets the ledger: %d %s", code, body)
	}
	if code, body := e.As(nodeUser, nil, nil).Do(t, http.MethodGet, ledger, nil); code != http.StatusForbidden {
		t.Errorf("dra-voip-node gets the ledger: %d %s, want 403", code, body)
	}
	// The node lists the claims of every namespace, and gets only those of
	// the managed ones.
	for ns, want := range map[string]int{managed: http.StatusNotFound, unmanaged: http.StatusForbidden} {
		claims := collection("resource.k8s.io/v1", "ResourceClaim", ns)
		allowed(t, nodeAs(e, "worker-a"), http.MethodGet, claims, nil)
		if code, body := nodeAs(e, "worker-a").Do(t, http.MethodGet, claims+"/none", nil); code != want {
			t.Errorf("dra-voip-node gets a ResourceClaim of %s: %d %s, want %d", ns, code, body, want)
		}
	}
	if code, body := e.Admin().Do(t, http.MethodGet, "/apis/dra.voip/v1alpha1/endpointownerships", nil); code != http.StatusOK {
		t.Errorf("list EndpointOwnerships: %d %s", code, body)
	}
	// voip-controller holds its own Lease, by name, and no other.
	leases := "/apis/coordination.k8s.io/v1/namespaces/" + system + "/leases"
	for _, name := range []string{"voip-controller", "other"} {
		lease := map[string]any{"apiVersion": "coordination.k8s.io/v1", "kind": "Lease", "metadata": map[string]any{"name": name}}
		allowed(t, ctlClient(e), http.MethodPost, leases, lease)
	}
	got := getObject(t, ctlClient(e), leases+"/voip-controller")
	got["spec"] = map[string]any{"holderIdentity": "voip-controller-0"}
	allowed(t, ctlClient(e), http.MethodPut, leases+"/voip-controller", got)
	if code, body := ctlClient(e).Do(t, http.MethodGet, leases+"/other", nil); code != http.StatusForbidden {
		t.Errorf("voip-controller gets the Lease other: %d %s, want 403", code, body)
	}
}

// allowed fails the test unless c's request succeeds.
func allowed(t *testing.T, c *client, method, path string, body any) {
	t.Helper()
	if code, resp := c.Do(t, method, path, body); code < 200 || code > 299 {
		t.Errorf("%s %s: %d %s, want it allowed", method, path, code, resp)
	}
}

// denied fails the test unless a policy denies c's request with msg.
func denied(t *testing.T, c *client, method, path string, body any, msg string) {
	t.Helper()
	if code, resp := c.Do(t, method, path, body); code != http.StatusUnprocessableEntity || !bytes.Contains(resp, []byte(msg)) {
		t.Errorf("%s %s: %d %s, want 422 with %q", method, path, code, resp, msg)
	}
}

// untilAuthorized waits up to 30 s until RBAC lets c get path: a binding
// applies a moment after it is created.
func untilAuthorized(t *testing.T, c *client, path string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		code, resp := c.Do(t, http.MethodGet, path, nil)
		if code != http.StatusForbidden {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: %d %s, want it authorized within 30 s", path, code, resp)
		}
	}
}

// untilDenied waits up to 30 s until a policy denies c's request with
// msg: a policy applies a moment after it is created. It sends dry runs.
func untilDenied(t *testing.T, c *client, method, path string, body any, msg string) {
	t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		code, resp := c.Do(t, method, path+sep+"dryRun=All", body)
		if code == http.StatusUnprocessableEntity && bytes.Contains(resp, []byte(msg)) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s: %d %s, want 422 with %q within 30 s", method, path, code, resp, msg)
		}
	}
}
