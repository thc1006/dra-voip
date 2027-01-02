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
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/thc1006/dra-voip/deployments/helm/dra-voip/helmtest"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// kubeconfig writes a kubeconfig of the env's admin, who impersonates user
// in groups unless user is "", and returns its path.
func kubeconfig(t *testing.T, e *env, user string, groups ...string) string {
	t.Helper()
	pair := e.admin.Transport.(*http.Transport).TLSClientConfig.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["env"] = &clientcmdapi.Cluster{Server: e.url, InsecureSkipTLSVerify: true}
	cfg.AuthInfos["admin"] = &clientcmdapi.AuthInfo{
		ClientCertificateData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}),
		ClientKeyData:         pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}),
		Impersonate:           user, ImpersonateGroups: groups,
	}
	cfg.Contexts["env"] = &clientcmdapi.Context{Cluster: "env", AuthInfo: "admin"}
	cfg.CurrentContext = "env"
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// runAcked runs cmd and, until it exits, acknowledges as the Kamailio
// executor each SetAuthority revision that it has not acknowledged.
func runAcked(t *testing.T, e *env, cmd *exec.Cmd) error {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	executor := e.As(executorUser, []string{"system:serviceaccounts"}, nil)
	sets := collection("dra.voip/v1alpha1", "SetAuthority", "")
	for {
		select {
		case err := <-done:
			return err
		case <-time.After(100 * time.Millisecond):
		}
		var l v1alpha1.SetAuthorityList
		fromObject(t, getObject(t, executor, sets), &l)
		for _, s := range l.Items {
			if s.Status.Revision == s.Spec.Revision {
				continue
			}
			s.Status = v1alpha1.SetAuthorityStatus{Revision: s.Spec.Revision, Incarnation: "tok-1", ReadBack: "Matched", Time: "2026-12-24T00:00:00Z"}
			// A conflict with the command's own write is tried again.
			if code, body := executor.Do(t, http.MethodPut, sets+"/"+s.Name+"/status", &s); code != http.StatusOK && code != http.StatusConflict {
				t.Fatalf("acknowledge %s: %d %s", s.Name, code, body)
			}
		}
	}
}

