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

package g3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var identity = []string{"epoch e1 1", "taints dra.voip/state=Starting", "relay 100 5", "rtpengine 101 6", "gate 77"}

// replacement is a call answered at 1001 s and ended at 1060 s, with the
// replacement from 20 s to 30 s in, no packet lost and relay-b on the
// block after.
func replacement() Replacement {
	start := time.Unix(1000, 0).UTC()
	dir := func(from, to string) runjson.Direction {
		return runjson.Direction{From: runjson.Name(from), To: runjson.Name(to),
			Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 3000}}}
	}
	r := Replacement{Marks: map[string]time.Time{"node-delete": start.Add(20 * time.Second), "node-ready": start.Add(30 * time.Second),
		"identity-after": start.Add(31 * time.Second)},
		Before: identity, After: identity, Kept: true}
	r.Call.Start, r.Call.End = start, start.Add(65*time.Second)
	r.Call.NGRequests = []runjson.NGRequest{{At: start.Add(time.Second), Command: "answer"}, {At: start.Add(60 * time.Second), Command: "delete"}}
	r.Call.CaptureHealth = []runjson.CaptureHealth{wholeBridge(start.Add(60 * time.Second))}
	r.Call.Smoke = []runjson.SmokeCheck{{Name: "run", OK: true}}
	r.Call.Directions = []runjson.Direction{dir("ua-a", "ua-b"), dir("ua-b", "ua-a")}
	return r
}

// failed is replacement with the failed smoke check c.
func failed(c runjson.SmokeCheck) Replacement {
	r := replacement()
	r.Call.Smoke = append(r.Call.Smoke, c)
	return r
}

// evidenceChecks are failed smoke checks after which the call's evidence
// cannot be used.
var evidenceChecks = []runjson.SmokeCheck{{Name: "run"}, {Name: "capture drops"}, unread, {Name: "link-stats"},
	{Name: "rtp no direct path", Error: "not judged"}, {Name: "rtp link type"}}

// unread is a failed read of the capture, with the error g0run writes.
var unread = runjson.SmokeCheck{Name: "capture read", Error: "bridge.pcap ends inside a record"}

// Failed smoke checks of the call's outcome, with the errors g0run writes.
var (
	noTone    = runjson.SmokeCheck{Name: "ua-b tone", Error: "643 Hz magnitude 0, under the floor 3.28e+06"}
	noRTP     = runjson.SmokeCheck{Name: "rtp relay-1 to ua-b", Error: "no RTP on UDP 10.89.0.3:30002 to 10.89.0.5:4000"}
	noDelete  = runjson.SmokeCheck{Name: "ng delete", Error: "no delete to relay-1"}
	logFailed = runjson.SmokeCheck{Name: "kamailio log", Error: "the kamailio log has no G0-READY"}
)

// cutLog is a kamailio log check of a log that kubelet did not give whole,
// and unreadLog one that could not read the log.
var cutLog = runjson.SmokeCheck{Name: "kamailio log", Detail: "void: the log is empty", Error: "not judged"}
var unreadLog = runjson.SmokeCheck{Name: "kamailio log", Error: "open out/logs/dravoip-g0a-kamailio.log: no such file or directory"}

// uaOutputChecks are failed smoke checks of a UA's own outputs, after
// which the media cannot be judged.
var uaOutputChecks = []runjson.SmokeCheck{{Name: "ua-a pjsua exit"}, {Name: "ua-a pjsua prompt"},
	{Name: "ua-a pjsua destroyed"}, {Name: "ua-b recording"}, {Name: "ua-b last poll"}, {Name: "ua-b wav polls"},
	{Name: "ua-b recording anchors"}}

// byeOnly is r without the call's NG delete, with the BYE the capture saw
// at the delete's time instead.
func byeOnly(r Replacement) Replacement {
	bye := r.Call.NGRequests[1].At
	r.Call.NGRequests = r.Call.NGRequests[:1]
	r.Call.CaptureHealth = []runjson.CaptureHealth{wholeBridge(bye)}
	return r
}

type d08Case struct {
	name string
	r    Replacement
	want runjson.JudgmentResult
}

func runD08(t *testing.T, judge func(Replacement) string, tests []d08Case) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := judge(tt.r); got != string(tt.want) {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

// neverReady8 is a replacement whose next dra-voip-node Pod was not Ready
// when the script read relay-a's identity again.
func neverReady8() Replacement {
	r := replacement()
	delete(r.Marks, "node-ready")
	r.Marks["node-wait"], r.Marks["node-not-ready"], r.Marks["identity-after"] = time.Unix(1022, 0), time.Unix(1142, 0), time.Unix(1143, 0)
	r.Next, r.Return = newNodePod(corev1.ConditionFalse), nodeSeen()
	return r
}

// newNodePod is dra-voip-node's next Pod, on cp, with the condition Ready at s.
func newNodePod(s corev1.ConditionStatus) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "node-new"}, Spec: corev1.PodSpec{NodeName: "cp"},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: s}}}}
}

// failedWait8 is neverReady8 with a wait that ended after 3 s, for want of
// an API server, and next as the Pod after it.
func failedWait8(next *corev1.Pod) Replacement {
	r := neverReady8()
	r.Marks["node-not-ready"], r.Marks["identity-after"], r.Next = time.Unix(1025, 0), time.Unix(1026, 0), next
	return r
}

