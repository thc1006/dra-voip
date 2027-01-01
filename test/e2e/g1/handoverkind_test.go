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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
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
	k.pluginBack()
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
	if _, p := split(k.nodePods(hit), before[hit]); p == nil || restarts(*p) != 0 {
		t.Errorf("%s: %s, want a new Pod that waits for the lock without a restart", hit, podState(p))
	}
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

// TestNodeHandoverUpAndDown upgrades -upgrade-base, a release without
// node.handover, to HEAD with it and then to another image with maxSurge 1.
// It sets maxSurge back to 0, rolls back to the base and does both upgrades
// again. After each step the relays and their blocks are as before.
func TestNodeHandoverUpAndDown(t *testing.T) {
	k, want, head := baseRun(t, "node.metricsPort=0")
	good := k.nodeImage("e2e-handover")
	step := func(name string, images []string, args ...string) {
		t.Helper()
		if out, err := k.c.Helm(args...); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		k.surged()
		k.podsRan(name, images)
		k.stillServing("the "+name, want)
	}
	up := func(nth string) {
		t.Helper()
		step(nth+" upgrade", head, append(upgradeTo(head), "--set", "node.handover=true")...)
		step(nth+" handover", []string{good, head[1]}, "upgrade", "dra-voip", "deployments/helm/dra-voip", "--reuse-values",
			"--set", strings.Join(handoverValues, ",")+",images.node="+good)
		for _, w := range k.c.Workers {
			log, err := k.podLog(k.nodePods(w)[0].Name)
			if err != nil || !strings.Contains(string(log), "asked the holder to yield answer=yield") {
				t.Errorf("%s, %s: the old Pod did not yield (%v): %s", w, nth+" handover", err, log)
			}
		}
	}
	up("first")
	k.setValues("no-surge", "node.updateStrategy.maxSurge=0", "node.updateStrategy.maxUnavailable=1")
	step("rollback", k.c.Images, "rollback", "dra-voip", "1", "--wait", "--timeout", "5m")
	up("second")
	k.pluginBack()
}

// TestNodeHandoverKilled kills, in a handover, the new Pod while it holds the
// lock, then the old Pod that serves the node again. The old Pod serves after
// the first kill. A release that works then replaces every Pod, and no kill
// ends a relay or changes a block.
func TestNodeHandoverKilled(t *testing.T) {
	k, want := handoverRun(t, handoverValues...)
	before, hit, p := k.pausedRollout()
	if by, ok := k.servedBy(hit); ok {
		t.Fatalf("/readyz on %s passes for Pod %q while the new Pod is in its first commit", hit, by)
	}
	k.kill(hit, containerID(p))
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
	good := k.nodeImage("e2e-handover")
	k.setNodeImage(good)
	k.wakeController(good)
	k.surged()
	k.stillServing("the kill of the old Pod", want)
}

// TestNodeHandoverAPIAway has no API server in a handover for a minute, from
// when the new Pod holds the lock. That Pod keeps the lock, is not ready
// meanwhile, and serves the node once the API server is back. The rollout
// then ends, and the relays and their blocks are as before.
func TestNodeHandoverAPIAway(t *testing.T) {
	k, want := handoverRun(t, handoverValues...)
	_, hit, p, start := k.handoverWithoutAPI()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		if pod, status := k.readyz(hit); pod != string(p.UID) || status != "503" {
			t.Fatalf("without an API server /readyz on %s answers %q for Pod %q, want 503 for the new Pod %s", hit, status, pod, p.UID)
		}
	}
	start()
	took, ok := kind.WaitFor(2*time.Minute, func() bool { by, _ := k.servedBy(hit); return by == string(p.UID) })
	if !ok {
		t.Fatalf("the new Pod on %s does not serve 2 minutes after the API server was back", hit)
	}
	t.Logf("%s after the API server was back the new Pod on %s served", took, hit)
	k.controllersBack()
	k.surged()
	if now := k.nodePods(hit)[0]; now.UID != p.UID || restarts(now) != 0 {
		t.Errorf("%s: %s, want %s without a restart", hit, podState(&now), p.Name)
	}
	k.stillServing("the return of the API server", want)
	k.pluginAway()
}

