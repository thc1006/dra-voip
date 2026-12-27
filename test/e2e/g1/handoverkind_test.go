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
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// TestNodeHandover rolls dra-voip-node on kind with node.handover and
// maxSurge 1, with a relay on each worker. A release that works replaces
// every Pod. One that cannot commit to state.db stops at one worker, whose
// old Pod serves it again, and the other worker keeps its Pod. After
// each step the relays and their blocks are as before.
func TestNodeHandover(t *testing.T) {
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	dir := t.TempDir()
	if *evidence != "" {
		dir = filepath.Join(*evidence, "TestNodeHandover")
	}
	c := kind.NewCluster(t, root, t.TempDir(), images(t, root), *inventorySeed, "node.metricsPort=0", "node.handover=true",
		"node.updateStrategy.maxSurge=1", "node.updateStrategy.maxUnavailable=0")
	k := &caseRun{t: t, c: c, r: &VariantRun{}, dir: dir}
	t.Cleanup(func() {
		if t.Failed() {
			k.keepFailed()
		}
	})
	k.inventory()
	want := k.relayOnEach()

	good := k.nodeImage("e2e-handover")
	k.setNodeImage(good)
	k.surged()
	k.podsRan("handover", []string{good, c.Images[1]})
	k.stillServing("the handover", want)

	before := map[string]corev1.Pod{}
	for _, w := range c.Workers {
		before[w] = k.nodePods(w)[0]
		// Only a build with the dravoip_faults tag reads it.
		entries := fmt.Sprintf(`[{"point": %q, "action": "error", "errno": 5, "count": 1000000}]`, fault.StoreCommitErrorBefore)
		if _, err := c.Exec(w, "sh", "-c", `printf %s "$1" >/var/lib/dra-voip/faults.json`, "sh", entries); err != nil {
			t.Fatal(err)
		}
	}
	k.setNodeImage(k.nodeImage("e2e-bad", "-tags", "dravoip_faults"))
	var hit string // the worker that has a Pod of the bad release
	took, ok := kind.WaitFor(8*time.Minute, func() bool {
		for _, w := range c.Workers {
			if old, bad := split(k.nodePods(w), before[w]); bad != nil {
				hit = w
				return old != nil && restarts(*bad) > 0 && k.servedBy(w) == string(old.UID)
			}
		}
		return false
	})
	if !ok {
		t.Fatalf("the old Pod on %q did not take the node back", hit)
	}
	t.Logf("%s after the upgrade the old Pod on %s was ready again", took, hit)
	// Longer than minReadySeconds and than the bad Pod's next starts.
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		for _, w := range c.Workers {
			old, bad := split(k.nodePods(w), before[w])
			if old == nil || !ready(*old) || restarts(*old) != restarts(before[w]) || (bad != nil) != (w == hit) || bad != nil && ready(*bad) {
				t.Fatalf("%s: old Pod %v, new Pod %v; want the old one ready on each worker and a new one only on %s", w, podState(old), podState(bad), hit)
			}
			if by := k.servedBy(w); by != string(old.UID) {
				t.Fatalf("%s: /readyz passes for Pod %q, want the old Pod %s", w, by, old.UID)
			}
		}
	}
	k.stillServing("the bad release", want)
	if hits, err := c.Exec(hit, "cat", "/var/lib/dra-voip/fault-hits.log"); err != nil || len(hits) == 0 {
		t.Errorf("fault-hits.log on %s: %q, %v; want the failed commit", hit, hits, err)
	}

	k.setNodeImage(good)
	k.surged()
	k.stillServing("the return to the good release", want)
}

// surged waits for the end of a rolling update that works. The DaemonSet
// controller deletes the last old Pod only after the update counts as done.
func (k *caseRun) surged() {
	k.t.Helper()
	if err := k.rolledOut(); err != nil {
		k.t.Fatal(err)
	}
	for _, w := range k.c.Workers {
		if _, ok := kind.WaitFor(time.Minute, func() bool { return len(k.nodePods(w)) == 1 }); !ok {
			k.t.Fatalf("%s still has %d dra-voip-node Pods", w, len(k.nodePods(w)))
		}
	}
}

// servedBy returns the UID of the Pod for which /readyz on worker answers
// 200, or "". Ready alone also holds for a Pod that stands by.
func (k *caseRun) servedBy(worker string) string {
	out, err := k.c.Exec(worker, "curl", "-sf", "-m", "2", "-o", "/dev/null", "-w", "%header{"+publish.PodHeader+"}", "http://"+publish.ReadyzAddr.String()+"/readyz")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// split returns before's Pod and another one among pods, nil for none.
func split(pods []corev1.Pod, before corev1.Pod) (old, other *corev1.Pod) {
	for i, p := range pods {
		if p.UID == before.UID {
			old = &pods[i]
		} else {
			other = &pods[i]
		}
	}
	return old, other
}

// restarts returns how often p's container was started again.
func restarts(p corev1.Pod) int32 {
	if len(p.Status.ContainerStatuses) == 0 {
		return 0
	}
	return p.Status.ContainerStatuses[0].RestartCount
}

func podState(p *corev1.Pod) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprintf("%s ready %v, %d restarts", p.Name, ready(*p), restarts(*p))
}

// stillServing fails the test unless, after step, the relays and blocks
// come to be want within 180 s.
func (k *caseRun) stillServing(step string, want served) {
	k.t.Helper()
	var got served
	if _, ok := kind.WaitFor(180*time.Second, func() bool { got = k.serving(); return got.equal(want) }); !ok {
		k.t.Errorf("after %s: relays %v and blocks %v, want %v and %v", step, got.relays, got.blocks, want.relays, want.blocks)
	}
}