func TestNodeReady(t *testing.T) {
	stopped := replacement()
	delete(stopped.Marks, "node-ready")
	delete(stopped.Marks, "identity-after")
	stoppedAfter := neverReady8()
	delete(stoppedAfter.Marks, "identity-after")
	unread := neverReady8()
	unread.Next = nil
	readyAfter := neverReady8()
	readyAfter.Next = newNodePod(corev1.ConditionTrue)
	// The lab's script waits 300 s for the Pod to register first.
	unregistered := neverReady8()
	delete(unregistered.Marks, "node-wait")
	unregistered.Marks["node-not-ready"] = time.Unix(1320, 0)
	undeleted := neverReady8()
	delete(undeleted.Marks, "node-wait")
	unseen, unpulled := neverReady8(), neverReady8()
	unseen.Return, unpulled.Return.Image = nil, false
	runD08(t, func(r Replacement) string { return string(NodeReady(r).Result) }, []d08Case{
		{name: "Ready", r: replacement(), want: "holds"},
		{name: "never Ready", r: neverReady8(), want: "fail"},
		{name: "never Ready, relay-a not read after", r: stoppedAfter, want: "fail"},
		{name: "never Ready, its status not read", r: unread, want: "void"},
		{name: "Ready after a wait that failed", r: readyAfter, want: "void"},
		{name: "a wait cut short", r: failedWait8(newNodePod(corev1.ConditionFalse)), want: "void"},
		{name: "never registered", r: unregistered, want: "fail"},
		{name: "a wait to register cut short", r: undeleted, want: "void"},
		{name: "the script stopped before", r: stopped, want: "void"},
		{name: "never Ready, nothing seen of its node", r: unseen, want: "void"},
		{name: "never Ready, no image on its node", r: unpulled, want: "void"},
	})
}

func TestD08Precondition(t *testing.T) {
	late := replacement()
	late.Marks["node-ready"] = time.Unix(1062, 0)
	early := replacement()
	early.Marks["node-delete"] = time.Unix(1000, 5e8)
	missing := replacement()
	delete(missing.Marks, "node-delete")
	never := neverReady8()
	neverLate := neverReady8()
	neverLate.Marks["node-delete"] = time.Unix(1062, 0)
	stoppedEarly := replacement()
	delete(stoppedEarly.Marks, "node-ready")
	delete(stoppedEarly.Marks, "identity-after")
	unanswered := replacement()
	unanswered.Call.NGRequests = unanswered.Call.NGRequests[1:]
	ng := func(sec int64, command string) runjson.NGRequest {
		return runjson.NGRequest{At: time.Unix(sec, 0).UTC(), Command: command}
	}
	// A second answer after the node's delete, a second delete after its Ready.
	again := replacement()
	again.Call.NGRequests = append(again.Call.NGRequests, ng(1025, "answer"))
	lateAgain := replacement()
	lateAgain.Marks["node-ready"] = time.Unix(1062, 0)
	lateAgain.Call.NGRequests = append(lateAgain.Call.NGRequests, ng(1070, "delete"))
	unchecked := replacement()
	unchecked.Call.Smoke = nil
	// No NG delete; the capture saw the BYE at 1060 s, run.json ends at 1065 s.
	undeleted := byeOnly(replacement())
	undeletedLate := byeOnly(replacement())
	undeletedLate.Marks["node-ready"] = time.Unix(1063, 0)
	// Another capture, listed first, saw only a later BYE.
	between, later := byeOnly(replacement()), time.Unix(1070, 0)
	between.Marks["node-ready"] = time.Unix(1063, 0)
	between.Call.CaptureHealth = append([]runjson.CaptureHealth{{Stop: runjson.StopHealth{IntervalEnd: &later}}}, between.Call.CaptureHealth...)
	unended := replacement()
	unended.Call.NGRequests, unended.Call.CaptureHealth = unended.Call.NGRequests[:1], nil
	unseen := failed(runjson.SmokeCheck{Name: "capture drops"})
	unseen.Call.NGRequests = nil
	lateLost := failed(runjson.SmokeCheck{Name: "capture drops"})
	lateLost.Marks["node-ready"] = time.Unix(1062, 0)
	tests := []d08Case{
		{name: "during the call", r: replacement(), want: "holds"},
		{name: "no answer", r: unanswered, want: "void"},
		{name: "answered again after the delete of the node's Pod", r: again, want: "holds"},
		{name: "ready after the first of two deletes", r: lateAgain, want: "void"},
		{name: "no smoke check", r: unchecked, want: "holds"},
		{name: "never Ready", r: never, want: "holds"},
		{name: "deleted after the call, never Ready", r: neverLate, want: "void"},
		{name: "stopped before node-ready", r: stoppedEarly, want: "void"},
		{name: "a capture that lost the answer and the delete", r: unseen, want: "holds"},
		{name: "ready after the delete, a capture with drops", r: lateLost, want: "void"},
		{name: "ready after the delete, before run.json's end", r: late, want: "void"},
		{name: "deleted before the answer", r: early, want: "void"},
		{name: "no delete", r: missing, want: "void"},
		{name: "no NG delete, ready before the BYE", r: undeleted, want: "holds"},
		{name: "no NG delete, ready after the BYE", r: undeletedLate, want: "void"},
		{name: "no NG delete, ready between two captures' BYEs", r: between, want: "void"},
		{name: "no NG delete and no BYE", r: unended, want: "void"},
		{name: "the callee heard no tone", r: failed(noTone), want: "holds"},
		{name: "kamailio log not read", r: failed(unreadLog), want: "holds"},
	}
	for _, c := range slices.Concat(evidenceChecks, uaOutputChecks) {
		tests = append(tests, d08Case{name: c.Name + " failed", r: failed(c), want: "holds"})
	}
	runD08(t, func(r Replacement) string { return string(D08Precondition(r).Result) }, tests)
}

func TestStateRetained(t *testing.T) {
	changed := replacement()
	changed.After = append([]string{}, identity...)
	changed.After[3] = "rtpengine 202 9"
	noGate := replacement()
	noGate.Before, noGate.After = identity[:4], identity[:4]
	lateGate := replacement()
	lateGate.Before = identity[:4]
	lateGateChanged := lateGate
	lateGateChanged.After = changed.After
	missing := replacement()
	missing.After = identity[:4]
	noTaints := replacement()
	noTaints.After = slices.Delete(slices.Clone(identity), 1, 2)
	cut := replacement()
	cut.After = identity[:1]
	delete(cut.Marks, "identity-after")
	cutChanged := cut
	cutChanged.After = changed.After[:4]
	untainted, untaintedChanged := neverReady8(), neverReady8()
	untainted.After = slices.Delete(slices.Clone(identity), 1, 2)
	untaintedChanged.After = slices.Delete(slices.Clone(changed.After), 1, 2)
	runD08(t, func(r Replacement) string { return string(StateRetained(r).Result) }, []d08Case{
		{name: "same", r: replacement(), want: "holds"},
		{name: "new rtpengine", r: changed, want: "fail"},
		{name: "no gate", r: noGate, want: "void"},
		{name: "a gate only after", r: lateGate, want: "void"},
		{name: "a gate only after, new rtpengine", r: lateGateChanged, want: "fail"},
		{name: "no gate after", r: missing, want: "fail"},
		{name: "no taints after", r: noTaints, want: "fail"},
		{name: "the script stopped while it read", r: cut, want: "void"},
		{name: "the script stopped while it read, new rtpengine", r: cutChanged, want: "fail"},
		{name: "no taints, dra-voip-node never Ready", r: untainted, want: "void"},
		{name: "no taints, dra-voip-node never Ready, new rtpengine", r: untaintedChanged, want: "fail"},
	})
}

