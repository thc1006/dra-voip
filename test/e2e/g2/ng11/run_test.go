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

package ng11

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	m10Claim = "a89770ce-d7f1-40b4-867e-d262093e392c"
	m10Epoch = "2b6bc197e7b27b383c9df26735c805e2"
	m10CallA = "0Z8OL5CzSsCTwx5nDHaBnJorfhGbU-HP"

	stamp = "2006-01-02T15:04:05.000Z" // the relay's log
)

// dialog is what readSamples needs of kamcmd's dialog of call A.
func dialog(state string) string {
	return "{\ncall-id: " + m10CallA + "\nstate: " + state + "\nprofiles: {\n{\nepoch: " + m10Claim + ":" + m10Epoch + "\n}\n}\n}\n"
}

// runDir lays out M10's kind run as a run of NG11 whose call X is call A,
// which hung up 1.5 s before gone, the first sample without it. The
// samples go from a minute before the drain's end to 5 s after it.
func runDir(t *testing.T, gone time.Duration, state string) string {
	t.Helper()
	const m10 = "../gatefault/testdata/m10"
	dir := t.TempDir()
	bin, err := os.Executable()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	must(os.CopyFS(dir, os.DirFS(m10)))
	must(os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size))
	must(os.Mkdir(filepath.Join(dir, "image"), 0o755))
	must(os.Symlink(bin, filepath.Join(dir, "image", "voip-relay")))
	relayLog, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	must(err)
	drained := gatefault.DrainedAt(relayLog, m10Epoch)
	var log bytes.Buffer
	for d := -time.Minute; d <= 5*time.Second; d += time.Second {
		fmt.Fprintf(&log, "at %d\n", drained.Add(d).UnixNano())
		if d < gone {
			log.WriteString(dialog(state))
		}
		log.WriteString("end\n")
	}
	for name, s := range map[string]string{"x-call-id": m10CallA + "\n", "r-claim.json": `{"metadata":{"uid":"` + m10Claim + `"}}`,
		"node.log": nodeLog(drained, drained.Add(time.Second), "Cleaning"), "image/sbom.txt": "", "image/digest": "sha256:4c2c\n", "commit": "c0ffee\n", "dialogs.log": log.String(),
		"quarantines.json": `{"kind": "List", "items": []}`} {
		must(os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600))
	}
	return dir
}

// nodeLog is the log of dra-voip-node for a relay that began to drain 30 s
// before drained, and whose block went from Draining to state to at moved.
func nodeLog(drained, moved time.Time, to string) string {
	var b strings.Builder
	for i, e := range []struct {
		at         time.Time
		kind, data string
	}{
		{drained.Add(-time.Hour), "start", "{}"},
		{drained.Add(-time.Minute), "epoch-ready", `{"block":"ep-1","epoch":"` + m10Epoch + `"}`},
		{drained.Add(-30 * time.Second), "block-state", `{"block":"ep-1","from":"Serving","to":"Draining"}`},
		{moved, "block-state", `{"block":"ep-1","from":"Draining","to":"` + to + `"}`},
	} {
		fmt.Fprintf(&b, "dravoip-event {\"seq\":%d,\"process\":\"P1\",\"bootID\":\"b1\",\"boottime\":%d,\"realtime\":%d,\"kind\":%q,\"data\":%s}\n",
			i+1, i+1, e.at.UnixNano(), e.kind, e.data)
	}
	return b.String()
}