// Each subcommand of dra-voip-plan that reaches the cluster works for
// adminGroup with only the dra-voip-admin roles bound, and the requests it
// sends are the ones the cli: rows of helmtest.AdminUses name.
func TestRestrictedAdminPlan(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dra-voip-plan")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "github.com/thc1006/dra-voip/cmd/dra-voip-plan").CombinedOutput(); err != nil {
		t.Fatalf("go build dra-voip-plan: %v\n%s", err, out)
	}
	e, log := startAuditedEnv(t)
	install(t, e, append([]string{"--set", "adminGroup=ops"}, withKamailio...)...)
	mustCreate(t, e.Admin(), binding("Group", "ops", ""))
	events := binding("Group", "ops", "default")
	events["roleRef"].(map[string]any)["kind"] = "Role"
	mustCreate(t, e.Admin(), events)
	untilAuthorized(t, e.As("oncall", []string{"ops"}, nil), collection("v1", "Event", "default"))
	kubeconfig := kubeconfig(t, e, "oncall", "ops")

	// Requests before the first run are the setup's.
	seen := len(audited(t, e, log, "oncall"))
	used, denied := map[string]map[string]bool{}, map[string]bool{}
	run := func(want int, args ...string) {
		t.Helper()
		var out bytes.Buffer
		cmd := exec.CommandContext(t.Context(), bin, append(args, "-kubeconfig", kubeconfig)...)
		cmd.Stdout, cmd.Stderr = &out, &out
		err := runAcked(t, e, cmd)
		reqs := audited(t, e, log, "oncall")
		for _, r := range reqs[seen:] {
			if k := args[0] + ": " + r.perm; r.code == http.StatusForbidden && !denied[k] {
				denied[k] = true
				t.Errorf("%s: 403", k)
			}
			if used[args[0]] == nil {
				used[args[0]] = map[string]bool{}
			}
			used[args[0]][r.perm] = true
		}
		seen = len(reqs)
		if got := cmd.ProcessState.ExitCode(); got != want {
			t.Fatalf("dra-voip-plan %s: exit status %d, want %d: %v\n%s", strings.Join(args, " "), got, want, err, &out)
		}
	}

	// With no Node yet, they run on no node. No kube-apiserver Pod gives the
	// NodePort range, so both fail.
	run(1, "preflight", "-exec", "podman")
	run(1, "postinstall-check", "-exec", "podman")

	const name, uuidA, uuidB = "lab.10.77.0.11", "4c4c4544-0000-1000-8000-00000000000a", "4c4c4544-0000-1000-8000-00000000000b"
	for node, uuid := range map[string]string{"worker-a": uuidA, "worker-b": uuidB} {
		mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": node},
			"status": map[string]any{"nodeInfo": map[string]any{"systemUUID": uuid}}})
	}
	uuidFile := filepath.Join(dir, "product_uuid")
	if err := os.WriteFile(uuidFile, []byte(uuidA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(0, "enroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "worker-a", "-machine-uuid-from", "file", "-source", uuidFile,
		"-statement", "no machine served the address before")

	mustCreate(t, nodeAs(e, "worker-a"), map[string]any{"apiVersion": "v1", "kind": "Event",
		"metadata":       map[string]any{"name": "worker-a.reenroll", "namespace": "default"},
		"involvedObject": map[string]any{"kind": "Node", "name": "worker-a"}, "source": map[string]any{"component": "dra-voip-node"},
		"reason": endpoint.ReenrollReason, "message": endpoint.ReenrollReport(name, uuidA, 2)})
	run(0, "reenroll", "-realm", "lab", "-ip", "10.77.0.11", "-node", "worker-a", "-machine-uuid", uuidA, "-incarnation", "2")

	planFile := filepath.Join(dir, "plan.json")
	if out, err := exec.CommandContext(t.Context(), bin, "plan", "-inventory", "../../internal/plan/testdata/base-lab.json", "-o", planFile).CombinedOutput(); err != nil {
		t.Fatalf("dra-voip-plan plan: %v\n%s", err, out)
	}
	run(0, "add-block", "-plan", planFile, "-record", name, "-witness-source", "kamailio", "-address-partitions")

	path := collection("dra.voip/v1alpha1", "EndpointOwnership", "") + "/" + name
	var eo v1alpha1.EndpointOwnership
	fromObject(t, getObject(t, e.Admin(), path), &eo)
	if len(eo.Spec.Blocks) == 0 {
		t.Fatalf("%s has no blocks after add-block", name)
	}
	block := eo.Spec.Blocks[0].Name
	// The first run retires the block; the second disables its set once
	// the node reports the block Retired.
	run(0, "retire", "-record", name, "-block", block, "-witness-source", "kamailio")
	obj := getObject(t, e.Admin(), path)
	obj["status"] = map[string]any{"generation": 1, "writerIncarnation": 2, "txnID": strings.Repeat("2", 32),
		"bootNonce": strings.Repeat("3", 32), "writeID": strings.Repeat("4", 32),
		"retiredBlocks": []any{map[string]any{"name": block, "clean": true}}}
	allowed(t, nodeAs(e, "worker-a"), http.MethodPut, path+"/status", obj)
	run(0, "retire", "-record", name, "-block", block, "-witness-source", "kamailio")
	run(0, "release-range", "-record", name, "-advertised-ip", eo.Spec.Blocks[0].AdvertisedIP, "-first", fmt.Sprint(eo.Spec.Blocks[0].MediaFirst))

	obj = getObject(t, e.Admin(), path)
	obj["status"].(map[string]any)["conflicts"] = []any{map[string]any{"nodeName": "worker-b", "machineUUID": uuidB,
		"bootNonce": strings.Repeat("5", 32), "reason": "ForeignMachine", "at": "2026-12-24T00:00:00Z"}}
	allowed(t, nodeAs(e, "worker-b"), http.MethodPut, path+"/status", obj)
	run(0, "ack-conflicts", "-record", name)

	mustCreate(t, nodeAs(e, "worker-a"), record("RelayEpoch", "re-1", "worker-a"))
	run(0, "transfer", "-realm", "lab", "-ip", "10.77.0.11", "-node", "worker-b", "-machine-uuid", uuidB,
		"-fencing-ref", "destroy-1", "-statement", "worker-a's machine was destroyed")

	// The second run reads the HolderRelease that the first created.
	for range 2 {
		run(0, "clear-holder", "-node", "worker-a", "-block", block, "-claim-uid", "c")
	}
	// So does drain's, with the RelayDrain.
	for range 2 {
		run(0, "drain", "-node", "worker-a")
	}
	run(0, "end-calls", "-node", "worker-a")
	run(0, "force-stop", "-node", "worker-a")

	rows := map[string]bool{}
	for _, u := range helmtest.AdminUses {
		sub, ok := strings.CutPrefix(u.User, "cli:")
		if !ok {
			continue
		}
		perm := strings.Join(strings.Fields(u.Perm)[:2], " ") // without the object's name
		rows[perm] = true
		if !used[sub][perm] {
			t.Errorf("helmtest.AdminUses has %s for %s, which sent no such request", u.Perm, sub)
		}
	}
	for _, sub := range slices.Sorted(maps.Keys(used)) {
		for _, p := range slices.Sorted(maps.Keys(used[sub])) {
			if !rows[p] {
				t.Errorf("%s sent %s, and no cli: row of helmtest.AdminUses names it", sub, p)
			}
		}
	}
}