func TestMediaUnaffected(t *testing.T) {
	lost := replacement()
	lost.Call.Directions[1].Loss.EndToEnd.Lost = 12
	silent := replacement()
	silent.Call.Directions[0].Loss.EndToEnd = runjson.LossResult{Unestimable: "no packets"}
	empty := replacement()
	empty.Call.Directions[0].Loss.EndToEnd = runjson.LossResult{}
	oneWay := replacement()
	oneWay.Call.Directions = oneWay.Call.Directions[:1]
	unchecked := replacement()
	unchecked.Call.Smoke = nil
	lostCut := failed(cutLog)
	lostCut.Call.Directions[1].Loss.EndToEnd.Lost = 12
	undeletedCut := failed(cutLog)
	undeletedCut.Call.Smoke = append(undeletedCut.Call.Smoke, noDelete)
	// with is a lossy call with the failed checks names.
	with := func(names ...string) Replacement {
		r := replacement()
		r.Call.Directions[1].Loss.EndToEnd.Lost = 12
		for _, n := range names {
			r.Call.Smoke = append(r.Call.Smoke, runjson.SmokeCheck{Name: n})
		}
		return r
	}
	tests := []d08Case{
		{name: "no smoke check", r: unchecked, want: "void"},
		{name: "lost, a capture with drops", r: with("capture drops", "rtp relay-1 to ua-b"), want: "void"},
		{name: "no tone, a capture with drops", r: with("capture drops", "ua-b tone"), want: "fail"},
		{name: "crosstalk, a capture with drops", r: with("capture drops", "ua-b crosstalk"), want: "fail"},
		{name: "no tone of a run that failed", r: with("run", "ua-b tone"), want: "void"},
		{name: "no loss", r: replacement(), want: "holds"},
		{name: "lost", r: lost, want: "fail"},
		{name: "no estimate", r: silent, want: "void"},
		{name: "no packet counted", r: empty, want: "void"},
		{name: "one direction", r: oneWay, want: "void"},
		{name: "the callee heard no tone", r: failed(noTone), want: "fail"},
		{name: "a relay leg carried no RTP", r: failed(noRTP), want: "fail"},
		{name: "no NG delete", r: failed(noDelete), want: "fail"},
		{name: "kamailio log without its ready line", r: failed(logFailed), want: "fail"},
		{name: "kamailio log not read", r: failed(unreadLog), want: "void"},
		{name: "kamailio log cut", r: failed(cutLog), want: "void"},
		{name: "lost, kamailio log cut", r: lostCut, want: "fail"},
		{name: "no NG delete, kamailio log cut", r: undeletedCut, want: "fail"},
	}
	for _, c := range slices.Concat(evidenceChecks, uaOutputChecks) {
		tests = append(tests, d08Case{name: c.Name + " failed", r: failed(c), want: "void"})
	}
	runD08(t, func(r Replacement) string { return string(MediaUnaffected(r).Result) }, tests)
}

func TestBlockKept(t *testing.T) {
	conflict := replacement()
	conflict.Conflicts = 1
	taken := replacement()
	taken.Kept, taken.Stopped, taken.Failed = false, "relay-b takes the block", "relay-b is not Ready"
	unplaced := replacement()
	unplaced.Kept, unplaced.Stopped, unplaced.Failed = false, "relay-a's end", "relay-b has no device and node within 180 s"
	elsewhere := replacement()
	elsewhere.Kept, elsewhere.Stopped, elsewhere.Failed = false, "relay-b takes the block", "relay-b runs on w2 with b2, not on w with b"
	errexit := replacement()
	errexit.Kept, errexit.Stopped, errexit.Failed = false, "relay-b takes the block", "relay-b takes the block"
	gone := replacement()
	gone.Kept, gone.Stopped, gone.Failed = false, "relay-a's end", "relay-a's end"
	earlier := replacement()
	earlier.Kept, earlier.Stopped, earlier.Failed = false, "the call through relay-a and the restart of dra-voip-node", "packets were lost"
	unstopped := replacement()
	unstopped.Kept = false
	runD08(t, func(r Replacement) string { return string(BlockKept(r).Result) }, []d08Case{
		{name: "kept", r: replacement(), want: "holds"},
		{name: "conflict", r: conflict, want: "fail"},
		{name: "relay-b not on the block", r: taken, want: "fail"},
		{name: "relay-b not placed", r: unplaced, want: "fail"},
		{name: "relay-b on another block", r: elsewhere, want: "fail"},
		{name: "a command failed in relay-b's step", r: errexit, want: "void"},
		{name: "a command failed at relay-a's end", r: gone, want: "void"},
		{name: "stopped before relay-b's turn", r: earlier, want: "void"},
		{name: "no snapshot, not stopped", r: unstopped, want: "void"},
	})
}