// TestNodeHandoverAPIAwayLong is TestNodeHandoverAPIAway without an API
// server for longer than a new Pod has to become ready. The new Pod gives
// the lock back, and the old one serves the node once the API server is
// back. The other worker keeps its old Pod. The rollout ends once the new
// Pod is deleted.
func TestNodeHandoverAPIAwayLong(t *testing.T) {
	k, want := handoverRun(t, handoverValues...)
	before, hit, p, start := k.handoverWithoutAPI()
	old := string(before[hit].UID)
	took, ok := kind.WaitFor(6*time.Minute, func() bool {
		pod, status := k.readyz(hit)
		if status == "200" {
			t.Fatalf("/readyz on %s passes for Pod %q without an API server", hit, pod)
		}
		return pod == old
	})
	if !ok {
		t.Fatalf("the old Pod on %s does not have the lock again after %s", hit, took)
	}
	t.Logf("%s after the start of the new Pod the old one on %s had the lock again", time.Since(containerStartedAt(p)), hit)
	start()
	took, ok = kind.WaitFor(2*time.Minute, func() bool { by, _ := k.servedBy(hit); return by == old })
	if !ok {
		t.Fatalf("the old Pod on %s does not serve 2 minutes after the API server was back", hit)
	}
	t.Logf("%s after the API server was back the old Pod on %s served", took, hit)
	k.stillServing("the return of the API server", want)
	k.controllersBack()
	k.holds(time.Minute, before, hit)
	k.stillServing("the return of the controllers", want)

	if _, err := k.c.Kubectl("delete", "pod", "-n", "dra-voip-system", p.Name); err != nil {
		t.Fatal(err)
	}
	k.surged()
	k.stillServing("the deletion of the new Pod", want)
	k.pluginAway()
}

// TestNodeRolloutAPIAway has no API server for 4 minutes while a release that
// never gets ready is on one worker, with the chart's update strategy. The
// other worker's /readyz stays 200 all that time. It keeps its old Pod, also
// once the controllers lead again.
func TestNodeRolloutAPIAway(t *testing.T) {
	for _, c := range []struct {
		name string
		away func(*caseRun) (start func())
		curl string // the exit code of curl to the API server then
	}{{"stopped", (*caseRun).stopAPIServer, "7"}, {"dropped", (*caseRun).dropAPIServer, "28"}} {
		t.Run(c.name, func(t *testing.T) {
			k, _ := handoverRun(t)
			before, hit, _ := k.pausedRollout()
			other := k.c.Workers[0]
			if other == hit {
				other = k.c.Workers[1]
			}
			if code := k.curlAPIServer(other); code != "0" {
				t.Fatalf("curl to the API server on %s: exit code %s, want 0", other, code)
			}
			start := c.away(k)
			if code := k.curlAPIServer(other); code != c.curl {
				t.Fatalf("curl to the API server on %s with it away: exit code %s, want %s", other, code, c.curl)
			}
			// Longer than silentAfter of internal/publish.
			for begin := time.Now(); time.Since(begin) < 4*time.Minute; time.Sleep(time.Second) { //nolint:forbidigo // poll interval
				if _, status := k.readyz(other); status != "200" {
					t.Fatalf("/readyz on %s answers %q %v after the API server went, want 200", other, status, time.Since(begin).Round(time.Second))
				}
			}
			start()
			k.controllersBack()
			for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(time.Second) { //nolint:forbidigo // poll interval
				if old, p := split(k.nodePods(other), before[other]); old == nil || old.DeletionTimestamp != nil || p != nil {
					t.Fatalf("%s: old Pod %s, new Pod %s; want the old one, and a new one only on %s", other, podState(old), podState(p), hit)
				}
			}
		})
	}
}

