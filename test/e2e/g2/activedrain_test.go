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

package g2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// drainRun is a run of the active-drain case that passes: call A, c1,
// through relay re-1 on block b0 of node w1, drained at drainAt; call B,
// c2, through re-2 on block b2; then re-3 on b0.
type drainRun struct {
	files     map[string]any // JSON files by name
	record    []events.Event
	drained   []journal.Record // sealed for e1
	other     []journal.Record
	counts    []byte
	gapB      int // the second ua-b heard nothing; -1 for none
	watch     []byte
	drainedAt string        // when re-1 logged its drain complete
	inviteB   string        // when call B's caller sent its INVITE; "" for no call B
	snapshot  time.Duration // after drainAt, of the waiting relay
}

func passingDrain() drainRun {
	block := func(name, ip string, first int64, set int32) v1alpha1.BlockEntry {
		return v1alpha1.BlockEntry{Name: name, AdvertisedIP: ip, MediaFirst: first, MediaLast: first + 255, KamailioSetID: set}
	}
	eo := func(ip string, blocks ...v1alpha1.BlockEntry) v1alpha1.EndpointOwnership {
		return v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "demo." + ip}, Spec: v1alpha1.EndpointOwnershipSpec{Blocks: blocks}}
	}
	re := func(name, node, block, claim, epoch, phase string) v1alpha1.RelayEpoch {
		r := epochOf(name, claim, epoch, phase)
		r.Spec.Node, r.Spec.Block = node, block
		return r
	}
	a := re("re-1", "w1", "b0", "u1", "e1", "Ended")
	a.Status.Node.EndReason = "PlannedEnd"
	waitingPod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-4"}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available: 1 cannot allocate all claims."}}}}
	return drainRun{
		files: map[string]any{
			"endpointownerships.json": v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{
				eo("10.89.0.3", block("b0", "10.89.0.3", 1024, 5000), block("b1", "10.89.0.3", 1300, 5001)),
				eo("10.89.0.4", block("b2", "10.89.0.4", 2000, 5002), block("b3", "10.89.0.4", 2300, 5003))}},
			"relayepoch-before.json":  re("re-1", "w1", "b0", "u1", "e1", "Registrable"),
			"relayepoch.json":         a,
			"relayepoch-other.json":   re("re-2", "w2", "b2", "u2", "e2", "Registrable"),
			"relayepochs-during.json": v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{re("re-1", "w1", "b0", "u1", "e1", "Draining"), re("re-2", "w2", "b2", "u2", "e2", "Registrable")}},
			"relayepochs.json":        v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{a, re("re-3", "w1", "b0", "u3", "e3", "Registrable")}},
			"blockquarantines.json":   quarantineList(nil),
			"during.json":             corev1.PodList{Items: []corev1.Pod{waitingPod}},
		},
		record: []events.Event{readyOf("u1", "e1", "b0"), at(moved("b0", "Serving", "Draining"), 0),
			at(moved("b0", "Draining", "Cleaning"), 115*time.Second), at(moved("b0", "Cleaning", "Cooling"), 116*time.Second),
			at(moved("b0", "Cooling", "Available"), 145*time.Second), prepared("u3"), readyOf("u3", "e3", "b0")},
		drained:   []journal.Record{{Kind: journal.Request, ID: "k1", CallID: "c1"}, {Kind: journal.Reply, ID: "k1", CallID: "c1", Result: "ok"}},
		other:     []journal.Record{{Kind: journal.Request, ID: "k2", CallID: "c2"}, {Kind: journal.Reply, ID: "k2", CallID: "c2", Result: "ok"}},
		counts:    flowing(110 * time.Second),
		gapB:      -1,
		watch:     watchOf("Registrable", "Draining", "DrainComplete", "Ended"),
		drainedAt: "12:02:04",
		inviteB:   "12:00:20",
		snapshot:  40 * time.Second,
	}
}

// flowing is a count a second from 10 s before drainAt to 150 s after,
// at 100 packets a second until stop after drainAt.
func flowing(stop time.Duration) []byte {
	var b strings.Builder
	var n int64
	for at := -10 * time.Second; at <= 150*time.Second; at += time.Second {
		fmt.Fprintf(&b, "%d packets %d\n", drainAt.Add(at).UnixNano(), n)
		if at < stop {
			n += 100
		}
	}
	return []byte(b.String())
}