// writeD08 writes the files of handover.sh for r, with steps.txt ending
// in steps.
func writeD08(t *testing.T, r Replacement, steps string) string {
	t.Helper()
	dir := t.TempDir()
	var marks strings.Builder
	for name, at := range r.Marks {
		fmt.Fprintf(&marks, "%s\t%d.%09d\n", name, at.Unix(), at.Nanosecond())
	}
	files := map[string]string{"call-a/run.json": string(wholeRun(t, r.Call)), "call-b/run.json": string(wholeRun(t, replacement().Call)), "marks.tsv": marks.String(), "steps.txt": steps,
		"identity-before.txt": strings.Join(r.Before, "\n") + "\n", "identity-after.txt": strings.Join(r.After, "\n") + "\n"}
	if r.Kept {
		conflicts := strings.Repeat(`{"reason":"LocalStateUntrusted"},`, r.Conflicts)
		files["summary/4-relay-b.json"] = `{"items":[{"kind":"RelayEpoch"},{"kind":"EndpointOwnership","status":{"conflicts":[` + strings.TrimSuffix(conflicts, ",") + `]}}]}`
	}
	if r.Next != nil {
		next, err := json.Marshal(r.Next)
		if err != nil {
			t.Fatal(err)
		}
		files["node-pod-after.json"] = string(next)
	}
	maps.Copy(files, returnFiles(t, r.Return))
	for name, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// verdict is the run verdict of obs, as the judge command writes it.
func verdict(obs []g1.Observation) string {
	var r g1.VariantRun
	r.Observations = obs
	r.Judge()
	return string(r.Verdict.Value)
}

func TestD08(t *testing.T) {
	const done = "demo: relay-b takes the block\ndemo: the call through relay-b\ndemo: done\n"
	const stopped = "demo: the call through relay-a and the restart of dra-voip-node\n" +
		"demo: the restart of dra-voip-node during the call failed\ndemo: stopped at: the call through relay-a and the restart of dra-voip-node\n"
	// stop is steps.txt of a script that stopped in step after lines.
	stop := func(step string, lines ...string) string {
		return "demo: " + strings.Join(append([]string{step}, lines...), "\ndemo: ") + "\ndemo: stopped at: " + step + "\n"
	}
	gone := replacement()
	gone.Kept = false
	conflict := replacement()
	conflict.Conflicts = 1
	smoke := failed(runjson.SmokeCheck{Name: "capture drops"})
	smokeGone := smoke
	smokeGone.Kept = false
	conflictUnrecorded := failed(runjson.SmokeCheck{Name: "ua-b recording anchors"})
	conflictUnrecorded.Conflicts = 1
	conflictLost := failed(runjson.SmokeCheck{Name: "capture drops"})
	conflictLost.Conflicts = 1
	late := replacement()
	late.Marks["node-ready"] = time.Unix(1062, 0)
	lateConflict, lateChanged := late, late
	lateConflict.Conflicts = 1
	lateChanged.After = []string{identity[0], identity[1], identity[2], "rtpengine 202 9", identity[4]}
	lateGone := late
	lateGone.Kept = false
	failedConflict, failedChanged := failedWait8(nil), failedWait8(nil)
	failedConflict.Conflicts, failedChanged.After = 1, lateChanged.After
	lateCut := replacement()
	lateCut.Kept, lateCut.After = false, identity[:1]
	lateCut.Marks["node-ready"] = time.Unix(1062, 0)
	delete(lateCut.Marks, "identity-after")
	lateLoss := failed(noTone)
	lateLoss.Marks["node-ready"] = time.Unix(1062, 0)
	tone := failed(noTone)
	cut := failed(noTone)
	cut.Kept, cut.After = false, []string{identity[0], identity[1], identity[2], "rtpengine 202 9", identity[4]}
	cut.Call.Directions[0].Loss.EndToEnd.Lost = 2900
	cutShort := byeOnly(cut)
	cutShort.Call.Smoke = append(slices.Clone(cut.Call.Smoke), noDelete)
	lossy, lossyDrops := replacement(), replacement()
	lossy.Call.Directions[0].Loss.EndToEnd.Lost, lossyDrops.Call.Directions[0].Loss.EndToEnd.Lost = 1, 1
	lossyDrops.Call.CaptureHealth[0].Drops.OK = false
	cutWatch, away := neverReady8(), neverReady8()
	cutWatch.Return.Whole = false
	away.Return.Nodes[0].Status.Conditions[0].Status = corev1.ConditionUnknown
	tests := []struct {
		name  string
		r     Replacement
		steps string
		want  string
	}{
		{name: "the whole handover", r: replacement(), steps: done, want: "PASS"},
		{name: "a record with a conflict", r: conflict, steps: done, want: "FAIL"},
		{name: "relay-b's snapshot missing", r: gone, steps: done, want: "INVALID"},
		{name: "relay-b not Ready", r: gone, steps: stop("relay-b takes the block", "relay-b is not Ready"), want: "FAIL"},
		{name: "relay-b not placed", r: gone, steps: stop("relay-a's end", "relay-b has no device and node within 180 s"), want: "FAIL"},
		{name: "a command failed in relay-b's step", r: gone, steps: stop("relay-b takes the block"), want: "INVALID"},
		{name: "a command failed at relay-a's end", r: gone, steps: stop("relay-a's end"), want: "INVALID"},
		{name: "a smoke check failed and the script stopped", r: smokeGone, steps: stopped, want: "INVALID"},
		{name: "a smoke check failed, every file there", r: smoke, steps: done, want: "INVALID"},
		{name: "the capture's read failed, every file there", r: failed(unread), steps: done, want: "INVALID"},
		{name: "a packet lost", r: lossy, steps: done, want: "FAIL"},
		{name: "a packet lost in a bad capture", r: lossyDrops, steps: done, want: "INVALID"},
		{name: "the callee heard no tone", r: tone, steps: done, want: "FAIL"},
		{name: "Kamailio's log not read, every file there", r: failed(unreadLog), steps: done, want: "INVALID"},
		{name: "a UA's recording failed, every file there", r: failed(runjson.SmokeCheck{Name: "ua-b recording"}), steps: done, want: "INVALID"},
		{name: "replaced outside the call", r: late, steps: done, want: "INVALID"},
		{name: "replaced outside the call, a conflict", r: lateConflict, steps: done, want: "FAIL"},
		{name: "replaced outside the call, relay-a changed", r: lateChanged, steps: done, want: "FAIL"},
		{name: "replaced outside the call, relay-b not Ready", r: lateGone, steps: stop("relay-b takes the block", "relay-b is not Ready"), want: "FAIL"},
		{name: "replaced outside the call, no tone", r: lateLoss, steps: done, want: "FAIL"},
		{name: "dra-voip-node never Ready", r: neverReady8(), steps: stopped, want: "FAIL"},
		{name: "dra-voip-node never Ready, the watch of its node cut", r: cutWatch, steps: stopped, want: "INVALID"},
		{name: "dra-voip-node never Ready on a node that was not", r: away, steps: stopped, want: "INVALID"},
		{name: "the wait for dra-voip-node failed", r: failedWait8(newNodePod(corev1.ConditionTrue)), steps: stopped, want: "INVALID"},
		{name: "the wait for dra-voip-node failed, a conflict", r: failedConflict, steps: done, want: "FAIL"},
		{name: "the wait for dra-voip-node failed, relay-a changed", r: failedChanged, steps: stopped, want: "FAIL"},
		{name: "replaced outside the call, relay-a read in part", r: lateCut, steps: stopped, want: "INVALID"},
		{name: "a conflict beside a UA's failed recording", r: conflictUnrecorded, steps: done, want: "FAIL"},
		{name: "a conflict beside a capture with drops", r: conflictLost, steps: done, want: "FAIL"},
		{name: "the replacement cut the media and the script stopped", r: cut, steps: stopped, want: "FAIL"},
		{name: "the replacement cut the call before its NG delete", r: cutShort, steps: stopped, want: "FAIL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := D08(writeD08(t, tt.r, tt.steps))
			if err != nil {
				t.Fatal(err)
			}
			if got := verdict(obs); got != tt.want {
				t.Errorf("D08() = %s %+v, want %s", got, obs, tt.want)
			}
		})
	}
}