// pausedRollout rolls out a release whose Pods stop in their first commit,
// with the lock, until a worker has /var/lib/dra-voip/go. It returns the Pods
// from before, the worker where a new Pod stopped, and that Pod.
func (k *caseRun) pausedRollout() (before map[string]corev1.Pod, hit string, stopped corev1.Pod) {
	k.t.Helper()
	before = map[string]corev1.Pod{}
	for _, w := range k.c.Workers {
		before[w] = k.nodePods(w)[0]
		k.commitFault(w, `"action": "pause", "file": "/var/lib/dra-voip/go"`)
	}
	k.setNodeImage(k.nodeImage("e2e-paused", "-tags", "dravoip_faults"))
	if _, ok := kind.WaitFor(5*time.Minute, func() bool {
		for _, w := range k.c.Workers {
			if _, err := k.c.Exec(w, "test", "-s", "/var/lib/dra-voip/fault-hits.log"); err != nil {
				continue
			}
			if _, p := split(k.nodePods(w), before[w]); p != nil && !containerStartedAt(*p).IsZero() {
				hit, stopped = w, *p
			}
		}
		return hit != ""
	}); !ok {
		k.t.Fatal("no new Pod took the lock in 5 minutes")
	}
	return before, hit, stopped
}

// handoverWithoutAPI stops the API server once a new Pod has the lock, then
// lets that Pod go on. It returns what pausedRollout does, and a func that
// starts the API server again.
func (k *caseRun) handoverWithoutAPI() (before map[string]corev1.Pod, hit string, p corev1.Pod, start func()) {
	k.t.Helper()
	before, hit, p = k.pausedRollout()
	start = k.stopAPIServer()
	for _, w := range k.c.Workers {
		if _, err := k.c.Exec(w, "touch", "/var/lib/dra-voip/go"); err != nil {
			k.t.Fatal(err)
		}
	}
	if _, ok := kind.WaitFor(time.Minute, func() bool { pod, _ := k.readyz(hit); return pod == string(p.UID) }); !ok {
		k.t.Fatalf("/readyz on %s does not answer for the new Pod %s in a minute", hit, p.UID)
	}
	return before, hit, p, start
}

// stopAPIServer stops the API server, and returns a func that starts it
// again as apiServerBack does.
func (k *caseRun) stopAPIServer() (start func()) {
	k.t.Helper()
	const manifest, away = "/etc/kubernetes/manifests/kube-apiserver.yaml", "/root/kube-apiserver.yaml"
	node := k.c.Name + "-control-plane"
	if _, err := k.c.Exec(node, "mv", manifest, away); err != nil {
		k.t.Fatal(err)
	}
	start = k.apiServerBack(node, "mv", away, manifest)
	if _, ok := kind.WaitFor(2*time.Minute, func() bool {
		id, err := k.c.Exec(node, "crictl", "ps", "-q", "--name", "^kube-apiserver$")
		return err == nil && len(id) == 0
	}); !ok {
		k.t.Fatal("the API server runs 2 minutes after its manifest went")
	}
	return start
}

// dropAPIServer drops each packet to the API server, so that a call to it
// times out, and returns a func that ends this as stopAPIServer's does. IPv6
// goes off on the node and stays so: ip6tables may need a kernel module.
func (k *caseRun) dropAPIServer() (start func()) {
	k.t.Helper()
	const rule = " INPUT -p tcp --dport 6443 -j DROP"
	const noIPv6 = " && { [ ! -e /proc/sys/net/ipv6 ] || sysctl -qw net.ipv6.conf.eth0.disable_ipv6=1; }"
	node := k.c.Name + "-control-plane"
	if _, err := k.c.Exec(node, "sh", "-c", "iptables -w -I"+rule+noIPv6); err != nil {
		k.t.Fatal(err)
	}
	return k.apiServerBack(node, "sh", "-c", "iptables -w -D"+rule)
}

// curlAPIServer returns the exit code of a curl from worker to the API server.
func (k *caseRun) curlAPIServer(worker string) string {
	out, _ := k.c.Exec(worker, "sh", "-c", `curl -sk -m 5 -o /dev/null "$0"; echo $?`, "https://"+k.c.Name+"-control-plane:6443/livez")
	return strings.TrimSpace(string(out))
}

