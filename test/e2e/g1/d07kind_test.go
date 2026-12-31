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
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	planner "github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d07Variants are D07's variants.
var d07Variants = []string{"corrupt", "removed-same-boot", "removed-with-run-mirror", "force-delete-window"}

// d07Files are what each variant does to the first worker's files while
// dra-voip-node is off it: overwrite page $1 of state.db with random
// bytes, or remove it, with the generation mirror in /run/dra-voip too.
var d07Files = map[string]string{
	"corrupt":                 "dd if=/dev/urandom of=/var/lib/dra-voip/state.db bs=4096 seek=\"$1\" count=1 conv=notrunc status=none",
	"removed-same-boot":       "rm /var/lib/dra-voip/state.db",
	"removed-with-run-mirror": "rm /var/lib/dra-voip/state.db && find /run/dra-voip -mindepth 1 -delete && test -z \"$(ls -A /run/dra-voip)\"",
}

// killWait is well above the 3.9 s kubelet took to report a kill on CI.
const killWait = 20 * time.Second

// d07 runs a variant of D07 on the first worker, where relay-1 runs:
// dra-voip-node leaves the worker, its files change, and it comes back.
func (k *caseRun) d07(variant string) []Observation {
	worker := k.c.Workers[0]
	k.inventory()
	if variant == "force-delete-window" {
		k.faultImage()
	}
	rl := k.relayOn(worker)
	k.snapshot("1-running")
	if variant == "force-delete-window" {
		return []Observation{k.stale(worker, rl)}
	}
	r := Recovery{Node: worker, Conflict: variant != "removed-same-boot", Kill: variant == "corrupt"}
	eo := k.record(worker)
	for _, b := range eo.Spec.Blocks {
		r.Blocks = append(r.Blocks, b.Name)
	}
	r.Conflicts = [2]int{len(eo.Status.Conflicts), -1}
	// Decision 11 gives a new taint 10 s to reach the slice; waiting for it
	// keeps the watch from starting on a version from before relay-1.
	block := rl.Claim.Status.Allocation.Devices.Results[0].Device
	if _, ok := kind.WaitFor(15*time.Second, func() bool { return k.taint(worker, block) != "" }); !ok {
		r.Untainted, r.Served = block, !StartedAt(k.nodePods(worker)).IsZero()
	}
	file := filepath.Join(k.dir, "watches", "slices.json")
	sw, err := k.c.Watch(file, "resourceslices", "--field-selector", "spec.nodeName="+worker)
	if err != nil {
		k.t.Fatal(err)
	}
	var corrupted string
	if !k.nodeAway(worker, true) {
		r.Setup = "dra-voip-node did not leave " + worker + " in 120 s"
	} else {
		before := k.sha256(worker, "/var/lib/dra-voip/state.db")
		page := uint64(0)
		if variant == "corrupt" {
			if page, err = rootPage(k.stateFile(worker, "away")); err != nil {
				k.t.Fatal(err)
			}
		}
		if _, err := k.c.Exec(worker, "sh", "-c", d07Files[variant], "sh", strconv.FormatUint(page, 10)); err != nil {
			r.Setup = err.Error()
		}
		switch corrupted = k.sha256(worker, "/var/lib/dra-voip/state.db"); {
		case variant != "corrupt":
		case corrupted == before:
			r.Setup = "state.db kept its SHA-256 " + before
		default:
			r.Setup = cmp.Or(r.Setup, notCorrupt(k.verify(worker, eo)))
		}
	}
	k.snapshot("2-away")
	back := time.Now()
	r.Return = k.nodeBack(worker)
	kind.WaitFor(120*time.Second, func() bool { r.Quarantines = k.quarantines(); return len(r.Quarantines) >= len(r.Blocks) })
	r.Conflicts[1] = len(k.record(worker).Status.Conflicts)
	// kubelet reports the kill after dra-voip-node made the BlockQuarantine.
	wait := time.Duration(0)
	if r.Kill {
		wait = killWait
	}
	kind.WaitFor(wait, func() bool {
		var p corev1.Pod
		if err := k.get(&p, "-n", "voip-ns1", "pod", "relay-1"); err != nil {
			k.t.Fatal(err)
		}
		r.Killed, r.Relay = Killed(p)
		r.OOM = OOMTime(p)
		return r.Killed
	})
	k.snapshot("3-back")
	r.Record = k.logsAs("back-")[worker]
	var in Recovered
	if variant == "corrupt" {
		a := k.archived(worker, corrupted, string(rl.Claim.UID))
		in.Archived = &a
	}
	exitFile := filepath.Join(k.dir, "watches", "slices-exit.json")
	xw, err := k.c.Watch(exitFile, "resourceslices", "--field-selector", "spec.nodeName="+worker)
	if err != nil {
		k.t.Fatal(err)
	}
	r.Whole = sw.Stop()
	if r.Slices, err = kind.Objects[resourceapi.ResourceSlice](file); err != nil {
		k.t.Fatal(err)
	}
	if _, err := k.c.Kubectl("delete", "-n", "voip-ns1", "pod/relay-1", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	var unseen error
	_, deleted := kind.WaitFor(120*time.Second, func() bool {
		var p corev1.Pod
		var ok bool
		ok, unseen = gone(k.get(&p, "-n", "voip-ns1", "pod", "relay-1"), "relay-1")
		return ok
	})
	o := OldClaim{UID: string(rl.Claim.UID), Gone: deleted, Unseen: text(unseen), Start: back, End: time.Now()}
	k.snapshot("4-relay-1-deleted")
	if variant == "corrupt" {
		o.Record = k.logsAs("deleted-")[worker]
	}
	x := k.exit(worker, eo, deleted, unseen)
	x.Whole = xw.Stop()
	if x.Slices, err = kind.Objects[resourceapi.ResourceSlice](exitFile); err != nil {
		k.t.Fatal(err)
	}
	x.Record = append(x.Record, k.logs()[worker]...)
	if variant == "corrupt" {
		// kubelet can be quiet once the Pod is gone; after the exit its
		// journal runs past End.
		o.Journal = k.kubeletJournal(worker, o.End)
		in.Old = &o
	}
	in.Recovery, in.Exit = r, x
	return judged(k, "d07", in).Judge()
}

// text returns err's message, or nothing without an error.
func text(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// verify runs dra-voip-node state verify, built from this tree, on the
// state.db of node, whose record is eo, and saves and returns its line,
// or the error when it wrote none.
func (k *caseRun) verify(node string, eo v1alpha1.EndpointOwnership) []byte {
	tool := filepath.Join(k.t.TempDir(), "dra-voip-node")
	if _, err := kind.Command(k.c.Root, "env", "CGO_ENABLED=0", "go", "build", "-o", tool, "./cmd/dra-voip-node"); err != nil {
		k.t.Fatal(err)
	}
	if _, err := kind.Command(k.c.Root, k.c.Runtime, "cp", tool, node+":/usr/local/bin/dravoip-node"); err != nil {
		k.t.Fatal(err)
	}
	owner := eo.Spec.Owners[len(eo.Spec.Owners)-1]
	out, err := k.c.Exec(node, "dravoip-node", "state", "verify", "/var/lib/dra-voip/state.db", owner.MachineUUID, "0")
	if len(out) == 0 && err != nil {
		out = []byte(err.Error())
	}
	k.save("state-verify", "harness-log", "state-verify.txt", out)
	return out
}

// exit takes D07's way out on node once relay-1's Pod was deleted, or
// was not seen gone for unseen: it transfers eo to the same machine and
// waits up to 60 s for row 7, and restarts dra-voip-node if it did not
// come; then it retires every old block, adds one and runs relay-2 there.
func (k *caseRun) exit(node string, eo v1alpha1.EndpointOwnership, deleted bool, unseen error) Exit {
	x := Exit{Node: node}
	for _, b := range eo.Spec.Blocks {
		x.Old = append(x.Old, b.Name)
	}
	switch {
	case unseen != nil:
		x.Setup = "relay-1's Pod was not seen gone: " + unseen.Error()
		return x
	case !deleted:
		x.Setup = "relay-1's Pod was still there 120 s after its delete"
		return x
	}
	// voip-controller never makes a name of its ledger again.
	kind.WaitFor(30*time.Second, func() bool {
		var p corev1.Pod
		err := k.get(&p, "-n", "voip-ns1", "pod", "relay-1")
		if _, err := gone(err, "relay-1"); err != nil {
			x.Unseen = err.Error()
		}
		x.Recreated = err == nil
		return x.Recreated
	})
	tool := filepath.Join(k.t.TempDir(), "dra-voip-plan")
	if _, err := kind.Command(k.c.Root, "go", "build", "-o", tool, "./cmd/dra-voip-plan"); err != nil {
		k.t.Fatal(err)
	}
	plan := func(step string, args ...string) {
		out, err := kind.Command(k.c.Root, tool, append(args, "-kubeconfig", filepath.Join(k.c.Dir, "kubeconfig"))...)
		k.save(runjson.ID("plan-"+step), "harness-log", "plan-"+step+".txt", out)
		if err != nil {
			x.Errors = append(x.Errors, fmt.Sprintf("%s: %v: %s", args[0], err, strings.TrimSpace(string(out))))
		}
	}
	owner := eo.Spec.Owners[len(eo.Spec.Owners)-1]
	plan("transfer", "transfer", "-realm", eo.Spec.Realm, "-ip", eo.Spec.LocalIP, "-node", node, "-machine-uuid", owner.MachineUUID,
		"-statement", "the test removed or corrupted state.db; this machine has no other copy")
	inits := func() bool {
		var done bool
		x.Inits, done = Initialized(node, x.Old, k.record(node), k.quarantines())
		return done
	}
	if _, ok := kind.WaitFor(60*time.Second, inits); !ok {
		x.Restarted, x.Record = true, k.logs()[node]
		b, err := os.ReadFile(filepath.Join(k.dir, "logs", "dra-voip-node-"+node+".log"))
		if err != nil {
			k.t.Fatal(err)
		}
		k.save("dra-voip-node-before-restart", "component-log", "logs/dra-voip-node-before-restart.log", b)
		for _, p := range k.nodePods(node) {
			if _, err := k.c.Kubectl("delete", "-n", "dra-voip-system", "pod", p.Name); err != nil {
				k.t.Fatal(err)
			}
			maps.DeleteFunc(k.first, func(_ podKey, uid types.UID) bool { return uid == p.UID })
		}
		kind.WaitFor(180*time.Second, func() bool { return !StartedAt(k.nodePods(node)).IsZero() })
		kind.WaitFor(120*time.Second, inits)
	}
	k.snapshot("5-transferred")
	for _, b := range x.Old {
		plan("retire-"+b, "retire", "-record", eo.Name, "-block", b, "-witness-source", "none")
	}
	cur := k.record(node)
	var eos v1alpha1.EndpointOwnershipList
	if err := k.get(&eos, "endpointownerships"); err != nil {
		k.t.Fatal(err)
	}
	next, err := NextBlock(cur, eos.Items)
	if err != nil {
		k.t.Fatal(err)
	}
	next.Retired = false
	b, err := json.Marshal(planner.Output{APIVersion: "plan.dra.voip/v1alpha1", Kind: "Plan", Records: []planner.OutputRecord{{Name: cur.Name,
		NodeName: node, Realm: cur.Spec.Realm, LocalIP: cur.Spec.LocalIP, IPFamily: cur.Spec.IPFamily, Blocks: append(cur.Spec.Blocks, next)}}})
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("exit-plan", "harness-log", "exit-plan.json", b)
	plan("add-block", "add-block", "-plan", filepath.Join(k.dir, "exit-plan.json"), "-record", cur.Name, "-witness-source", "none")
	x.New = next.Name
	if b, err = k.c.Kubectl("get", "endpointownership", cur.Name, "-o", "json"); err != nil {
		k.t.Fatal(err)
	}
	k.save("record-exit", "api-snapshot", "record-exit.json", b)
	if _, err := kind.Command(k.c.Root, "hack/kind/nft.sh", node, filepath.Join(k.dir, "record-exit.json")); err != nil {
		k.t.Fatal(err)
	}
	k.add("voip-ns1", "relay-2", node)
	kind.WaitFor(300*time.Second, func() bool { x.Relay, _ = k.relay("voip-ns1", "relay-2"); return ready(x.Relay.Pod) })
	// relay drops its read errors; read the Pod again if it returned none.
	if x.Relay.Pod.UID == "" {
		_, err := gone(k.get(&x.Relay.Pod, "-n", "voip-ns1", "pod", "relay-2"), "relay-2")
		x.Unread = text(err)
	}
	k.snapshot("6-exited")
	return x
}

// kubeletJournal saves and returns kubelet's journal on node, with
// microseconds and the time zone, once it has a line from end on.
func (k *caseRun) kubeletJournal(node string, end time.Time) string {
	var b []byte
	var err error
	// Workers' kubelets log their housekeeping every 2 s.
	_, covered := kind.WaitFor(30*time.Second, func() bool {
		b, err = k.c.Exec(node, "journalctl", "-u", "kubelet", "--no-pager", "-o", "short-iso-precise")
		_, _, last := kubeletLines(string(b))
		return err != nil || !last.Before(end)
	})
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("kubelet-journal", "component-log", "logs/kubelet-"+node+"-iso.log", b)
	if !covered {
		k.t.Fatalf("kubelet's journal on %s still ended before %s 30 s later", node, end)
	}
	return string(b)
}

// TestKubeletJournal gives each case's judge the journal of a node whose
// kubelet logs nothing from End until after the first read. It needs no
// cluster:
//
//	go test ./test/e2e/g1 -tags e2e -count=1 -run TestKubeletJournal
func TestKubeletJournal(t *testing.T) {
	s, o := shared(), released()
	for _, c := range []struct {
		name    string
		journal string
		end     time.Time
		judge   func(journal string) Observation
	}{
		{"K04", s.Journal, s.End, func(j string) Observation { s.Journal = j; return NoSecondPrepare(s) }},
		{"D07", o.Journal, o.End, func(j string) Observation { o.Journal = j; return UnprepareAfterCorrupt(o) }},
	} {
		dir := t.TempDir()
		var early strings.Builder
		for l := range strings.Lines(c.journal) {
			if _, _, at := kubeletLines(l); at.Before(c.end) {
				early.WriteString(l)
			}
		}
		// The runtime prints the lines from end on only from its second call.
		for name, b := range map[string]string{"early": early.String(), "all": c.journal, "runtime": "#!/bin/sh\nif [ -e read ]; then cat all; else cat early; fi\ntouch read\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		k := &caseRun{t: t, c: &kind.Cluster{Root: dir, Runtime: filepath.Join(dir, "runtime")}, r: &VariantRun{}, dir: dir}
		if got := c.judge(k.kubeletJournal("worker", c.end)); got.Result != "holds" {
			t.Errorf("%s: %s %q, want holds", c.name, got.Result, got.Reasons)
		}
	}
}

// unprepareFault fails every revocation's write with EIO until
// faults.json is removed.
const unprepareFault = `[{"point":"unprepare/revoke-write","action":"error","errno":5,"count":1000}]`

// stale runs force-delete-window on a dra-voip-node built with fault
// points: while it is off node, relay-1's Pod and claim are
// force-deleted, and a Pod that only sleeps, bound to node, gets a claim
// whose allocation and reservation the test identity writes as relay-1's
// block, as the scheduler would not give a tainted block. Then
// dra-voip-node comes back with unprepareFault, which keeps kubelet's
// Unprepare of relay-1's claim failing until the record shows a Prepare
// of the new claim refused; then the fault goes, for up to 300 s each.
func (k *caseRun) stale(node string, rl Relay) Observation {
	block := rl.Claim.Status.Allocation.Devices.Results[0].Device
	c := check{kind: "d07-stale-holder-kept"}
	if !k.nodeAway(node, true) {
		c.voidf("precondition", "dra-voip-node did not leave %s in 120 s", node)
		return c.done()
	}
	if _, err := k.c.Kubectl("delete", "-n", "voip-ns1", "pod/relay-1", "--grace-period=0", "--force"); err != nil {
		k.t.Fatal(err)
	}
	var unseen error
	if _, ok := kind.WaitFor(60*time.Second, func() bool {
		var cl resourceapi.ResourceClaim
		var ok bool
		ok, unseen = gone(k.get(&cl, "-n", "voip-ns1", "resourceclaim", rl.Claim.Name), rl.Claim.Name)
		return ok
	}); !ok {
		k.t.Fatalf("relay-1's claim %s was not seen gone 60 s after relay-1's delete: %v", rl.Claim.Name, unseen)
	}
	k.snapshot("2-deleted")
	k.sleeper(node, k.c.Images[3], true)
	var taker Relay
	if _, ok := kind.WaitFor(60*time.Second, func() bool { var ok bool; taker, ok = k.relay("voip-ns1", "sleeper"); return ok }); !ok {
		k.t.Fatal("the sleeper had no claim in 60 s")
	}
	reserved := []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: "sleeper", UID: taker.Pod.UID}}
	alloc, err := json.Marshal(map[string]any{"status": map[string]any{"reservedFor": reserved, "allocation": resourceapi.AllocationResult{
		Devices: resourceapi.DeviceAllocationResult{Results: []resourceapi.DeviceRequestAllocationResult{
			{Request: "endpoint", Driver: "dra.voip", Pool: node, Device: block}}},
		NodeSelector: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{
			{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{node}}}}}}}}})
	if err != nil {
		k.t.Fatal(err)
	}
	out, err := k.c.Kubectl("--as", k.allocationWriter(), "patch", "-n", "voip-ns1", "resourceclaim", taker.Claim.Name,
		"--subresource", "status", "--type", "merge", "-p", string(alloc))
	k.save("allocation", "harness-log", "allocation.txt", out)
	if err != nil {
		k.t.Fatal(err)
	}
	if _, err := k.c.Exec(node, "sh", "-c", `printf %s "$1" > /var/lib/dra-voip/faults.json`, "fault", unprepareFault); err != nil {
		k.t.Fatal(err)
	}
	k.save("faults", "harness-log", "faults.json", []byte(unprepareFault))
	if back := k.nodeBack(node); !back.inTime() {
		k.snapshot("3-not-back")
		k.logs()
		if gaps := back.Gaps(); len(gaps) > 0 {
			c.voidf("precondition", "dra-voip-node did not start again on %s within %s: %s", node, startWithin, strings.Join(gaps, "; "))
		} else {
			c.fail("dra-voip-node did not start again on %s within %s", node, startWithin)
		}
		return c.done()
	}
	kind.WaitFor(300*time.Second, func() bool { return k.seen(node, "prepare-result", string(taker.Claim.UID), true) })
	if _, err := k.c.Exec(node, "rm", "-f", "/var/lib/dra-voip/faults.json"); err != nil {
		k.t.Fatal(err)
	}
	kind.WaitFor(300*time.Second, func() bool { return k.seen(node, "unprepare-result", string(rl.Claim.UID), false) })
	k.snapshot("3-released")
	hits := k.faultHits(node, "unprepare/revoke-write", "error")
	return StaleHolder(judged(k, "stale", Stale{Record: k.logs()[node], Block: block,
		Old: string(rl.Claim.UID), Taker: string(taker.Claim.UID), Hits: hits}))
}