// A run with relay-c is judged for each relay and its call, and the worse
// counts.
func TestD08TwoRelays(t *testing.T) {
	changed := slices.Clone(identity)
	changed[0] = "epoch e3 2"
	loss := func(r *runjson.Run, _ *lab.FinalVerdict, _ *topology.Topology) {
		r.Directions[3].Loss.EndToEnd.Lost = 1
	}
	for _, tc := range []struct {
		name  string
		lost  string   // a file of relay-c that is not there
		after []string // relay-c's lines
		bye   int64    // of ua-c's call
		edit  func(*runjson.Run, *lab.FinalVerdict, *topology.Topology)
		// oracle is the result of g0run judge's judgment.
		oracle runjson.JudgmentResult
		want   string
		why    string // in a reason
	}{
		{"good", "", identity, 1060, nil, "holds", "PASS", ""},
		{"relay-c changed", "", changed, 1060, nil, "holds", "FAIL", "relay-c had "},
		{"relay-c's lines after not read", "identity-after-relay-c.txt", identity, 1060, nil, "holds", "INVALID", "identity-after-relay-c.txt"},
		{"relay-c's lines before not read", "identity-before-relay-c.txt", identity, 1060, nil, "holds", "INVALID", "identity-before-relay-c.txt"},
		{"relay-a changed, relay-c's lines not read", "identity-after-relay-c.txt", identity, 1060, nil, "holds", "FAIL", "relay-a had "},
		{"relay-c changed, relay-a's lines not read", "identity-after.txt", changed, 1060, nil, "holds", "FAIL", "relay-c had "},
		{"relay-c changed, the calls not read", "call-a/run.json", changed, 1060, nil, "holds", "FAIL", "relay-c had "},
		{"ua-c's call lost a packet", "", identity, 1060, loss, "holds", "FAIL", "ua-d to ua-c lost 1 of 3000 packets"},
		{"a packet lost, no topology", "call-a/topology.json", identity, 1060, loss, "holds", "FAIL", "ua-d to ua-c lost 1 of 3000 packets"},
		{"a packet lost, no verdict", "call-a/lab/verdict.json", identity, 1060, loss, "holds", "FAIL", "ua-d to ua-c lost 1 of 3000 packets"},
		{"a packet lost, no capture", "call-a/capture/bridge.pcap", identity, 1060, loss, "holds", "FAIL", "ua-d to ua-c lost 1 of 3000 packets"},
		{"a packet lost in a bad capture", "", identity, 1060, loss, "holds", "INVALID", "ua-d to ua-c lost 1 of 3000 packets"},
		{"a packet lost in a bad capture, no topology", "call-a/topology.json", identity, 1060, loss, "holds", "INVALID", "topology.json"},
		{"the calls cannot be split", "call-a/topology.json", identity, 1060, nil, "holds", "INVALID", "topology.json"},
		{"ua-c's call ended first", "", identity, 1022, nil, "holds", "INVALID", "node-ready at "},
		{"one relay for both calls", "", identity, 1060, func(_ *runjson.Run, _ *lab.FinalVerdict, top *topology.Topology) { top.Sets["ua-c"] = 1 }, "holds", "INVALID", "both calls went through relay-1"},
		{"the oracle failed the calls", "", identity, 1060, nil, "fail", "FAIL", "the oracle failed the run"},
		{"the oracle failed the calls, which cannot be split", "call-a/topology.json", identity, 1060, nil, "fail", "FAIL", "the oracle failed the run"},
		{"the oracle could not judge the calls", "", identity, 1060, nil, "void", "INVALID", "does not hold"},
		{"ua-c called again, off relay-1", "", identity, 1060, nil, "holds", "PASS", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := replacement()
			r.Call.Environment = "g0b"
			if strings.HasPrefix(tc.name, "relay-a changed") {
				r.After = changed
			}
			dir := writeD08(t, r, "demo: done\n")
			file := filepath.Join(dir, "call-a", "run.json")
			whole := callRun(file)
			writeTwoCalls(t, filepath.Join(dir, "call-a"), 1001, [2]int64{1060, tc.bye}, func(r *runjson.Run, v *lab.FinalVerdict, top *topology.Topology) {
				v.RunID = string(whole.RunID)
				if tc.edit != nil {
					tc.edit(r, v, top)
				}
			})
			if strings.HasPrefix(tc.name, "ua-c called again") {
				cancelTry(t, filepath.Join(dir, "call-a"))
			}
			if strings.Contains(tc.name, "bad capture") {
				whole.CaptureHealth[0].Drops.OK, *whole.Captures[0].KernelDrops = false, 1
			}
			writeWholeCalls(t, file, whole, tc.oracle)
			lines := strings.Join(identity, "\n") + "\n"
			files := map[string]string{"call-a/call.json": `{"caller": "ua-a", "callee": "ua-b", "duration": "2m0s"}`,
				"identity-before-relay-c.txt": lines, "identity-after-relay-c.txt": strings.Join(tc.after, "\n") + "\n"}
			for name, s := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lost != "" {
				if err := os.Remove(filepath.Join(dir, tc.lost)); err != nil {
					t.Fatal(err)
				}
			}
			obs, err := D08(dir)
			if err != nil || verdict(obs) != tc.want || !strings.Contains(fmt.Sprint(obs), tc.why) {
				t.Errorf("D08() = %s %+v, %v, want %s for %q", verdict(obs), obs, err, tc.want, tc.why)
			}
		})
	}
}

