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
	"flag"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
)

var upgradeBase = flag.String("upgrade-base", "", "the commit whose chart and images the tests of an upgrade install first")

// TestUpgradeRollback installs the chart and images of -upgrade-base on
// kind with a relay on each worker, then applies HEAD's CRDs, upgrades to
// HEAD, rolls back with helm rollback and upgrades again. After each step
// the relays are the Pods they were, each block has the state it had, and
// dra-voip-node and voip-controller run the step's images without having
// ended. A failed run keeps its snapshots, logs and helm history in
// -evidence, if set.
func TestUpgradeRollback(t *testing.T) {
	k, want, head := baseRun(t)
	for _, s := range []struct {
		name   string
		args   []string
		images []string
	}{
		{"upgrade", upgradeTo(head), head},
		{"rollback", []string{"rollback", "dra-voip", "1", "--wait", "--timeout", "5m"}, k.c.Images},
		{"second upgrade", upgradeTo(head), head},
	} {
		if out, err := k.c.Helm(s.args...); err != nil {
			t.Fatalf("%s: %v: %s", s.name, err, out)
		}
		var got served
		if _, ok := kind.WaitFor(180*time.Second, func() bool { got = k.serving(); return got.equal(want) }); !ok {
			k.snapshot(s.name)
			t.Errorf("after the %s: relays %v and blocks %v, want %v and %v", s.name, got.relays, got.blocks, want.relays, want.blocks)
		}
		k.podsRan(s.name, s.images)
	}
}

// upgradeTo returns the arguments of a helm upgrade to HEAD's chart with images.
func upgradeTo(images []string) []string {
	return []string{"upgrade", "dra-voip", "deployments/helm/dra-voip", "--reset-then-reuse-values", "--wait", "--timeout", "5m",
		"--set", "images.node=" + images[0], "--set", "images.controller=" + images[1],
		"--set", "relay.image=" + images[2], "--set", "relay.rtpengineImage=" + images[3]}
}