// seen reads the record on node without saving it, for an event of kind
// for claim: refused by item 3 or 4, or else without an error.
func (k *caseRun) seen(node, kind, claim string, refused bool) bool {
	return slices.ContainsFunc(k.nodeRecord(node), func(e events.Event) bool {
		var d struct{ Claim, Error string }
		if e.Kind != kind || json.Unmarshal(e.Data, &d) != nil || d.Claim != claim {
			return false
		}
		if refused {
			return refusal(d.Error)
		}
		return d.Error == ""
	})
}

// nodeRecord reads the record on node without saving it, as far as it can
// be read.
func (k *caseRun) nodeRecord(node string) []events.Event {
	pods := k.nodePods(node)
	if len(pods) != 1 {
		return nil
	}
	b, _ := k.c.Kubectl("logs", "-n", "dra-voip-system", pods[0].Name)
	record, _ := ReadEvents(bytes.NewReader(b))
	return record
}

// waitRecord waits up to 60 s for an event on node not older than at, so
// that the record can show what did not come before at.
func (k *caseRun) waitRecord(node string, at time.Time) {
	kind.WaitFor(60*time.Second, func() bool {
		r := k.nodeRecord(node)
		return len(r) > 0 && r[len(r)-1].Realtime >= at.UnixNano()
	})
}