// write lays r out in a new directory as activedrain.sh does.
func (r drainRun) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	file := func(name string, b []byte) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		must(os.WriteFile(filepath.Join(dir, name), b, 0o644))
	}
	for name, v := range r.files {
		b, err := json.Marshal(v)
		must(err)
		file(name, b)
	}
	var lines bytes.Buffer
	for _, e := range r.record {
		must(json.NewEncoder(&lines).Encode(e))
	}
	file("summary/node-w1-events.jsonl", lines.Bytes())
	file("counts.txt", r.counts)
	file("relayepochs-watch.json", r.watch)
	file("boot-ids.txt", []byte("b-1\nb-1\nb-1\n"))
	file("during-time.txt", []byte(fmt.Sprintln(drainAt.Add(r.snapshot).UnixNano())))
	invite := func(callee, callID, ip string, port int) (string, string) {
		in := "INVITE sip:" + callee + " SIP/2.0"
		return logged("TX", in, callID, "2 INVITE", "10.89.0.221", 4000) + logged("RX", "SIP/2.0 200 OK", callID, "2 INVITE", ip, port),
			logged("RX", in, callID, "5 INVITE", ip, port+2)
	}
	callerA, calleeA := invite("ua-b@10.89.0.222", "c1", "10.89.0.3", 1100)
	callerA = started + callerA + sipAt("12:02:00", logged("TX", "BYE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "3 BYE", "", 0))
	callerB, calleeB := invite("ua-d@10.89.0.224", "c2", "10.89.0.4", 2100)
	top := topology.G0a()
	for _, ua := range []struct {
		path, of, log string
		seconds, gap  int
	}{
		{"call-a/ua-a", "ua-b", callerA, 120, -1}, {"call-a/ua-b", "ua-a", started + calleeA, 120, r.gapB},
		{"call-b1/ua-c", "ua-d", started + sipAt(r.inviteB, callerB), 10, -1}, {"call-b1/ua-d", "ua-c", started + calleeB, 10, -1},
	} {
		if r.inviteB == "" && strings.HasPrefix(ua.path, "call-b") {
			continue
		}
		file(ua.path+"/out/pjsua.log", []byte(ua.log))
		must(wav.Write(filepath.Join(dir, ua.path, "out/rec.wav"), 8000, recording(t, top, ua.of, ua.seconds, ua.gap)))
	}
	for name, rs := range map[string][]journal.Record{"ng.journal": r.drained, "ng-other.journal": r.other} {
		j, err := journal.Create(filepath.Join(dir, name), 1<<16)
		must(err)
		must(j.Reserve(len(rs)))
		for _, rec := range rs {
			must(j.Append(rec))
		}
		if name == "ng.journal" {
			seal, err := j.Seal("e1")
			must(err)
			file("summary/relay-drained.log", []byte(fmt.Sprintf("time=2026-12-17T%s.000Z level=INFO msg=drained epoch=e1 seq=%d\n", r.drainedAt, seal.Seq)))
		}
		must(j.Close())
		must(os.Truncate(filepath.Join(dir, name), journal.Size))
	}
	return dir
}

func TestActiveDrain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*drainRun)
		want   []string // each in the error; none for a run that passes
	}{
		{name: "passes", change: func(*drainRun) {}},
		{name: "no counts", change: func(r *drainRun) { r.counts = []byte("x") }, want: []string{"setup: ", `count 1: "x"`}},
		{name: "media gap during the drain", change: func(r *drainRun) {
			r.gapB = 11
			r.counts = flowing(2 * time.Second)
		}, want: []string{"ua-b does not hear ua-a throughout: second 11", "0 packets a second from 12:00:12 to 12:00:13"}},
		{name: "B on the draining relay", change: func(r *drainRun) { r.drained, r.other = append(r.drained, r.other...), r.drained },
			want: []string{`the journal has calls ["c2"] besides c1`, "call-b1: the journal has no request of call c2"}},
		{name: "A's block reallocated early", change: func(r *drainRun) {
			r.record = append(r.record[:3], append([]events.Event{readyOf("u3", "e3", "b0")}, r.record[3:]...)...)
			r.files["relayepochs-during.json"] = v1alpha1.RelayEpochList{Items: append(r.files["relayepochs-during.json"].(v1alpha1.RelayEpochList).Items,
				r.files["relayepochs.json"].(v1alpha1.RelayEpochList).Items[1])}
		}, want: []string{"epoch e3 was ready on block b0 before the block was Available", "during the drain, RelayEpoch re-3 also had block b0"}},
		{name: "no call B", change: func(r *drainRun) { r.inviteB = "" }, want: []string{"setup: ", "no call B"}},
		{name: "B before the drain", change: func(r *drainRun) { r.inviteB = "12:00:05" },
			want: []string{"call-b1: its INVITE at 12:00:05, <nil>, is not between the drain at 12:00:10 and call A's BYE at 12:02:00"}},
		{name: "B after A's BYE", change: func(r *drainRun) { r.inviteB = "12:02:01" }, want: []string{"call-b1: its INVITE at 12:02:01"}},
		{name: "snapshot after A's BYE", change: func(r *drainRun) { r.snapshot = 111 * time.Second },
			want: []string{"the snapshot of the waiting relay at 12:02:01 came after call A's BYE at 12:02:00"}},
		{name: "unplanned end", change: func(r *drainRun) {
			a := r.files["relayepoch.json"].(v1alpha1.RelayEpoch)
			a.Status.Node.EndReason = "UnplannedEnd"
			r.files["relayepoch.json"] = a
		}, want: []string{`RelayEpoch re-1 is "Ended" for "UnplannedEnd", want Ended for PlannedEnd`}},
		{name: "quarantined", change: func(r *drainRun) {
			r.files["blockquarantines.json"] = v1alpha1.BlockQuarantineList{TypeMeta: metav1.TypeMeta{Kind: "List"}, Items: []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"},
				Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "CoolingInbound"}}}}
		}, want: []string{"BlockQuarantine q1 names block b0 for CoolingInbound"}},
		{name: "no quarantine list", change: func(r *drainRun) { r.files["blockquarantines.json"] = json.RawMessage("{}") },
			want: []string{"setup: blockquarantines.json has no items"}},
		{name: "phases out of order", change: func(r *drainRun) {
			r.watch = watchOf("Registrable", "Draining", "Registrable", "Ended")
			r.drainedAt = "12:02:06"
		}, want: []string{"RelayEpoch re-1 went from Draining back to Registrable", "block b0 went to Cleaning at 12:02:05, not after the drain complete at 12:02:06"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := passingDrain()
			tc.change(&r)
			err, void := ActiveDrain(r.write(t))
			if len(tc.want) == 0 && err != nil {
				t.Fatalf("ActiveDrain() = %v, want nil", err)
			}
			if void != nil {
				t.Errorf("ActiveDrain() void for %v, want nil", void)
			}
			for _, w := range tc.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("ActiveDrain() = %v, want %q in it", err, w)
				}
			}
		})
	}
}

