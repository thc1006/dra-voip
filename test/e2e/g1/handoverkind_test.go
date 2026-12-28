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
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// handoverValues are the chart's values for a handover.
var handoverValues = []string{"node.metricsPort=0", "node.handover=true", "node.updateStrategy.maxSurge=1", "node.updateStrategy.maxUnavailable=0"}

// handoverRun installs the chart with values on kind, runs a relay on each
// worker and returns what the cluster then serves.
func handoverRun(t *testing.T, values ...string) (*caseRun, served) {
	t.Helper()
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	dir := t.TempDir()
	if *evidence != "" {
		dir = filepath.Join(*evidence, t.Name())
	}
	k := &caseRun{t: t, c: kind.NewCluster(t, root, t.TempDir(), images(t, root), *inventorySeed, values...), r: &VariantRun{}, dir: dir}
	t.Cleanup(func() {
		if t.Failed() {
			k.keepFailed()
		}
	})
	k.inventory()
	return k, k.relayOnEach()
}

// TestNodeHandover rolls dra-voip-node on kind with node.handover and
// maxSurge 1, with a relay on each worker. A release that works replaces
// every Pod. One that cannot commit to state.db stops at one worker, whose
// old Pod serves it again, and the other worker keeps its Pod. After
// each step the relays and their blocks are as before.
func TestNodeHandover(t *testing.T) {
	k, want := handoverRun(t, handoverValues...)
	c := k.c

	good := k.nodeImage("e2e-handover")
	k.setNodeImage(good)
	k.surged()
	k.podsRan("handover", []string{good, c.Images[1]})
	k.stillServing("the handover", want)

	before := map[string]corev1.Pod{}
	for _, w := range c.Workers {
		before[w] = k.nodePods(w)[0]
		k.commitFault(w, `"action": "error", "errno": 5`)
	}
	k.setNodeImage(k.nodeImage("e2e-bad", "-tags", "dravoip_faults"))
	var hit string // the worker that has a Pod of the bad release
	took, ok := kind.WaitFor(8*time.Minute, func() bool {
		for _, w := range c.Workers {
			if old, bad := split(k.nodePods(w), before[w]); bad != nil {
				hit = w
				by, _ := k.servedBy(w)
				return old != nil && restarts(*bad) > 0 && by == string(old.UID)
			}
		}
		return false
	})
	if !ok {
		t.Fatalf("the old Pod on %q did not take the node back", hit)
	}
	t.Logf("%s after the upgrade the old Pod on %s was ready again", took, hit)
	// Longer than minReadySeconds and than the bad Pod's next starts.
	k.holds(90*time.Second, before, hit)
	k.stillServing("the bad release", want)
	if hits, err := c.Exec(hit, "cat", "/var/lib/dra-voip/fault-hits.log"); err != nil || len(hits) == 0 {
		t.Errorf("fault-hits.log on %s: %q, %v; want the failed commit", hit, hits, err)
	}

	k.setNodeImage(good)
	k.surged()
	k.stillServing("the return to the good release", want)
}

// TestNodeHandoverFromOld upgrades a dra-voip-node that runs without
// node.handover to one with it and maxSurge 1 in one step. The old Pod does
// not yield, so the new one waits for the lock, not ready, on one worker.
// With maxSurge 0 the same upgrade then goes through.
func TestNodeHandoverFromOld(t *testing.T) {
	k, want := handoverRun(t, "node.metricsPort=0")
	before := map[string]corev1.Pod{}
	for _, w := range k.c.Workers {
		before[w] = k.nodePods(w)[0]
	}
	k.setValues("surge", handoverValues...)
	hit := ""
	if _, ok := kind.WaitFor(3*time.Minute, func() bool {
		for _, w := range k.c.Workers {
			if _, p := split(k.nodePods(w), before[w]); p != nil && !containerStartedAt(*p).IsZero() {
				hit = w
			}
		}
		return hit != ""
	}); !ok {
		t.Fatal("no new Pod ran in 3 minutes")
	}
	k.holds(time.Minute, before, hit)
	k.stillServing("the upgrade with maxSurge 1", want)

	k.setValues("no-surge", "node.updateStrategy.maxSurge=0", "node.updateStrategy.maxUnavailable=1")
	k.surged()
	for _, w := range k.c.Workers {
		if old, _ := split(k.nodePods(w), before[w]); old != nil {
			t.Errorf("%s: %s, want a new Pod", w, podState(old))
		}
	}
	k.stillServing("the upgrade with maxSurge 0", want)
}