// record returns node's EndpointOwnership, the one whose last owner it is.
func (k *caseRun) record(node string) v1alpha1.EndpointOwnership {
	var eos v1alpha1.EndpointOwnershipList
	if err := k.get(&eos, "endpointownerships"); err != nil {
		k.t.Fatal(err)
	}
	for _, eo := range eos.Items {
		if o := eo.Spec.Owners; len(o) > 0 && o[len(o)-1].NodeName == node {
			return eo
		}
	}
	k.t.Fatalf("no EndpointOwnership of %s", node)
	return v1alpha1.EndpointOwnership{}
}

// nodeAway keeps dra-voip-node off node, by an affinity of its
// DaemonSet, or lets it back, and reports whether, when away, its Pod
// left node within 120 s.
func (k *caseRun) nodeAway(node string, away bool) bool {
	patch := `{"spec":{"template":{"spec":{"affinity":null}}}}`
	if away {
		patch = fmt.Sprintf(`{"spec":{"template":{"spec":{"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":`+
			`{"nodeSelectorTerms":[{"matchExpressions":[{"key":"kubernetes.io/hostname","operator":"NotIn","values":[%q]}]}]}}}}}}}`, node)
	}
	if _, err := k.c.Kubectl("patch", "-n", "dra-voip-system", "daemonset", "dra-voip-node", "--type", "merge", "-p", patch); err != nil {
		k.t.Fatal(err)
	}
	if !away {
		return true
	}
	_, gone := kind.WaitFor(120*time.Second, func() bool { return len(k.nodePods(node)) == 0 })
	k.settle()
	return gone
}