// apiServerBack returns a func that runs cmd on node once and then waits
// until the API server answers. The end of the test calls it too.
func (k *caseRun) apiServerBack(node string, cmd ...string) func() {
	start := sync.OnceFunc(func() {
		if _, err := k.c.Exec(node, cmd...); err != nil {
			k.t.Error(err)
		}
		if _, ok := kind.WaitFor(3*time.Minute, func() bool { _, err := k.c.Kubectl("get", "--raw=/readyz"); return err == nil }); !ok {
			k.t.Errorf("the API server does not answer 3 minutes after %q", cmd)
		}
	})
	k.t.Cleanup(start)
	return start
}

// controllersBack waits until kube-controller-manager and kube-scheduler,
// which end without an API server, lead again.
func (k *caseRun) controllersBack() {
	k.t.Helper()
	from := time.Now()
	for _, name := range []string{"kube-controller-manager", "kube-scheduler"} {
		if _, ok := kind.WaitFor(6*time.Minute, func() bool {
			var l coordinationv1.Lease
			err := k.get(&l, "lease", name, "-n", "kube-system")
			return err == nil && l.Spec.RenewTime != nil && l.Spec.RenewTime.After(from)
		}); !ok {
			k.t.Fatalf("%s does not lead 6 minutes after the API server was back", name)
		}
	}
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

// pluginAway logs and returns the longest time that kubelet on a worker had no
// connected plugin of dra-voip-node, and whether one deleted the node's
// ResourceSlices. Each worker's plugin must have gone and come back.
func (k *caseRun) pluginAway() (longest time.Duration, wiped bool) {
	k.t.Helper()
	for _, w := range k.c.Workers {
		r := ReadPlugin(k.kubeletJournal(w, time.Now()))
		var away time.Duration
		for _, g := range r.Gaps {
			away = max(away, g.To.Sub(g.From))
		}
		k.t.Logf("%s was without its plugin for %s, slices deleted: %t", w, away, len(r.Deleted) > 0)
		if n := len(r.Gaps); n == 0 || !r.Gaps[n-1].Back || len(r.Voids) > 0 {
			k.t.Errorf("%s: gaps %v, voids %q; want a plugin that went and came back in a whole journal", w, r.Gaps, r.Voids)
		}
		longest, wiped = max(longest, away), wiped || len(r.Deleted) > 0
	}
	return longest, wiped
}

// pluginBack fails the test if a worker was without its plugin for 30 s,
// after which kubelet deletes the node's ResourceSlices, or if one did that.
func (k *caseRun) pluginBack() {
	k.t.Helper()
	if away, wiped := k.pluginAway(); away >= 30*time.Second || wiped {
		k.t.Errorf("a worker was without its plugin for %s, slices deleted: %t; want less than 30 s and none", away, wiped)
	}
}

// wakeController annotates the DaemonSet once each worker has had a ready Pod
// of image for longer than minReadySeconds. After new Pods on two nodes get
// ready seconds apart, the DaemonSet controller may not sync again by itself.
func (k *caseRun) wakeController(image string) {
	k.t.Helper()
	available := func(p corev1.Pod) bool {
		return p.Spec.Containers[0].Image == image && slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue && time.Since(c.LastTransitionTime.Time) > 16*time.Second
		})
	}
	for _, w := range k.c.Workers {
		if _, ok := kind.WaitFor(3*time.Minute, func() bool { return slices.ContainsFunc(k.nodePods(w), available) }); !ok {
			k.t.Fatalf("no Pod of %s on %s was ready for 16 s", image, w)
		}
	}
	if _, err := k.c.Kubectl("annotate", "-n", "dra-voip-system", "daemonset/dra-voip-node", "dra-voip-e2e/wake=1"); err != nil {
		k.t.Fatal(err)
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
	pod, status := k.readyz(worker)
	if status != "200" {
		return "", false
	}
	return pod, true
}

// readyz returns the UID of the Pod that /readyz on worker names, if any,
// and its status, "000" without an answer.
func (k *caseRun) readyz(worker string) (pod, status string) {
	out, _ := k.c.Exec(worker, "curl", "-s", "-m", "2", "-o", "/dev/null", "-w", "%{http_code} %header{"+publish.PodHeader+"}", "http://"+publish.ReadyzAddr.String()+"/readyz")
	status, pod, _ = strings.Cut(strings.TrimSpace(string(out)), " ")
	return pod, status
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
