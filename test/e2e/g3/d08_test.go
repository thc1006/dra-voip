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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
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
	r := Replacement{Marks: map[string]time.Time{"node-delete": start.Add(20 * time.Second), "node-ready": start.Add(30 * time.Second)},
		Before: identity, After: identity, Kept: true}
	r.Call.Start, r.Call.End = start, start.Add(65*time.Second)
	r.Call.NGRequests = []runjson.NGRequest{{At: start.Add(time.Second), Command: "answer"}, {At: start.Add(60 * time.Second), Command: "delete"}}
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

// unreadLog is a kamailio log check that could not read the log.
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
	r.Call.CaptureHealth = []runjson.CaptureHealth{{Stop: runjson.StopHealth{IntervalEnd: &bye}}}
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

func TestD08Precondition(t *testing.T) {
	late := replacement()
	late.Marks["node-ready"] = time.Unix(1062, 0)
	early := replacement()
	early.Marks["node-delete"] = time.Unix(1000, 5e8)
	missing := replacement()
	delete(missing.Marks, "node-delete")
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
	unended := replacement()
	unended.Call.NGRequests = unended.Call.NGRequests[:1]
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
		{name: "a capture that lost the answer and the delete", r: unseen, want: "holds"},
		{name: "ready after the delete, a capture with drops", r: lateLost, want: "void"},
		{name: "ready after the delete, before run.json's end", r: late, want: "void"},
		{name: "deleted before the answer", r: early, want: "void"},
		{name: "no delete", r: missing, want: "void"},
		{name: "no NG delete, ready before the BYE", r: undeleted, want: "holds"},
		{name: "no NG delete, ready after the BYE", r: undeletedLate, want: "void"},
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
	runD08(t, func(r Replacement) string { return string(StateRetained(r).Result) }, []d08Case{
		{name: "same", r: replacement(), want: "holds"},
		{name: "new rtpengine", r: changed, want: "fail"},
		{name: "no gate", r: noGate, want: "void"},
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
	call, err := json.Marshal(r.Call)
	if err != nil {
		t.Fatal(err)
	}
	var marks strings.Builder
	for name, at := range r.Marks {
		fmt.Fprintf(&marks, "%s\t%d.%09d\n", name, at.Unix(), at.Nanosecond())
	}
	files := map[string]string{"call-a/run.json": string(call), "marks.tsv": marks.String(), "steps.txt": steps,
		"identity-before.txt": strings.Join(r.Before, "\n") + "\n", "identity-after.txt": strings.Join(r.After, "\n") + "\n"}
	if r.Kept {
		conflicts := strings.Repeat(`{"reason":"LocalStateUntrusted"},`, r.Conflicts)
		files["summary/4-relay-b.json"] = `{"items":[{"kind":"EndpointOwnership","status":{"conflicts":[` + strings.TrimSuffix(conflicts, ",") + `]}}]}`
	}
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
	tone := failed(noTone)
	cut := failed(noTone)
	cut.Kept, cut.After = false, []string{identity[0], identity[1], identity[2], "rtpengine 202 9", identity[4]}
	cut.Call.Directions[0].Loss.EndToEnd.Lost = 2900
	cutShort := byeOnly(cut)
	cutShort.Call.Smoke = append(slices.Clone(cut.Call.Smoke), noDelete)
	unchecked := replacement()
	unchecked.Call.Smoke = nil
	tests := []struct {
		name  string
		r     Replacement
		steps string
		want  string
	}{
		{name: "the whole handover", r: replacement(), steps: done, want: "PASS"},
		{name: "run.json without a smoke check", r: unchecked, steps: done, want: "INVALID"},
		{name: "a record with a conflict", r: conflict, steps: done, want: "FAIL"},
		{name: "relay-b's snapshot missing", r: gone, steps: done, want: "INVALID"},
		{name: "relay-b not Ready", r: gone, steps: stop("relay-b takes the block", "relay-b is not Ready"), want: "FAIL"},
		{name: "relay-b not placed", r: gone, steps: stop("relay-a's end", "relay-b has no device and node within 180 s"), want: "FAIL"},
		{name: "a command failed in relay-b's step", r: gone, steps: stop("relay-b takes the block"), want: "INVALID"},
		{name: "a command failed at relay-a's end", r: gone, steps: stop("relay-a's end"), want: "INVALID"},
		{name: "a smoke check failed and the script stopped", r: smokeGone, steps: stopped, want: "INVALID"},
		{name: "a smoke check failed, every file there", r: smoke, steps: done, want: "INVALID"},
		{name: "the capture's read failed, every file there", r: failed(unread), steps: done, want: "INVALID"},
		{name: "the callee heard no tone", r: tone, steps: done, want: "FAIL"},
		{name: "Kamailio's log not read, every file there", r: failed(unreadLog), steps: done, want: "INVALID"},
		{name: "a UA's recording failed, every file there", r: failed(runjson.SmokeCheck{Name: "ua-b recording"}), steps: done, want: "INVALID"},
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

func TestD08MissingFile(t *testing.T) {
	for _, name := range []string{"call-a/run.json", "marks.tsv", "identity-after.txt", "steps.txt"} {
		t.Run(name, func(t *testing.T) {
			dir := writeD08(t, replacement(), "demo: done\n")
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			if _, err := D08(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("D08() without %s = %v, want %v", name, err, fs.ErrNotExist)
			}
		})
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
}