// settle waits for the roll-out, as a change of the DaemonSet replaces the
// other worker's Pod too: one read before its first line has an empty log,
// which reads as lost.
func (k *caseRun) settle() {
	if err := k.rolledOut(); err != nil {
		k.t.Log(err)
	}
}

// nodeBack lets dra-voip-node back on node and returns what was seen of
// the node until it started there, or until 10 s after startWithin, as
// kubelet reports a start later.
func (k *caseRun) nodeBack(node string) *Return {
	var ds appsv1.DaemonSet
	if err := k.get(&ds, "-n", "dra-voip-system", "daemonset", "dra-voip-node"); err != nil {
		k.t.Fatal(err)
	}
	r := &Return{}
	_, err := k.c.Exec(node, "crictl", "inspecti", "-q", ds.Spec.Template.Spec.Containers[0].Image)
	r.Image = err == nil
	file := filepath.Join(k.dir, "watches", "node.json")
	w, err := k.c.Watch(file, "nodes", "--field-selector", "metadata.name="+node)
	if err != nil {
		k.t.Fatal(err)
	}
	r.Back = time.Now()
	k.nodeAway(node, false)
	kind.WaitFor(startWithin+10*time.Second, func() bool {
		pods := k.nodePods(node)
		r.Pod, r.Started = len(pods) > 0, StartedAt(pods)
		return !r.Started.IsZero()
	})
	r.Whole = w.Stop()
	if r.Nodes, err = kind.Objects[corev1.Node](file); err != nil {
		k.t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"image": r.Image, "pod": r.Pod, "watchWhole": r.Whole, "back": r.Back, "started": r.Started, "gaps": r.Gaps()})
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("node-back", "harness-log", "node-back.json", b)
	k.settle()
	return r
}