// The draining relay gets no offer of the calls B, also none that it refuses.
func TestActiveDrainRefusedOffer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ why, want string }{
		{"admission closed: the relay drains", "the draining relay got an offer and refused it"},
		{"journal sealed: the relay drained", "the draining relay got an offer and refused it"},
		{"answer for a call-id already deleted", ""},
	} {
		r := passingDrain()
		dir := r.write(t)
		name := filepath.Join(dir, "summary", "relay-drained.log")
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		line := `time=2026-12-17T12:00:20.050Z level=WARN msg="NG request refused" err="` + tc.why + `"` + "\n"
		if err := os.WriteFile(name, append([]byte(line), b...), 0o644); err != nil {
			t.Fatal(err)
		}
		if err, _ := ActiveDrain(dir); (err != nil) != (tc.want != "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ActiveDrain() with %q refused = %v, want %q", tc.why, err, tc.want)
		}
	}
}

func TestActiveDrainCutJournal(t *testing.T) {
	for _, name := range []string{"ng.journal", "ng-other.journal"} {
		r := passingDrain()
		dir := r.write(t)
		if err := os.Truncate(filepath.Join(dir, name), 1<<16); err != nil {
			t.Fatal(err)
		}
		if err, _ := ActiveDrain(dir); err == nil || !strings.Contains(err.Error(), "setup: "+name+" has 65536 of ") {
			t.Errorf("ActiveDrain() with %s cut = %v, want a setup error", name, err)
		}
	}
}