// TestNodeHandoverKilled kills, in a handover, the new Pod while it holds the
// lock, then the old Pod that serves the node again. The old Pod serves after
// the first kill. A release that works then replaces every Pod, and no kill
// ends a relay or changes a block.
func TestNodeHandoverKilled(t *testing.T) {
	k, want := handoverRun(t, handoverValues...)
	before := map[string]corev1.Pod{}
	for _, w := range k.c.Workers {
		before[w] = k.nodePods(w)[0]
		// The new Pod stops in its first commit, with the lock.
		k.commitFault(w, `"action": "pause", "file": "/var/lib/dra-voip/go"`)
	}
	k.setNodeImage(k.nodeImage("e2e-paused", "-tags", "dravoip_faults"))
	var hit, id string // the worker, and the new Pod's container there
	if _, ok := kind.WaitFor(5*time.Minute, func() bool {
		for _, w := range k.c.Workers {
			if _, err := k.c.Exec(w, "test", "-s", "/var/lib/dra-voip/fault-hits.log"); err != nil {
				continue
			}
			if _, p := split(k.nodePods(w), before[w]); p != nil && !containerStartedAt(*p).IsZero() {
				hit, id = w, containerID(*p)
			}
		}
		return id != ""
	}); !ok {
		t.Fatal("no new Pod took the lock in 5 minutes")
	}
	if by, ok := k.servedBy(hit); ok {
		t.Fatalf("/readyz on %s passes for Pod %q while the new Pod is in its first commit", hit, by)
	}
	k.kill(hit, id)
	old := string(before[hit].UID)
	took, ok := kind.WaitFor(time.Minute, func() bool { by, _ := k.servedBy(hit); return by == old })
	if !ok {
		t.Fatalf("the old Pod on %s does not serve a minute after the new one was killed", hit)
	}
	t.Logf("%s after the kill of the new Pod the old one on %s served", took, hit)
	k.holds(30*time.Second, before, hit)
	k.stillServing("the kill of the new Pod", want)

	k.kill(hit, containerID(before[hit]))
	if _, ok := kind.WaitFor(time.Minute, func() bool {
		p, _ := split(k.nodePods(hit), before[hit])
		return p == nil || restarts(*p) > restarts(before[hit])
	}); !ok {
		t.Fatalf("the old Pod on %s runs on a minute after its container was killed", hit)
	}
	k.setNodeImage(k.nodeImage("e2e-handover"))
	k.surged()
	k.stillServing("the kill of the old Pod", want)
}

// commitFault has each commit to state.db on worker do action, in a build
// with the dravoip_faults tag; no other reads it.
func (k *caseRun) commitFault(worker, action string) {
	k.t.Helper()
	entries := fmt.Sprintf(`[{"point": %q, %s, "count": 1000000}]`, fault.StoreCommitErrorBefore, action)
	if _, err := k.c.Exec(worker, "sh", "-c", `printf %s "$1" >/var/lib/dra-voip/faults.json`, "sh", entries); err != nil {
		k.t.Fatal(err)
	}
}

// containerID returns the ID of p's container as crictl takes it.
func containerID(p corev1.Pod) string {
	_, id, _ := strings.Cut(p.Status.ContainerStatuses[0].ContainerID, "://")
	return id
}

// kill ends container id on worker with SIGKILL.
func (k *caseRun) kill(worker, id string) {
	k.t.Helper()
	if _, err := k.c.Exec(worker, "crictl", "stop", "--timeout", "0", id); err != nil {
		k.t.Fatal(err)
	}
}

// setValues upgrades the chart with values and saves helm's output as name.
func (k *caseRun) setValues(name string, values ...string) {
	k.t.Helper()
	out, err := k.c.Helm("upgrade", "dra-voip", "deployments/helm/dra-voip", "--reuse-values", "--set", strings.Join(values, ","))
	k.save(runjson.ID("helm-"+name), "harness-log", "helm-"+name+".txt", out)
	if err != nil {
		k.t.Fatal(err)
	}
}

// holds fails the test unless, for d, before's Pods serve their workers and
// only hit has a new Pod, which is not ready.
func (k *caseRun) holds(d time.Duration, before map[string]corev1.Pod, hit string) {
	k.t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		for _, w := range k.c.Workers {
			old, other := split(k.nodePods(w), before[w])
			if old == nil || !ready(*old) || restarts(*old) != restarts(before[w]) || (other != nil) != (w == hit) || other != nil && ready(*other) {
				k.t.Fatalf("%s: old Pod %v, new Pod %v; want the old one ready on each worker and a new one only on %s", w, podState(old), podState(other), hit)
			}
			want := string(old.UID)
			if !strings.Contains(fmt.Sprint(old.Spec.Containers[0].Args), "--handover-dir=") {
				want = "" // it does not name itself
			}
			if by, ok := k.servedBy(w); !ok || by != want {
				k.t.Fatalf("%s: /readyz passes: %v, for Pod %q; want the old Pod %s", w, ok, by, old.UID)
			}
		}
	}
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

// servedBy reports whether /readyz on worker answers 200, and the UID of
// the Pod it names, if any. Ready alone also holds for a Pod that stands by.
func (k *caseRun) servedBy(worker string) (pod string, ok bool) {
	out, err := k.c.Exec(worker, "curl", "-sf", "-m", "2", "-o", "/dev/null", "-w", "%header{"+publish.PodHeader+"}", "http://"+publish.ReadyzAddr.String()+"/readyz")
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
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
