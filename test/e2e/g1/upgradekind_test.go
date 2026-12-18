//go:build e2e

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

package g1

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/kind"
	corev1 "k8s.io/api/core/v1"
)

// TestRelayRulesUpgrade upgrades the chart on kind to another relay
// command. The ledger write of a new name with the rules from before the
// upgrade, as the old voip-controller sends it, is refused, and the new
// controller admits a relay and creates its Pod under the new rules.
func TestRelayRulesUpgrade(t *testing.T) {
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	c := kind.NewCluster(t, root, t.TempDir(), images(t, root), *inventorySeed)
	if _, err := c.AddRelay(t, "voip-ns1", "relay-1", ""); err != nil {
		t.Fatal(err)
	}
	before := relayRules(t, c)
	waitRelay(t, c, "relay-1", before)

	if out, err := c.Helm("upgrade", "dra-voip", "deployments/helm/dra-voip", "--reuse-values", "--set", "relay.demoMedia=true",
		"--wait", "--timeout", "5m"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	after := relayRules(t, c)
	if after == before {
		t.Fatalf("--relay-rules %s before and after the upgrade, want them to differ", after)
	}
	var l corev1.ConfigMap
	if err := c.Get(&l, "configmap", "voip-relays-ledger", "-n", "voip-ns1"); err != nil {
		t.Fatal(err)
	}
	l.Data["relay-old"] = ""
	l.Annotations["dra.voip/relay-rules"] = before
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	const msg = "a new relay name in voip-relays-ledger needs dra.voip/relay-rules of the installed chart"
	replace := []string{"replace", "-f", file, "--as", "system:serviceaccount:dra-voip-system:voip-controller"}
	// helm --wait does not wait for the API server to enforce the new policy.
	kind.WaitFor(10*time.Second, func() bool {
		_, err := c.Kubectl(append(replace, "--dry-run=server")...)
		return err != nil && strings.Contains(err.Error(), msg)
	})
	_, err = c.Kubectl(replace...)
	if err == nil || !strings.Contains(err.Error(), msg) {
		t.Errorf("the old controller's admission of relay-old: %v, want %q", err, msg)
	}

	if _, err := c.AddRelay(t, "voip-ns1", "relay-2", ""); err != nil {
		t.Fatal(err)
	}
	p := waitRelay(t, c, "relay-2", after)
	if cmd := p.Spec.Containers[0].Command; !slices.Contains(cmd, "--demo-media") {
		t.Errorf("relay-2 runs %q, want --demo-media as the upgraded chart has it", cmd)
	}
}

// relayRules returns the --relay-rules of voip-controller's Deployment.
func relayRules(t *testing.T, c *kind.Cluster) string {
	t.Helper()
	var d struct {
		Spec struct{ Template corev1.PodTemplateSpec }
	}
	if err := c.Get(&d, "deployment", "voip-controller", "-n", "dra-voip-system"); err != nil {
		t.Fatal(err)
	}
	for _, a := range d.Spec.Template.Spec.Containers[0].Args {
		if h, ok := strings.CutPrefix(a, "--relay-rules="); ok {
			return h
		}
	}
	t.Fatal("voip-controller has no --relay-rules")
	return ""
}

// waitRelay waits until voip-ns1's ledger holds relay name with its Pod's
// UID under rules, and returns the Pod.
func waitRelay(t *testing.T, c *kind.Cluster, name, rules string) corev1.Pod {
	t.Helper()
	var l corev1.ConfigMap
	var p corev1.Pod
	_, ok := kind.WaitFor(120*time.Second, func() bool {
		if c.Get(&l, "configmap", "voip-relays-ledger", "-n", "voip-ns1") != nil ||
			l.Data[name] == "" || l.Annotations["dra.voip/relay-rules"] != rules {
			return false
		}
		return c.Get(&p, "pod", name, "-n", "voip-ns1") == nil && string(p.UID) == l.Data[name]
	})
	if !ok {
		t.Fatalf("ledger %v with annotations %v after 120 s, want %s with its Pod UID under rules %s", l.Data, l.Annotations, name, rules)
	}
	return p
}