// closeAt moves the close of admission in dir's relay-R.log to d before
// the drain's end.
func closeAt(t *testing.T, dir string, d time.Duration) {
	t.Helper()
	name := filepath.Join(dir, "relay-R.log")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	at := gatefault.DrainedAt(b, m10Epoch).Add(-d).Format(stamp)
	lines := strings.SplitAfter(string(b), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `msg="admission closed"`) })
	if i < 0 {
		t.Fatal("relay-R.log has no admission closed")
	}
	_, rest, _ := strings.Cut(lines[i], " ")
	rest, _, _ = strings.Cut(rest, " at=")
	lines[i] = "time=" + at + " " + rest + " at=" + at + "\n"
	if err := os.WriteFile(name, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestJudge(t *testing.T) {
	for _, tc := range []struct {
		name   string
		early  bool
		gone   time.Duration // of the call, from the drain's end
		mod    func(t *testing.T, dir string)
		result [3]string // of ng11-dialogs, ng11-held and ng11-released
	}{
		{"delete-delay", false, -30 * time.Second, nil, [3]string{"holds", "holds", "holds"}},
		{"early", true, -20 * time.Second, nil, [3]string{"holds", "holds", "holds"}},
		{"early judged as delete-delay", false, -20 * time.Second, nil, [3]string{"holds", "void", "holds"}},
		{"still ringing after the drain", true, 3 * time.Second, nil, [3]string{"holds", "holds", "fail"}},
		{"a sample cut", true, 3 * time.Second, func(t *testing.T, dir string) {
			name := filepath.Join(dir, "dialogs.log")
			b, err := os.ReadFile(name)
			if err == nil {
				err = os.WriteFile(name, bytes.Replace(b, []byte("end\n"), nil, 1), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, [3]string{"void", "holds", "fail"}},
		{"no dialogs.log", true, -20 * time.Second, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "dialogs.log")); err != nil {
				t.Fatal(err)
			}
		}, [3]string{"void", "void", "void"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, judge := "3", DeleteDelay
			if tc.name != "delete-delay" {
				state = "2"
			}
			if tc.early {
				judge = Early
			}
			dir := runDir(t, tc.gone, state)
			closeAt(t, dir, 28*time.Second)
			if tc.mod != nil {
				tc.mod(t, dir)
			}
			obs, err := judge(dir)
			if err != nil {
				t.Fatal(err)
			}
			for i, kind := range []string{"ng11-dialogs", "ng11-held", "ng11-released"} {
				if obs[i].Kind != kind || string(obs[i].Result) != tc.result[i] {
					t.Errorf("%s %s %q, want %s %s", obs[i].Kind, obs[i].Result, obs[i].Reasons, kind, tc.result[i])
				}
			}
			if len(obs) != 9 {
				t.Errorf("%d observations, want also ng11-block, ng11-node-log, ng11-quarantines, gatefault's two and ng11-image-files", len(obs))
			}
		})
	}
	if _, err := Early(t.TempDir()); err == nil {
		t.Error("an empty directory was judged")
	}
}

// R's block must not go to Cleaning before the drain ended, in any variant.
// A node.log that is empty or cut, or lacks events, voids the run, and hides
// no early Cleaning that it has.
func TestJudgeBlock(t *testing.T) {
	edit := func(from, to string) func(string) string {
		return func(log string) string { return strings.Replace(log, from, to, 1) }
	}
	for _, tc := range []struct {
		name  string
		after time.Duration // the move after the drain's end
		to    string
		mod   func(log string) string
		want  string // of ng11-block and ng11-node-log
		why   string
	}{
		{"after the drain", time.Second, "Cleaning", nil, "holds holds", ""},
		{"during the drain", -27 * time.Second, "Cleaning", nil, "fail holds", "went to Cleaning at"},
		{"as the drain ended", 0, "Cleaning", nil, "fail holds", "went to Cleaning at"},
		{"quarantined", time.Second, "Quarantined", nil, "fail holds", "from Draining to Quarantined"},
		{"quarantined, one broken line", time.Second, "Quarantined", func(log string) string {
			return strings.Replace(log, "\n", "\ndravoip-event {\"seq\":\n", 1)
		}, "fail void", "from Draining to Quarantined"},
		{"empty", time.Second, "Cleaning", func(string) string { return "" }, "void void", "no epoch-ready"},
		{"cut before the move", time.Second, "Cleaning", func(log string) string { return log[:strings.LastIndex(log, `"to"`)] }, "void void", "does not show"},
		{"cut after an early move", -time.Second, "Cleaning", func(log string) string { return log + `dravoip-event {"seq":5` }, "fail void", "went to Cleaning at"},
		{"an event lost", time.Second, "Cleaning", edit(`"seq":4`, `"seq":5`), "void holds", "lost the events"},
		{"an event lost, an early move", -time.Second, "Cleaning", edit(`"seq":4`, `"seq":5`), "fail holds", "went to Cleaning at"},
		{"started after R's Pod", time.Second, "Cleaning", func(log string) string { _, rest, _ := strings.Cut(log, "\n"); return rest }, "void void", "lost the events"},
	} {
		for _, judge := range []func(string) ([]g1.Observation, error){DeleteDelay, Early, Tombstone} {
			dir := runDir(t, -30*time.Second, "3")
			closeAt(t, dir, 28*time.Second)
			relayLog, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
			if err != nil {
				t.Fatal(err)
			}
			drained := gatefault.DrainedAt(relayLog, m10Epoch)
			log := nodeLog(drained, drained.Add(tc.after), tc.to)
			if tc.mod != nil {
				log = tc.mod(log)
			}
			if err := os.WriteFile(filepath.Join(dir, "node.log"), []byte(log), 0o600); err != nil {
				t.Fatal(err)
			}
			obs, err := judge(dir)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "ng11-block" })
			if got := fmt.Sprintf("%s %s", obs[i].Result, obs[i+1].Result); got != tc.want || !strings.Contains(fmt.Sprint(obs[i].Reasons), tc.why) {
				t.Errorf("%s: ng11-block and %s: %s %q, want %s for %q", tc.name, obs[i+1].Kind, got, obs[i].Reasons, tc.want, tc.why)
			}
		}
	}
}