// writeWholeCalls gives writeTwoCalls's run.json, file, what Decode asks for
// from r, a whole run of one call through relay-1.
func writeWholeCalls(t *testing.T, file string, r runjson.Run, oracle runjson.JudgmentResult) {
	t.Helper()
	var two runjson.Run
	if err := readJSON(file, &two); err != nil {
		t.Fatal(err)
	}
	second := r.Relays[0]
	second.Name = "relay-2"
	r.Relays = append(r.Relays, second)
	for i, name := range []runjson.Name{"ua-c", "ua-d"} {
		ua := r.UAs[i]
		ua.Name = name
		r.UAs = append(r.UAs, ua)
	}
	r.Resolved.CallIDs, r.Resolved.RelayPorts = []string{"c1", "c2"}, nil
	r.NGRequests, r.Directions = two.NGRequests, two.Directions
	r.Events.Calls, r.Events.NGCommands = 2, len(r.NGRequests)
	for i := range r.NGRequests {
		r.NGRequests[i].At, r.NGRequests[i].Bytes = r.NGRequests[i].At.UTC(), 100
	}
	var bad []runjson.ID
	if !r.CaptureHealth[0].Drops.OK {
		bad = []runjson.ID{"bridge"}
	}
	one := runjson.LossResult{Unestimable: "one capture point", CaptureIncomplete: bad}
	for i := range r.Directions {
		l := &r.Directions[i].Loss
		l.SenderToRelay, l.RelayToReceiver = one, one
		e := &l.EndToEnd
		e.CaptureIncomplete = bad
		e.Segments, e.Sender, e.Receiver = 1, &runjson.Side{Packets: e.Denominator}, &runjson.Side{Packets: e.Denominator - e.Lost}
	}
	var b bytes.Buffer
	if err := r.Encode(&b); err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(strings.NewReader(m07Judged(t, b.Bytes(), oracle)))
	if err != nil {
		t.Fatal(err)
	}
	r.CaseID, r.Variant = "crosstalk", "different-relay"
	b.Reset()
	if err := r.Encode(&b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A script that was stopped may leave part of a line of relay-a's identity.
func TestD08CutIdentity(t *testing.T) {
	r := replacement()
	r.Kept = false
	delete(r.Marks, "identity-after")
	dir := writeD08(t, r, "demo: relay-a changed\ndemo: stopped at: the restart of dra-voip-node\n")
	if err := os.WriteFile(filepath.Join(dir, "identity-after.txt"), []byte("epoch e1 1\ntaints dra.voip/st"), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, err := D08(dir); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("D08() = %+v, %v, want INVALID", obs, err)
	}
}

// A call without a run.json that Decode takes shows no loss, and what the
// other files show still counts.
func TestD08UnreadCall(t *testing.T) {
	conflict := replacement()
	conflict.Conflicts = 1
	for _, tt := range []struct {
		name string
		r    Replacement
		want string
	}{{"a good run", replacement(), "INVALID"}, {"a record with a conflict", conflict, "FAIL"}} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeD08(t, tt.r, "demo: done\n")
			file := filepath.Join(dir, "call-a", "run.json")
			withoutLost(t, file)
			for _, state := range []string{"without lost", "missing"} {
				obs, err := D08(dir)
				if err != nil || verdict(obs) != tt.want {
					t.Errorf("D08() with run.json %s = %s %+v, %v, want %s", state, verdict(obs), obs, err, tt.want)
				}
				if !strings.Contains(fmt.Sprint(obs), `smoke check "run" of the call failed`) {
					t.Errorf("D08() with run.json %s does not say why it was not read: %+v", state, obs)
				}
				for _, o := range obs {
					for _, why := range o.Reasons {
						if strings.Contains(string(why), "\n") {
							t.Errorf("reason %q has more than one line", why)
						}
					}
				}
				if err := os.RemoveAll(file); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// A file that cannot be read voids what is judged from it, and a conflict
// of the records still fails the run.
func TestD08Unread(t *testing.T) {
	conflict := replacement()
	conflict.Conflicts = 1
	for file, want := range map[string][]string{
		"marks.tsv":              {"d08-precondition", "d08-node-ready"},
		"identity-before.txt":    {"d08-state-retained"},
		"identity-after.txt":     {"d08-state-retained"},
		"steps.txt":              {"d08-block-kept"},
		"summary/4-relay-b.json": {"d08-block-kept"},
	} {
		t.Run(file, func(t *testing.T) {
			// A directory of its name cannot be read either, but is there.
			unread := func(r Replacement) []g1.Observation {
				dir := writeD08(t, r, "demo: done\n")
				if err := os.Remove(filepath.Join(dir, file)); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(dir, file), 0o755); err != nil {
					t.Fatal(err)
				}
				obs, err := D08(dir)
				if err != nil {
					t.Fatal(err)
				}
				return obs
			}
			obs := unread(replacement())
			var got []string
			for _, o := range obs {
				if o.Result != "holds" {
					got = append(got, o.Kind)
					if !strings.Contains(fmt.Sprint(o.Reasons), file+": ") {
						t.Errorf("%s does not name %s: %q", o.Kind, file, o.Reasons)
					}
				}
			}
			if !slices.Equal(got, want) || verdict(obs) != "INVALID" {
				t.Errorf("D08() = %s %v, want INVALID and only %v void", verdict(obs), obs, want)
			}
			if file == "summary/4-relay-b.json" { // It has the conflict.
				return
			}
			if obs := unread(conflict); verdict(obs) != "FAIL" {
				t.Errorf("D08() with a conflict = %s %v, want FAIL", verdict(obs), obs)
			}
		})
	}
}

// The snapshot with relay-b has the records and its RelayEpoch, or
// d08-block-kept is void. A conflict in it still fails the run.
func TestD08Snapshot(t *testing.T) {
	const record, conflict, epoch = `{"kind":"EndpointOwnership"}`, `{"kind":"EndpointOwnership","status":{"conflicts":[{}]}}`, `{"kind":"RelayEpoch"}`
	for s, want := range map[string]string{
		"{}":                           "INVALID",
		"null":                         "INVALID",
		`{"kind":"List","items":[]}`:   "INVALID",
		`{"items":[` + epoch + `]}`:    "INVALID",
		`{"items":[` + record + `]}`:   "INVALID",
		`{"items":[` + conflict + `]}`: "FAIL",
		`{"items":[` + record + "," + epoch + `]}`: "PASS",
	} {
		dir := writeD08(t, replacement(), "demo: done\n")
		edit(t, dir, "summary/4-relay-b.json", s)
		obs, err := D08(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := verdict(obs); got != want {
			t.Errorf("D08() with a snapshot %s = %s %v, want %s", s, got, obs, want)
		}
	}
}

func TestMarks(t *testing.T) {
	file := filepath.Join(t.TempDir(), "marks.tsv")
	if err := os.WriteFile(file, []byte("node-delete\t1000.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := marks(file)
	if err != nil || !m["node-delete"].Equal(time.Unix(1000, 5e8)) {
		t.Errorf("marks() = %v, %v, want node-delete at 1000.5 s", m, err)
	}
	for _, bad := range []string{"node-delete 1000\n", "node-delete\t1000.5\nnode-back\t20"} {
		if err := os.WriteFile(file, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := marks(file); err == nil || !strings.Contains(err.Error(), "bad line") {
			t.Errorf("marks() of %q = %v, want a bad line error", bad, err)
		}
	}
	// "103" may be the start of 1030.
	if err := os.WriteFile(file, []byte("kill\t1010\nx\nready\t1020\nlisted\t103"), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err := marks(file); err == nil || len(m) != 2 || m["ready"].Unix() != 1020 {
		t.Errorf("marks() of a bad and a cut line = %v, %v; want kill, ready and an error", m, err)
	}
}

// cancelTry puts a first try of ua-c, answered on relay-1 like ua-a's call
// and canceled, before the NG requests of writeTwoCalls's run in dir and in
// its capture.
func cancelTry(t *testing.T, dir string) {
	t.Helper()
	file, pcap := filepath.Join(dir, "run.json"), filepath.Join(dir, "capture", "bridge.pcap")
	var r runjson.Run
	if err := readJSON(file, &r); err != nil {
		t.Fatal(err)
	}
	udps, _, err := capture.ReadUDP(pcap)
	if err != nil {
		t.Fatal(err)
	}
	top := topology.G0b()
	relay, err := top.Relay(1)
	if err != nil {
		t.Fatal(err)
	}
	var try []runjson.NGRequest
	for i, command := range []string{"offer", "delete"} {
		at := time.Unix(int64(1002+2*i), 0)
		try = append(try, runjson.NGRequest{At: at, Relay: relay.Name, Command: command})
		udps = append(udps, capture.UDP{At: at, Src: netip.AddrPortFrom(top.Kamailio.IP, 40000), Dst: netip.AddrPortFrom(relay.IP, relay.NGPort),
			Payload: fmt.Appendf(nil, "1_1 d7:call-id8:canceled7:command%d:%se", len(command), command)})
	}
	r.NGRequests = append(try, r.NGRequests...)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	pcaptest.WriteUDP(t, pcap, udps)
}

// writeLastCalls makes the last call in dir, call, a lab run of two calls,
// the second of which lost packets.
func writeLastCalls(t *testing.T, dir string, call runjson.Run, lost int) {
	t.Helper()
	b := filepath.Join(dir, "call-b")
	file := filepath.Join(b, "run.json")
	call.Environment = "g0b"
	keptFiles(t, dir, map[string]string{"call-b.exit": "0\n", "call-b/run.json": string(wholeRun(t, call)),
		"call-b/call.json": `{"caller": "ua-a", "callee": "ua-b", "duration": "1m20s"}`})
	whole := callRun(file)
	writeTwoCalls(t, b, 1001, [2]int64{1060, 1060}, func(r *runjson.Run, v *lab.FinalVerdict, _ *topology.Topology) {
		r.Directions[3].Loss.EndToEnd.Lost, v.RunID = lost, string(whole.RunID)
	})
	writeWholeCalls(t, file, whole, "holds")
}

// A last call on the lab holds only when g0run exited 0, its verdict is ok
// and no check of either call failed.
func TestD08LastCallLab(t *testing.T) {
	notOK := func(part int, why string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			file := filepath.Join(dir, "call-b", "lab", "verdict.json")
			var v lab.FinalVerdict
			if err := readJSON(file, &v); err != nil {
				t.Fatal(err)
			}
			v.OK, v.Parts[part] = false, lab.VerdictPart{Name: lab.VerdictParts[part], Reasons: []string{why}}
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			keptFiles(t, dir, map[string]string{"call-b/lab/verdict.json": string(b)})
		}
	}
	remove := func(name string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(name string) func(*testing.T, string) {
		return func(*testing.T, string) {
			analyzeCalls = func(_ string, _ topology.Topology, c, _ g0a.Call) []g0a.Check {
				if c.Caller == "ua-a" {
					return nil
				}
				return []g0a.Check{{Name: name, Err: errors.New("bad")}}
			}
		}
	}
	for _, tc := range []struct {
		name   string
		lost   int
		change func(t *testing.T, dir string)
		want   string
		why    string // in a reason
	}{
		{"good", 0, func(*testing.T, string) {}, "PASS", ""},
		{"g0run exited 1", 0, func(t *testing.T, dir string) { keptFiles(t, dir, map[string]string{"call-b.exit": "1\n"}) }, "INVALID", `g0run exited "1", not 0`},
		{"no exit status", 0, remove("call-b.exit"), "INVALID", "call-b.exit"},
		{"no exit status, a packet lost", 1, remove("call-b.exit"), "FAIL", "lost 1 of 3000 packets"},
		{"no verdict", 0, remove("call-b/lab/verdict.json"), "INVALID", "verdict.json"},
		{"no topology, a packet lost", 1, remove("call-b/topology.json"), "FAIL", "lost 1 of 3000 packets"},
		{"a step of the run failed", 0, notOK(1, "execution/call: ua-c ended early"), "INVALID", "ua-c ended early"},
		{"the clocks were not judged", 0, notOK(2, "observation-requirement/probe-coverage: cp"), "INVALID", "probe-coverage"},
		{"ua-c heard the other call", 0, check("ua-c crosstalk"), "FAIL", "ua-c crosstalk"},
		{"ua-d did not hear ua-c", 0, check("ua-d tone"), "FAIL", "ua-d tone"},
		{"ua-c ended early", 0, check("ua-c pjsua exit"), "INVALID", "ua-c pjsua exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeD08(t, replacement(), "demo: done\n")
			writeLastCalls(t, dir, replacement().Call, tc.lost)
			tc.change(t, dir)
			if obs, err := D08(dir); err != nil || verdict(obs) != tc.want || !strings.Contains(fmt.Sprint(obs), tc.why) {
				t.Errorf("D08() = %s %+v, %v, want %s for %q", verdict(obs), obs, err, tc.want, tc.why)
			}
		})
	}
	dir := writeD08(t, replacement(), "demo: done\n")
	call := replacement().Call
	call.Environment = "g0b"
	keptFiles(t, dir, map[string]string{"call-b/run.json": string(wholeRun(t, call)), "call-b.exit": "1\n"})
	if obs, err := D08(dir); err != nil || verdict(obs) != "INVALID" {
		t.Errorf("D08() with one last call whose g0run exited 1 = %s %+v, %v, want INVALID", verdict(obs), obs, err)
	}
}

// The call through relay-b, alone or beside one through relay-c, fails for a
// packet it lost, unless the bridge capture is not whole.
func TestD08LastCall(t *testing.T) {
	for _, tc := range []struct {
		name        string
		two         bool // relay-c had a call too
		lost, drops int
		directions  int
		want        string
		why         string // in a reason
	}{
		{"one call", false, 0, 0, 2, "PASS", ""},
		{"one call, a packet lost", false, 1, 0, 2, "FAIL", "lost 1 of 3000 packets"},
		{"one call, a packet lost in a bad capture", false, 1, 1, 2, "INVALID", "lost 1 of 3000 packets"},
		{"one call, one direction", false, 0, 0, 1, "INVALID", "is listed, but not"},
		{"one call, no direction", false, 0, 0, 0, "INVALID", "the call has 0 directions, not 2"},
		{"two calls", true, 0, 0, 4, "PASS", ""},
		{"two calls, a packet lost", true, 1, 0, 4, "FAIL", "lost 1 of 3000 packets"},
		{"two calls, a packet lost in a bad capture", true, 1, 1, 4, "INVALID", "lost 1 of 3000 packets"},
		{"two calls, a bad capture", true, 0, 1, 4, "INVALID", ""},
		{"two calls, two directions", true, 0, 0, 2, "INVALID", "the call has 2 directions, not 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeD08(t, replacement(), "demo: done\n")
			file := filepath.Join(dir, "call-b", "run.json")
			call := replacement().Call
			call.CaptureHealth[0].Drops.OK = tc.drops == 0
			call.Directions[1].Loss.EndToEnd.Lost = tc.lost
			if tc.two {
				writeLastCalls(t, dir, call, tc.lost)
			} else if err := os.WriteFile(file, wholeRun(t, call), 0o644); err != nil {
				t.Fatal(err)
			}
			r := callRun(file)
			r.Directions = r.Directions[:tc.directions]
			b, err := json.Marshal(r) // Encode refuses one direction
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, b, 0o644); err != nil {
				t.Fatal(err)
			}
			if obs, err := D08(dir); err != nil || verdict(obs) != tc.want || !strings.Contains(fmt.Sprint(obs), tc.why) {
				t.Errorf("D08() = %s %+v, %v, want %s for %q", verdict(obs), obs, err, tc.want, tc.why)
			}
		})
	}
}

// Without a last call that can be read the run is void, and a packet that it
// lost fails the run also when the replacement came outside the first call.
func TestD08LastCallFile(t *testing.T) {
	late := replacement()
	late.Marks["node-ready"] = time.Unix(1062, 0)
	lossy := replacement().Call
	lossy.Directions[0].Loss.EndToEnd.Lost = 1
	whole := string(wholeRun(t, replacement().Call))
	for _, tc := range []struct {
		name string
		r    Replacement
		file string // "-" is none
		want string
	}{
		{"none", replacement(), "-", "INVALID"},
		{"empty", replacement(), "", "INVALID"},
		{"cut", replacement(), whole[:len(whole)/2], "INVALID"},
		{"replaced outside the first call", late, whole, "INVALID"},
		{"replaced outside the first call, a packet lost", late, string(wholeRun(t, lossy)), "FAIL"},
	} {
		dir := writeD08(t, tc.r, "demo: done\n")
		file := filepath.Join(dir, "call-b", "run.json")
		err := os.Remove(file)
		if tc.file != "-" {
			err = os.WriteFile(file, []byte(tc.file), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		if obs, err := D08(dir); err != nil || verdict(obs) != tc.want {
			t.Errorf("%s: D08() = %s %+v, %v, want %s", tc.name, verdict(obs), obs, err, tc.want)
		}
	}
}