// nodePods returns the dra-voip-node Pods on node, and notes the first
// ones for logs.
func (k *caseRun) nodePods(node string) []corev1.Pod {
	var pods corev1.PodList
	if err := k.get(&pods, "-n", "dra-voip-system", "pods", "-l", "app.kubernetes.io/name=dra-voip-node",
		"--field-selector", "spec.nodeName="+node); err != nil {
		k.t.Fatal(err)
	}
	k.first.see(pods.Items...)
	return pods.Items
}

// quarantines lists the BlockQuarantines.
func (k *caseRun) quarantines() []v1alpha1.BlockQuarantine {
	var bqs v1alpha1.BlockQuarantineList
	if err := k.get(&bqs, "blockquarantines"); err != nil {
		k.t.Fatal(err)
	}
	return bqs.Items
}

// sha256 returns the SHA-256 of file on node, "" when it is not there.
func (k *caseRun) sha256(node, file string) string {
	out, err := k.c.Exec(node, "sh", "-c", "test ! -e "+file+" || sha256sum "+file)
	if err != nil {
		k.t.Fatal(err)
	}
	sum, _, _ := strings.Cut(string(out), " ")
	return strings.TrimSpace(sum)
}

// archived reads what D07's corrupt variant keeps on node after
// dra-voip-node came back; claim is relay-1's.
func (k *caseRun) archived(node, corrupted, claim string) Archived {
	a := Archived{Corrupted: corrupted, Claim: claim, Files: k.sums(node, "claim-files-back", files.CDIDir, files.ClaimsDir),
		Archive: k.sums(node, "archive", archiveDir)}
	if values, err := stateValues(k.stateFile(node, "back")); err == nil {
		a.State = values
	}
	var evs corev1.EventList
	if err := k.get(&evs, "events", "-A"); err != nil {
		k.t.Fatal(err)
	}
	for _, e := range evs.Items {
		a.Messages = append(a.Messages, e.Message)
	}
	return a
}