// drainStubs stands in for the cluster of activedrain.sh, whose lib.sh it
// becomes. relay-1 on w1 carries call A, which ends at the driver's step
// for it. A list of all RelayEpochs after that has the next claim of
// relay-1's block, and the node has removed relay-1's journal by then.
const drainStubs = `source "$REPO/test/e2e/g2/lib.sh"
runtime=node kubectl=(objects)
g2_up() {
  relays=("ns1 relay-1" "ns2 relay-2") root=$out/repo cp_ip=192.0.2.1 subnet=192.0.2.0/24
  mkdir -p "$out/summary" "$root/_output/bin" "$out/nodes/uid-relay-1" "$out/nodes/uid-relay-2"
  for r in 1 2; do echo "journal $r" >"$out/nodes/uid-relay-$r/ng.journal"; done
  mkfifo "$out/call-a-ends"
}
go() { printf '#!/bin/sh\nread -r _ <"%s"\n' "$out/call-a-ends" >"$3"; chmod +x "$3"; }
step() { [[ $1 != "the end of call A" ]] || { ended=1; echo >"$out/call-a-ends"; }; }
wait_for() { [[ $3 == counted ]] || "${@:3}" >/dev/null || fail "no $2"; }
objects() {
  [[ -n ${ended:-} && $* == "get relayepochs -o json" ]] || return 0
  rm -r "$out/nodes/uid-relay-1"
  echo '{"items": [{"spec": {"block": "b", "claimUID": "uid-relay-4"}}]}'
}
node() {
  case "${*:3}" in
    "cat /proc/"*) echo boot ;;
    "cat /var/lib/dra-voip/journal/"*) cat "$out/nodes/${4#/var/lib/dra-voip/journal/}" ;;
  esac
}
claim() { echo "{\"metadata\": {\"uid\": \"uid-$2\"}, \"status\": {\"allocation\": {\"devices\": {\"results\": [1]}}}}"; }
relay_epoch() { echo '{"spec": {"node": "w1", "block": "b"}}'; }
carried() { [[ $2 == relay-1 ]]; }
for f in drain draining add_relay unschedulable relay_ended freed fresh_neighbors evidence path; do eval "$f() { :; }"; done
`

// The driver keeps the drained relay's journal before its block is granted
// again: the node removes it then.
func TestActiveDrainKeepsJournal(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	driver, err := os.ReadFile("activedrain.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir, out := t.TempDir(), t.TempDir()
	for name, b := range map[string]string{"activedrain.sh": string(driver), "lib.sh": drainStubs} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(dir, "activedrain.sh"), out)
	cmd.Env = append(os.Environ(), "REPO="+repo)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("activedrain.sh: %v\n%s", err, b)
	}
	if _, err := os.Stat(filepath.Join(out, "nodes", "uid-relay-1")); err == nil {
		t.Error("the block was not granted again")
	}
	for name, want := range map[string]string{"ng.journal": "journal 1\n", "ng-other.journal": "journal 2\n"} {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v, want %q", name, b, err, want)
		}
	}
}

// A watch that breaks before the relay's end voids the run. It hides no end
// that the RelayEpoch lacks and no quarantine that it has seen.
func TestActiveDrainCutWatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, end, fail string
		phases          []string
	}{
		{"cut", "PlannedEnd", "", []string{"Registrable", "Draining", "DrainComplete"}},
		{"empty", "PlannedEnd", "", nil},
		{"cut, unplanned end", "UnplannedEnd", `for "UnplannedEnd", want Ended for PlannedEnd`, []string{"Registrable", "Draining"}},
		{"cut at a quarantine", "PlannedEnd", "RelayEpoch re-1 was in phase Quarantined", []string{"Registrable", "Draining", "Quarantined"}},
	} {
		r := passingDrain()
		r.watch = watchOf(tc.phases...)
		a := r.files["relayepoch.json"].(v1alpha1.RelayEpoch)
		a.Status.Node.EndReason = tc.end
		r.files["relayepoch.json"] = a
		fail, void := ActiveDrain(r.write(t))
		if void == nil || !strings.Contains(void.Error(), "want Ended last") {
			t.Errorf("%s: void for %v, want the watch without Ended", tc.name, void)
		}
		if (fail != nil) != (tc.fail != "") || fail != nil && !strings.Contains(fail.Error(), tc.fail) {
			t.Errorf("%s: failed for %v, want %q", tc.name, fail, tc.fail)
		}
	}
}

// So does a log of the relay that ends before its drain complete.
func TestActiveDrainCutRelayLog(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"PlannedEnd", "UnplannedEnd"} {
		r := passingDrain()
		a := r.files["relayepoch.json"].(v1alpha1.RelayEpoch)
		a.Status.Node.EndReason = end
		r.files["relayepoch.json"] = a
		dir := r.write(t)
		if err := os.WriteFile(filepath.Join(dir, "summary", "relay-drained.log"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		fail, void := ActiveDrain(dir)
		if void == nil || !strings.Contains(void.Error(), "no drain complete of epoch e1") || (fail != nil) != (end == "UnplannedEnd") {
			t.Errorf("%s: ActiveDrain() = %v, %v, want void for the relay's log", end, fail, void)
		}
	}
}