// baseRun installs the chart and images of -upgrade-base with values on kind,
// runs a relay on each worker, and then applies HEAD's CRDs. It returns what
// the cluster serves and HEAD's images there. The run's Root is HEAD's.
func baseRun(t *testing.T, values ...string) (k *caseRun, want served, head []string) {
	t.Helper()
	if *upgradeBase == "" {
		t.Fatal("no -upgrade-base")
	}
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	out, err = kind.Command(root, "git", "rev-parse", "--verify", *upgradeBase+"^{commit}")
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.TrimSpace(string(out))
	t.Logf("base commit %s", commit)
	// A worktree per base, kept with its image records, so that the next
	// run does not build the base's images again.
	base := filepath.Join(root, "_output", "upgrade-base", commit)
	if _, err := os.Stat(base); err != nil {
		if _, err := kind.Command(root, "git", "worktree", "add", "--detach", base, commit); err != nil {
			t.Fatal(err)
		}
	}
	recs := images(t, root)
	// The base runs HEAD's RTPengine image, which its record names.
	rec, err := os.ReadFile(filepath.Join(root, "_output", "images", "rtpengine.json"))
	if err == nil {
		err = os.MkdirAll(filepath.Join(base, "_output", "images"), 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(base, "_output", "images", "rtpengine.json"), rec, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if *evidence != "" {
		dir = filepath.Join(*evidence, t.Name())
	}
	c := kind.NewCluster(t, base, t.TempDir(), images(t, base), *inventorySeed, values...)
	k = &caseRun{t: t, c: c, r: &VariantRun{}, dir: dir}
	// Cleanups run last first, so this one runs before the cluster's delete.
	t.Cleanup(func() {
		if t.Failed() {
			k.keepFailed()
		}
	})
	k.inventory()
	want = k.relayOnEach()
	t.Logf("before the upgrade: relays %v, blocks %v", want.relays, want.blocks)

	c.Root = root
	if head, err = kind.LoadImages(t.Context(), root, c.Runtime, c.Name, recs); err != nil {
		t.Fatal(err)
	}
	// Helm upgrades no CRDs, so the rollback keeps HEAD's.
	out, err = kind.Command(root, "make", "apply-crds", "KUBECTL=kubectl --kubeconfig "+filepath.Join(c.Dir, "kubeconfig"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("make apply-crds: %s", out)
	return k, want, head
}

// relayOnEach runs relay-1 and relay-2 in voip-ns1, one on each worker, and
// returns what the cluster then serves.
func (k *caseRun) relayOnEach() served {
	for i, name := range []string{"relay-1", "relay-2"} {
		k.add("voip-ns1", name, k.c.Workers[i])
		if _, ok := kind.WaitFor(300*time.Second, func() bool { r, _ := k.relay("voip-ns1", name); return ready(r.Pod) }); !ok {
			k.t.Fatalf("%s was not Ready in 300 s", name)
		}
	}
	// Decision 11 gives a new taint 10 s to reach the slice, which shows a
	// relay's block untainted, then Prepared, before Starting.
	var want served
	if _, ok := kind.WaitFor(15*time.Second, func() bool {
		want = k.serving()
		return allStarting(want.relays, want.blocks, 2, len(k.c.Workers))
	}); !ok {
		k.t.Fatalf("relays %v and blocks %v after 15 s, want relay-1 and relay-2 and a Starting block on each worker", want.relays, want.blocks)
	}
	return want
}

// keepFailed saves the helm history, an API snapshot and the logs of a
// failed run in k's directory, in that order, so that each part stays when
// a later one stops at a broken worker.
func (k *caseRun) keepFailed() {
	out, err := k.c.Helm("history", "dra-voip")
	if err != nil {
		k.t.Log(err)
	}
	k.save("helm-history", "harness-log", "helm-history.txt", out)
	if out, err = k.c.Snapshot(); err != nil {
		k.t.Log(err)
	}
	k.save("snapshot-failed", "api-snapshot", "snapshots/failed.json", out)
	// logs keeps one dra-voip-node log per worker, which can have two Pods in a handover.
	var pods corev1.PodList
	if err = k.get(&pods, "-n", "dra-voip-system", "pods"); err != nil {
		k.t.Log(err)
	}
	for _, p := range pods.Items {
		if p.Labels["app.kubernetes.io/name"] != "dra-voip-node" {
			continue
		}
		if out, err = k.podLog(p.Name, "--all-containers"); err != nil {
			k.t.Log(err)
		}
		k.save(runjson.ID(p.Name), "component-log", "logs/"+p.Name+".log", out)
	}
	k.logs()
}

// served is what an upgrade or a rollback keeps: the Pod UID of each
// relay voip-ns1's ledger lists, and each block's published state.
type served struct {
	relays, blocks map[string]string
}

func (s served) equal(o served) bool {
	return maps.Equal(s.relays, o.relays) && maps.Equal(s.blocks, o.blocks)
}

// serving returns the relays of the ledger whose Pods are there and
// Ready, by the UID the ledger holds, and the blocks of the slices.
func (k *caseRun) serving() served {
	s := served{relays: map[string]string{}, blocks: map[string]string{}}
	var l corev1.ConfigMap
	if err := k.get(&l, "configmap", "voip-relays-ledger", "-n", "voip-ns1"); err != nil {
		k.t.Fatal(err)
	}
	for name, uid := range l.Data {
		if r, _ := k.relay("voip-ns1", name); string(r.Pod.UID) == uid && ready(r.Pod) {
			s.relays[name] = uid
		}
	}
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	for _, sl := range list.Items {
		if sl.Spec.NodeName == nil {
			continue
		}
		for _, d := range sl.Spec.Devices {
			s.blocks[*sl.Spec.NodeName+"/"+d.Name] = DeviceState(d)
		}
	}
	return s
}

// podsRan fails the test unless dra-voip-node on each worker and
// voip-controller run images' first two without having ended, as a node
// that refused its state database would have.
func (k *caseRun) podsRan(step string, images []string) {
	for i, app := range []struct {
		name string
		pods int
	}{{"dra-voip-node", len(k.c.Workers)}, {"voip-controller", 1}} {
		var pods corev1.PodList
		if err := k.get(&pods, "pods", "-n", "dra-voip-system", "-l", "app.kubernetes.io/name="+app.name); err != nil {
			k.t.Fatal(err)
		}
		if len(pods.Items) != app.pods {
			k.t.Errorf("after the %s: %d %s Pods, want %d", step, len(pods.Items), app.name, app.pods)
		}
		for _, p := range pods.Items {
			if err := ran(p, images[i]); err != nil {
				k.t.Errorf("after the %s: %s on %s: %v", step, p.Name, p.Spec.NodeName, err)
			}
		}
	}
}