// A BlockQuarantine of R's block fails the run. One of another block, or of
// another node's, does not. r-claim.json has R's node when relay-pod.json is
// lost or of another Pod. Without R's epoch-ready r-claim.json names the
// block, or r-block if its line ends.
func TestJudgeQuarantined(t *testing.T) {
	for _, tc := range []struct{ kind, node, block, rBlock, pod, want string }{
		{"List", "", "ep-1", "", "", "fail holds"}, {"", "", "ep-1", "", "", "fail void"}, {"List", "", "ep-2", "", "", "holds holds"},
		{"List", "other", "ep-1", "", "", "holds holds"},
		{"List", "", "ep-1", "ep-1\n", "", "fail holds"}, {"List", "", "ep-1", "ep-1", "", "void holds"}, {"List", "", "ep-2", "ep-1\n", "", "void holds"},
		{"List", "", "", "\n", "", "void holds"},
		{"List", "", "ep-1", "", "lost", "fail holds"}, {"List", "", "ep-1", "", "other", "fail holds"}, {"List", "other", "ep-1", "", "other", "holds holds"},
		{"List", "", "ep-1", "ep-2\n", "lost", "fail holds"},
	} {
		dir := runDir(t, -30*time.Second, "3")
		closeAt(t, dir, 28*time.Second)
		var pod corev1.Pod
		if err := g2.ReadJSON(dir, "relay-pod.json", &pod); err != nil {
			t.Fatal(err)
		}
		list := fmt.Sprintf(`{"kind": %q, "items": [{"metadata": {"name": "q1"}, "spec": {"node": %q, "block": %q, "reason": "ForcedStop"}}]}`, tc.kind, cmp.Or(tc.node, pod.Spec.NodeName), tc.block)
		if err := os.WriteFile(filepath.Join(dir, "quarantines.json"), []byte(list), 0o600); err != nil {
			t.Fatal(err)
		}
		if tc.pod != "" {
			claim := fmt.Sprintf(`{"metadata": {"uid": %q}, "status": {"allocation": {"devices": {"results": [{"pool": %q, "device": "ep-1"}]}}}}`, m10Claim, pod.Spec.NodeName)
			file := filepath.Join(dir, "relay-pod.json")
			err := os.Remove(file)
			if tc.pod != "lost" {
				err = os.WriteFile(file, fmt.Appendf(nil, `{"spec": {"nodeName": %q}}`, tc.pod), 0o600)
			}
			if err := cmp.Or(err, os.WriteFile(filepath.Join(dir, "r-claim.json"), []byte(claim), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		if tc.rBlock != "" {
			// The log has an early Cleaning of ep-1, but not whose it was.
			at := time.Date(2026, 12, 25, 13, 50, 0, 0, time.UTC)
			lines := strings.SplitAfter(nodeLog(at, at, "Cleaning"), "\n")
			for name, s := range map[string]string{"r-block": tc.rBlock, "node.log": lines[0] + lines[2] + lines[3]} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		obs, err := DeleteDelay(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%s %s", obs[3].Result, obs[5].Result); obs[3].Kind != "ng11-block" || obs[5].Kind != "ng11-quarantines" || got != tc.want {
			t.Errorf("%s, r-block %q, Pod %q: %s and %s: %s %q, want %s", list, tc.rBlock, tc.pod, obs[3].Kind, obs[5].Kind, got, obs[3].Reasons, tc.want)
		}
	}
}

// Without one of these files a call that outlives the drain still fails
// the run, and a run without such a call is INVALID.
func TestJudgeMissingFile(t *testing.T) {
	for _, tc := range []struct{ file, void string }{
		{"relay-pod.json", "ng11-image-files"}, {"image/sbom.txt", "ng11-image-files"}, {"r-claim.json", "ng11-dialogs"}, {"dialogs.log", "ng11-dialogs"},
		{"node.log", "ng11-node-log"}, {"quarantines.json", "ng11-quarantines"}, {"relay-pod.json", "ng11-node-log"},
	} {
		for _, listed := range []bool{false, true} {
			dir := runDir(t, -30*time.Second, "3")
			closeAt(t, dir, 28*time.Second)
			if listed {
				drainEarly(t, dir, 5*time.Second)
			}
			if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
				t.Fatal(err)
			}
			obs, err := DeleteDelay(dir)
			if err != nil {
				t.Fatalf("without %s: %v", tc.file, err)
			}
			r := g1.VariantRun{Observations: obs}
			r.Judge()
			if want := map[bool]runjson.VerdictValue{false: "INVALID", true: "FAIL"}[listed]; r.Verdict.Value != want {
				t.Errorf("without %s, listed %v: %s %q, want %s", tc.file, listed, r.Verdict.Value, r.Verdict.Reasons, want)
			}
			i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == tc.void })
			if i < 0 || obs[i].Result != "void" || !strings.Contains(fmt.Sprint(obs[i].Reasons), tc.file) || strings.Contains(fmt.Sprint(obs[i].Reasons), dir) {
				t.Errorf("without %s: observations %+v, want %s void for it, without the directory's path", tc.file, obs, tc.void)
			}
		}
	}
}

// A backend.pcap that lost packets voids ng11-released, also when its last
// list has the call, since a later list may be lost. A list after the
// drain's end still fails it.
func TestJudgeCaptureDrops(t *testing.T) {
	for _, tc := range []struct {
		early         time.Duration
		whole, losing string
	}{{0, "holds", "void"}, {500 * time.Millisecond, "fail", "void"}, {5 * time.Second, "fail", "fail"}} {
		dir := runDir(t, -30*time.Second, "3")
		closeAt(t, dir, 28*time.Second)
		if tc.early > 0 {
			drainEarly(t, dir, tc.early)
		}
		released := func(want string) {
			t.Helper()
			obs, err := DeleteDelay(dir)
			if err != nil {
				t.Fatal(err)
			}
			if o := obs[2]; o.Kind != "ng11-released" || string(o.Result) != want {
				t.Errorf("drained %v early: %s %s %q, want ng11-released %s", tc.early, o.Kind, o.Result, o.Reasons, want)
			}
		}
		released(tc.whole)
		name := filepath.Join(dir, "backend.pcap.stderr")
		b, err := os.ReadFile(name)
		if err == nil {
			err = os.WriteFile(name, bytes.Replace(b, []byte("\n0 packets dropped"), []byte("\n2 packets dropped"), 1), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		released(tc.losing)
	}
}

// drainEarly moves the end of the drain in dir's relay-R.log to d before.
// RTPengine still listed the call 5 s before it.
func drainEarly(t *testing.T, dir string, d time.Duration) {
	t.Helper()
	name := filepath.Join(dir, "relay-R.log")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	at := gatefault.DrainedAt(b, m10Epoch)
	old, early := "time="+at.Format(stamp)+" level=INFO msg=drained", "time="+at.Add(-d).Format(stamp)+" level=INFO msg=drained"
	if !bytes.Contains(b, []byte(old)) {
		t.Fatalf("relay-R.log has no %q", old)
	}
	if err := os.WriteFile(name, bytes.Replace(b, []byte(old), []byte(early), 1), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A claim without a UID voids ng11-dialogs: no dialog would be R's.
func TestJudgeClaimUID(t *testing.T) {
	dir := runDir(t, -30*time.Second, "3")
	if err := os.WriteFile(filepath.Join(dir, "r-claim.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	obs, err := DeleteDelay(dir)
	if err != nil {
		t.Fatal(err)
	}
	if o := obs[0]; o.Kind != "ng11-dialogs" || o.Result != "void" || !strings.Contains(fmt.Sprint(o.Reasons), "has no UID") {
		t.Errorf("%s %s %q, want ng11-dialogs void for the UID", o.Kind, o.Result, o.Reasons)
	}
}

// A drain that ended before the release fails only when both deletes were
// held: the other one may have ended it.
func TestTombstoneDrainedEarly(t *testing.T) {
	const reply, own, kamailio = "gate/offer-reply-held delay\n", "gate/own-delete-held hold\n", "gate/request-read pause\n"
	for _, tc := range []struct{ hits, want string }{{reply + own + kamailio, "fail"}, {reply + own, "void"}, {reply + kamailio, "void"}} {
		dir := runDir(t, -30*time.Second, "3")
		log, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
		if err != nil {
			t.Fatal(err)
		}
		// Closed, drained, released, then the call's delete.
		freed := gatefault.DrainedAt(log, m10Epoch).Add(-33 * time.Second)
		closeAt(t, dir, 40*time.Second)
		drainEarly(t, dir, 35*time.Second)
		err = errors.Join(os.WriteFile(filepath.Join(dir, "fault-hits.log"), []byte(tc.hits), 0o600),
			os.WriteFile(filepath.Join(dir, "hold.log"), fmt.Appendf(nil, "%d released deletes\n", freed.UnixNano()), 0o600))
		if err != nil {
			t.Fatal(err)
		}
		obs, err := Tombstone(dir)
		if err != nil {
			t.Fatal(err)
		}
		if o := obs[4]; o.Kind != "ng11-tombstone" || string(o.Result) != tc.want {
			t.Errorf("hits %q: %s %s %q, want ng11-tombstone %s", tc.hits, o.Kind, o.Result, o.Reasons, tc.want)
		}
	}
}

// The two deletes may be held in either order. Without one hit, or the
// file, a run whose drain ended early still fails.
func TestTombstoneHits(t *testing.T) {
	const reply, own, kamailio, drain = "gate/offer-reply-held delay\n", "gate/own-delete-held hold\n", "gate/request-read pause\n", "drain/before-close pause\n"
	for _, tc := range []struct{ hits, want string }{
		{reply + own + kamailio + drain, "holds"}, {reply + kamailio + own + drain, "holds"},
		{own + reply + kamailio + drain, "void"}, {reply + own + drain + kamailio, "void"}, {reply + drain + own + kamailio, "void"},
		{reply + kamailio + drain, "void"}, {reply + own + kamailio, "void"}, {reply + own + own + kamailio + drain, "void"},
		{reply + own + kamailio + strings.TrimSuffix(drain, "\n"), "void"}, {"", "void"},
	} {
		for _, early := range []bool{false, true} {
			dir := runDir(t, -30*time.Second, "3")
			closeAt(t, dir, 28*time.Second)
			if early {
				drainEarly(t, dir, 5*time.Second)
			}
			name := filepath.Join(dir, "fault-hits.log")
			err := os.Remove(name)
			if tc.hits != "" {
				err = os.WriteFile(name, []byte(tc.hits), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			obs, err := Tombstone(dir)
			if err != nil {
				t.Fatal(err)
			}
			if o := obs[3]; o.Kind != "ng11-faults" || string(o.Result) != tc.want {
				t.Errorf("hits %q: %s %s %q, want ng11-faults %s", tc.hits, o.Kind, o.Result, o.Reasons, tc.want)
			}
			// M10's kind run has no tombstone, so it never passes.
			r := g1.VariantRun{Observations: obs}
			r.Judge()
			if want := map[bool]runjson.VerdictValue{false: "INVALID", true: "FAIL"}[early]; r.Verdict.Value != want {
				t.Errorf("hits %q, drained early %v: %s %q, want %s", tc.hits, early, r.Verdict.Value, r.Verdict.Reasons, want)
			}
		}
	}
}

// cutLast cuts file, a journal, before its last record.
func cutLast(file string) error {
	all, err := journal.Records(file)
	b, rerr := os.ReadFile(file)
	if err := errors.Join(err, rerr); err != nil {
		return err
	}
	for size := len(bytes.TrimRight(b, "\x00")) - 1; size > 0; size-- {
		if err := os.Truncate(file, int64(size)); err != nil {
			return err
		}
		if rs, err := journal.Records(file); err == nil && len(rs) == len(all)-1 {
			return nil
		}
	}
	return errors.New("no cut leaves one record less")
}

// Without the driver's releases or the whole journal, ng11-faults is void.
func TestTombstoneMissingFile(t *testing.T) {
	for _, tc := range []struct {
		file string
		mod  func(file string) error
	}{{"hold.log", os.Remove}, {"ng.journal", os.Remove}, {"ng.journal", cutLast}} {
		file, dir := tc.file, runDir(t, -30*time.Second, "3")
		hits := []byte("gate/offer-reply-held delay\ngate/own-delete-held hold\ngate/request-read pause\ndrain/before-close pause\n")
		if err := errors.Join(os.WriteFile(filepath.Join(dir, "fault-hits.log"), hits, 0o600), tc.mod(filepath.Join(dir, file))); err != nil {
			t.Fatal(err)
		}
		obs, err := Tombstone(dir)
		if err != nil {
			t.Fatal(err)
		}
		if o := obs[3]; o.Kind != "ng11-faults" || o.Result != "void" || !strings.Contains(fmt.Sprint(o.Reasons), file) {
			t.Errorf("without %s, or part of it: %s %s %q, want ng11-faults void for it", file, o.Kind, o.Result, o.Reasons)
		}
	}
}
