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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// m07Pods is Kamailio's Pod with uid on cp, whose containers restarted n
// times, with ready as the status of its Ready condition.
func m07Pods(uid, ready string, n int) string {
	return fmt.Sprintf(`{"items": [{"metadata": {"uid": %q}, "spec": {"nodeName": "cp"}, "status": {"conditions": [{"type": "Ready", "status": %q}],
  "containerStatuses": [{"name": "postgres"}, {"name": "kamailio", "restartCount": %d}]}}]}`, uid, ready, n)
}

// m07Dialog is a dialog as kamcmd dlg.list lists it.
func m07Dialog(id, dra string) string {
	return "{\n\th_entry: 1\n\tcall-id: " + id + "\n\tstate: 4\n\tvariables: {\n\t\t{\n\t\t\tdra: " + dra + "\n\t\t}\n\t}\n}\n"
}

// m07Run is the run.json, after edit, of a call that relay-1 answered at
// start, in seconds since the epoch, with its BYE at end and its delete a
// second later.
func m07Run(t *testing.T, start, end int64, edit func(*runjson.Run)) string {
	t.Helper()
	bye := time.Unix(end, 0)
	r := replacement().Call
	r.NGRequests = []runjson.NGRequest{{At: time.Unix(start, 0), Relay: "relay-1", Command: "answer"}, {At: bye.Add(time.Second), Relay: "relay-1", Command: "delete"}}
	r.CaptureHealth = []runjson.CaptureHealth{{}, wholeBridge(bye)}
	if edit != nil {
		edit(&r)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// runFailed gives a call's run check the error why, when there is one, and
// adds the checks others to one that passed.
func runFailed(why string, others ...runjson.SmokeCheck) func(*runjson.Run) {
	return func(r *runjson.Run) {
		if why != "" {
			r.Smoke[0] = runjson.SmokeCheck{Name: "run", Error: why}
		}
		r.Smoke = append(append(r.Smoke, runjson.SmokeCheck{Name: "sip caller user", OK: true}), others...)
	}
}

func TestM07(t *testing.T) {
	two := m07Dialog("c1", "1001:claim-1:e1:") + m07Dialog("c2", "1002:claim-2:e2:")
	one := m07Dialog("c2", "1002:claim-2:e2:")
	noDRA := strings.ReplaceAll(two, "dra: ", "x: ")
	const killed, listed = "kill\t1010\nsigterm\t1010\n", "kill\t1010\nsigterm\t1010\nready\t1030\nlisted\t1031\n"
	const noBYE = "execution/call: 10.77.0.21:5060 got no 200 for the BYE: not within 2m30s"
	lost := runjson.SmokeCheck{Name: "sip bye answered", Error: "no 200 from 10.77.0.10:5060 to 10.77.0.21:5060 for the caller's BYE"}
	restarted := m07Pods("p1", "True", 1)
	// early adds a delete at relay at second at, the loss of lost packets
	// one way and the checks others.
	early := func(relay string, at int64, lost int, others ...runjson.SmokeCheck) func(*runjson.Run) {
		return func(r *runjson.Run) {
			r.NGRequests = slices.Insert(r.NGRequests, 1, runjson.NGRequest{At: time.Unix(at, 0), Relay: relay, Command: "delete"})
			r.Directions[0].Loss.EndToEnd.Lost = lost
			r.Smoke = append(r.Smoke, others...)
		}
	}
	noTone := func(r *runjson.Run) {
		r.Smoke = append(r.Smoke, runjson.SmokeCheck{Name: "capture drops"}, runjson.SmokeCheck{Name: "ua-b tone"})
	}
	for _, tc := range []struct {
		name, pods, before, after, marks string
		end                              int64
		edit                             func(*runjson.Run)
		want                             string
	}{
		{"kept", restarted, two, two, listed, 1120, nil, "holds holds holds holds holds holds"},
		{"a dialog lost", restarted, two, one, listed, 1120, nil, "holds holds holds fail holds holds"},
		{"an epoch changed", restarted, two, strings.Replace(two, ":e2:", ":e3:", 1), listed, 1120, nil, "holds holds holds fail holds holds"},
		{"listed after the call's end", restarted, two, one, listed, 1025, nil, "holds holds fail void void void"},
		{"the call ended early with a UA that failed", restarted, two, one, listed, 1025,
			func(r *runjson.Run) { r.Smoke = append(r.Smoke, runjson.SmokeCheck{Name: "ua-b pjsua exit"}) }, "holds holds void void void void"},
		{"Kamailio ended the call", restarted, two, one, listed, 1025,
			runFailed(noBYE), "holds holds fail void void void"},
		{"the call ended early and packets were lost", restarted, two, one, listed, 1025,
			runFailed("", runjson.SmokeCheck{Name: "capture drops"}, runjson.SmokeCheck{Name: "sip no stray message", Error: "not judged"}), "holds holds fail void void void"},
		{"Kamailio ended the call and a later step failed", restarted, two, one, listed, 1025, runFailed(noBYE + "; execution/capture: x"), "holds holds fail void void void"},
		{"the call ended early and a later step failed", restarted, two, one, listed, 1025, runFailed("execution/capture: x"), "holds holds fail void void void"},
		{"the call ended early and its checks are missing", restarted, two, one, listed, 1025, func(r *runjson.Run) { r.Smoke = nil }, "holds holds void void void void"},
		{"g0run ended the call with its capture", restarted, two, one, listed, 1025,
			runFailed("execution/call: 10.77.0.21:5060 got no 200 for the BYE: the capture ended before it"), "holds holds void void void void"},
		{"g0run was stopped", restarted, two, one, listed, 1025,
			runFailed("execution/call: 10.77.0.21:5060 got no 200 for the BYE: context canceled"), "holds holds void void void void"},
		{"a UA failed and the call lasted", restarted, two, two, listed, 1120,
			runFailed("", runjson.SmokeCheck{Name: "ua-b pjsua exit"}), "holds holds void holds void holds"},
		{"no 200 for the caller's BYE", restarted, two, two, listed, 1120, runFailed(noBYE, lost), "holds holds holds fail fail fail"},
		{"no 200 for the BYE and no second listing", restarted, two, "", killed + "ready\t1030\n", 1120, runFailed(noBYE, lost), "holds holds holds fail fail fail"},
		{"no 200 for a BYE before Ready", restarted, two, two, "kill\t1010\nsigterm\t1010\nready\t1125\nlisted\t1126\n", 1120, runFailed(noBYE, lost), "holds holds holds void void void"},
		{"no 200 for the BYE and another failure", restarted, two, two, listed, 1120, runFailed(noBYE+"; execution/capture: x", lost), "holds holds void void void void"},
		{"the callee did not answer the BYE", restarted, two, two, listed, 1120,
			runFailed(noBYE, runjson.SmokeCheck{Name: "sip bye answered", Error: "the callee did not answer the caller's BYE that 10.77.0.10:5060 relayed"}), "holds holds holds void void void"},
		{"no 200 for a BYE before the kill", restarted, two, two, listed, 1005, runFailed(noBYE, lost), "holds holds void void void void"},
		{"no 200 for the BYE with a UA that failed", restarted, two, two, listed, 1120, runFailed(noBYE, lost, runjson.SmokeCheck{Name: "ua-b pjsua exit"}), "holds holds void void void void"},
		{"no 200 for the BYE and packets lost", restarted, two, two, listed, 1120, runFailed(noBYE, lost, runjson.SmokeCheck{Name: "capture drops"}), "holds holds void void void void"},
		{"no BYE of the caller", restarted, two, two, listed, 1120,
			runFailed(noBYE, runjson.SmokeCheck{Name: "sip bye answered", Error: "no BYE from 10.77.0.21:5060 to 10.77.0.10:5060"}), "holds holds holds void void void"},
		{"the call ended early after the listing", restarted, two, two, listed, 1060, nil, "holds holds fail holds holds holds"},
		{"the second listing failed", restarted, two, "error: 500", listed, 1120, nil, "holds holds holds void holds holds"},
		{"listed between the BYE and the delete", restarted, two, noDRA, listed, 1031, nil, "holds holds fail void holds holds"},
		{"Ready and then not", m07Pods("p1", "False", 1), two, two, listed, 1120, nil, "holds void holds holds holds holds"},
		{"Ready and then restarted again", m07Pods("p1", "False", 2), two, two, listed, 1120, nil, "holds fail holds holds holds holds"},
		{"the call ended before the restart", restarted, two, one, listed, 1005, nil, "holds holds void void void void"},
		{"the kill between the BYE and the delete", restarted, two, one, listed, 1009, nil, "holds holds void void void void"},
		{"the capture lost packets", restarted, two, one, listed, 1120,
			func(r *runjson.Run) { r.Smoke = append(r.Smoke, runjson.SmokeCheck{Name: "capture drops"}) }, "holds holds void void void void"},
		{"no tone, and the capture lost packets", restarted, two, two, listed, 1120, noTone, "holds holds void void fail void"},
		{"no tone, the capture lost packets and the kill after the BYE", restarted, two, two, listed, 1005, noTone, "holds holds void void void void"},
		{"media lost", restarted, two, two, listed, 1120,
			func(r *runjson.Run) { r.Directions[0].Loss.EndToEnd.Lost = 3 }, "holds holds holds holds fail holds"},
		{"Kamailio logged a failure", restarted, two, two, listed, 1120,
			func(r *runjson.Run) { r.Smoke = append(r.Smoke, runjson.SmokeCheck{Name: "kamailio log"}) }, "holds holds holds holds fail holds"},
		{"the delete at another relay", restarted, two, two, listed, 1120,
			func(r *runjson.Run) { r.NGRequests[1].Relay = "relay-2" }, "holds holds holds holds holds fail"},
		{"a delete before Ready", restarted, two, one, listed, 1120, early("relay-1", 1020, 3), "holds holds holds fail fail fail"},
		{"a delete before the BYE", restarted, two, two, listed, 1120, early("relay-1", 1040, 0), "holds holds holds holds holds fail"},
		{"a delete before the BYE and the second listing failed", restarted, two, "error: 500", listed, 1120, early("relay-1", 1040, 3), "holds holds holds void fail fail"},
		{"a delete before Ready and no second listing", restarted, two, "", killed + "ready\t1030\n", 1120, early("relay-1", 1020, 0), "holds holds holds void holds fail"},
		{"a delete before the BYE and lost packets", restarted, two, two, listed, 1120,
			early("relay-1", 1040, 0, runjson.SmokeCheck{Name: "capture drops"}), "holds holds void void void void"},
		{"a delete before the kill", restarted, two, two, listed, 1120, early("relay-1", 1005, 0), "holds holds holds holds holds holds"},
		{"another relay's delete before the BYE", restarted, two, two, listed, 1120, early("relay-2", 1040, 0), "holds holds holds holds holds holds"},
		{"no delete after the BYE", restarted, two, two, listed, 1120,
			func(r *runjson.Run) { r.NGRequests = r.NGRequests[:1] }, "holds holds holds holds holds fail"},
		{"no second listing", restarted, two, "", killed + "ready\t1030\n", 1120, nil, "holds holds holds void holds holds"},
		{"no second listing, media lost and the delete at another relay", restarted, two, "", killed + "ready\t1030\n", 1120, func(r *runjson.Run) {
			r.Directions[0].Loss.EndToEnd.Lost, r.NGRequests[1].Relay = 3, "relay-2"
		}, "holds holds holds void fail fail"},
		{"never Ready again", m07Pods("p1", "False", 1), two, "", killed, 1120, nil, "holds fail holds void void void"},
		{"container not started again", m07Pods("p1", "False", 0), two, "", killed, 1120, nil, "holds fail holds void void void"},
		{"Ready after the wait", restarted, two, "", killed, 1120, nil, "holds void holds void void void"},
		{"no dialog before", restarted, "", two, listed, 1120, nil, "holds holds holds void holds holds"},
		{"no dra in either listing", restarted, noDRA, noDRA, listed, 1120, nil, "holds holds holds void holds holds"},
		{"no dra in the first listing", restarted, noDRA, two, listed, 1120, nil, "holds holds holds void holds holds"},
		{"a dialog lost and no dra", restarted, noDRA, "", listed, 1120, nil, "holds holds holds fail holds holds"},
		{"no listing before the kill", m07Pods("p1", "False", 1), "error: 500", "", killed, 1120, nil, "holds fail holds void void void"},
		{"only the listing before the kill failed", restarted, "error: 500", two, listed, 1120, nil, "holds holds holds void holds holds"},
		{"Kamailio's Pods cut", `{"items": [`, two, one, listed, 1120, nil, "holds void holds fail holds holds"},
		{"not restarted", m07Pods("p1", "True", 0), two, "", killed, 1120, nil, "void void holds void void void"},
		{"the other signal", restarted, two, two, strings.Replace(listed, "sigterm", "sigkill", 1), 1120, nil, "void holds holds holds holds holds"},
		{"a new Pod", m07Pods("p2", "False", 1), two, "", killed, 1120, nil, "void void holds void void void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "sigterm")
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "kamailio-before.json"): m07Pods("p1", "True", 0),
				filepath.Join(dir, "kamailio-after.json"): tc.pods, filepath.Join(dir, "dialogs-before.txt"): tc.before + "# end\n",
				filepath.Join(dir, "dialogs-after.txt"): tc.after + "# end\n", filepath.Join(dir, "marks.tsv"): tc.marks,
				filepath.Join(dir, "call", "run.json"): m07Run(t, 1000, tc.end, tc.edit)})
			wantM07(t, dir, tc.want+" void void") // no call after the kill
		})
	}
}

// Of a run with a call through each relay, either call can fail it.
func TestM07TwoCalls(t *testing.T) {
	both := m07Dialog("c1", "1001:claim-1:e1:") + m07Dialog("c2", "1002:claim-2:e2:")
	c1, c2 := m07Dialog("c1", "1001:claim-1:e1:"), m07Dialog("c2", "1002:claim-2:e2:")
	undeleted := func(r *runjson.Run) {
		r.NGRequests = slices.DeleteFunc(r.NGRequests, func(n runjson.NGRequest) bool { return n.Relay == "relay-2" && n.Command == "delete" })
	}
	judged := func(o runjson.Outcome, result runjson.JudgmentResult) func(*runjson.Run) {
		return func(r *runjson.Run) {
			r.Outcome, r.Judgments = &o, []runjson.Judgment{{Kind: "crosstalk", Result: result}}
		}
	}
	for _, tc := range []struct {
		name, before, after string
		byes                [2]int64
		edit                func(*runjson.Run)
		want                string
	}{
		{"kept", both, both, [2]int64{1180, 1190}, nil, "holds holds holds holds holds holds holds"},
		{"the first dialog lost", both, c2, [2]int64{1180, 1190}, nil, "holds holds holds holds fail holds holds"},
		{"the second dialog lost", both, c1, [2]int64{1180, 1190}, nil, "holds holds holds holds fail holds holds"},
		{"the second dialog not listed before", c1, both, [2]int64{1180, 1190}, nil, "holds holds holds holds void holds holds"},
		{"the first call ended early", both, both, [2]int64{1150, 1190}, nil, "holds holds holds fail holds holds holds"},
		{"the second call ended early", both, both, [2]int64{1180, 1150}, nil, "holds holds holds fail holds holds holds"},
		{"the second call ended before Ready", both, both, [2]int64{1180, 1020}, nil, "holds holds holds fail void void void"},
		{"the second call lost media", both, both, [2]int64{1180, 1190},
			func(r *runjson.Run) { r.Directions[3].Loss.EndToEnd.Lost = 1 }, "holds holds holds holds holds fail holds"},
		{"relay-2 got no delete", both, both, [2]int64{1180, 1190}, undeleted, "holds holds holds holds holds holds fail"},
		{"relay-2 got no delete, the first call ended before Ready", both, both, [2]int64{1020, 1190}, undeleted, "holds holds holds fail void void fail"},
		{"the oracle failed them", both, both, [2]int64{1180, 1190}, judged(runjson.Outcome{}, "fail"), "holds holds fail holds holds holds holds"},
		{"the oracle failed them in a run that does not count", both, both, [2]int64{1180, 1190},
			judged(runjson.Outcome{NotCounted: []runjson.Reason{"x"}}, "fail"), "holds holds void holds holds holds holds"},
		{"the oracle could not judge them", both, both, [2]int64{1180, 1190}, judged(runjson.Outcome{}, "void"), "holds holds void holds holds holds holds"},
		{"g0run judge did not run", both, both, [2]int64{1180, 1190}, func(r *runjson.Run) { r.Outcome = nil }, "holds holds void holds holds holds holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "sigterm")
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "kamailio-before.json"): m07Pods("p1", "True", 0),
				filepath.Join(dir, "kamailio-after.json"): m07Pods("p1", "True", 1), filepath.Join(dir, "dialogs-before.txt"): tc.before + "# end\n",
				filepath.Join(dir, "dialogs-after.txt"): tc.after + "# end\n",
				filepath.Join(dir, "marks.tsv"):         "kill\t1010\nsigterm\t1010\nready\t1030\nlisted\t1031\n",
				filepath.Join(dir, "call", "call.json"): `{"caller": "ua-a", "callee": "ua-b", "duration": "3m0s"}`})
			writeTwoCalls(t, filepath.Join(dir, "call"), 1000, tc.byes, func(r *runjson.Run, _ *lab.FinalVerdict, _ *topology.Topology) {
				if tc.edit != nil {
					tc.edit(r)
				}
			})
			wantM07(t, dir, tc.want+" void void") // no call after the kill
		})
	}
}

// The two calls have to last the length that g0run recorded.
func TestM07RecordedLength(t *testing.T) {
	for length, want := range map[string]runjson.JudgmentResult{"3m0s": "holds", "3m35s": "fail"} {
		dir := t.TempDir()
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "call", "call.json"): `{"caller": "ua-a", "callee": "ua-b", "duration": "` + length + `"}`})
		writeTwoCalls(t, filepath.Join(dir, "call"), 1000, [2]int64{1180, 1190}, nil)
		obs, err := keptCalls(dir, map[string]time.Time{"kill": time.Unix(1010, 0), "ready": time.Unix(1030, 0)})
		if i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "m07-call-kept" }); err != nil || i < 0 || obs[i].Result != want {
			t.Errorf("%s: %+v, %v; want m07-call-kept %s", length, obs, err, want)
		}
	}
}

// A run that cannot be split by call still shows what the oracle failed.
func TestM07OracleUnsplit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sigterm")
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "call", "call.json"): `{"caller": "ua-a", "callee": "ua-b", "duration": "3m0s"}`})
	writeTwoCalls(t, filepath.Join(dir, "call"), 1000, [2]int64{1180, 1190}, func(r *runjson.Run, _ *lab.FinalVerdict, top *topology.Topology) {
		r.Outcome, r.Judgments = &runjson.Outcome{}, []runjson.Judgment{{Kind: "crosstalk", Result: "fail"}}
		top.Sets["ua-c"] = 1
	})
	obs, err := M07(dir)
	if err == nil || len(obs) != 5 || obs[2].Kind != "m07-oracle" || obs[2].Result != "fail" {
		t.Errorf("M07() = %+v, %v; want m07-oracle's fail before the calls after the kill, and an error", obs, err)
	}
}

// wantM07 checks the results of what M07 finds in dir, in its order.
func wantM07(t *testing.T, dir, want string) {
	t.Helper()
	obs, err := M07(dir)
	var got []string
	for _, o := range obs {
		got = append(got, string(o.Result))
	}
	if err != nil || strings.Join(got, " ") != want {
		t.Errorf("M07() = %+v, %v; want %s", obs, err, want)
	}
}

// A listing that is empty or cut shows neither lost nor kept dialogs.
func TestM07ListingCut(t *testing.T) {
	two := m07Dialog("c1", "1001:claim-1:e1:") + m07Dialog("c2", "1002:claim-2:e2:")
	for _, file := range []string{"dialogs-before.txt", "dialogs-after.txt"} {
		for _, left := range []string{"", two[:len(two)/2]} {
			dir := t.TempDir()
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "dialogs-before.txt"): two + "# end\n", filepath.Join(dir, "dialogs-after.txt"): two + "# end\n"})
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, file): left})
			if o := dialogsKept(dir, "", nil); o.Result != "void" {
				t.Errorf("m07-dialogs-kept with %d bytes of %s = %+v, want void", len(left), file, o)
			}
		}
	}
}

// In the variants without a call through each relay, a call that was not yet
// written or that its BYE ended is noted, and any other lost one fails.
func TestM07VariantDialogs(t *testing.T) {
	const dra = "1001:claim-1:e1:"
	held := func(state string) string {
		return strings.Replace(m07Dialog("m07-held", dra), "state: 4", "state: "+state, 1)
	}
	ended := strings.Replace(held("5"), "dra: ", "x: ", 1)
	other := strings.Replace(held("4"), ":e1:", ":e2:", 1)
	for _, tc := range []struct{ name, kind, before, after, want, note string }{
		{"ringing and not written", "ringing", held("2"), "", "holds", "m07-held was not yet written"},
		{"ringing and kept", "ringing", held("2"), held("2"), "holds", ""},
		{"ringing with another epoch after", "ringing", held("2"), other, "fail", "lost or changed"},
		{"answered and lost", "ringing", held("3"), "", "fail", "lost or changed"},
		{"another call lost beside", "ringing", held("2") + m07Dialog("c1", dra), "", "fail", "c1 lost or changed"},
		{"no held call", "ringing", "", "", "void", "no dialog before"},
		{"kept after its BYE", "bye", held("4"), held("4"), "holds", ""},
		{"ended by its BYE", "bye", held("4"), ended, "holds", "m07-held had ended"},
		{"lost after its BYE", "bye", held("4"), "", "fail", "lost or changed"},
		{"another epoch after its BYE", "bye", held("4"), other, "fail", "lost or changed"},
		{"listed after the BYE", "bye", ended, held("4"), "void", "no dra variable"},
		{"second listing failed", "bye", held("4"), "error: 500", "void", "error: 500"},
		{"ended without a BYE", "ringing", held("4"), ended, "fail", "lost or changed"},
		{"no state", "ringing", strings.Replace(held("2"), "state: 2", "x: 2", 1), held("2"), "void", "no state"},
		{"a state that is no number", "ringing", held("x"), held("2"), "void", "invalid syntax"},
		{"answered and kept until the ACK", "ack", held("3"), held("4"), "holds", ""},
		{"answered and lost before the ACK", "ack", held("3"), "", "fail", "lost or changed"},
		{"no held call to answer", "ack", "", "", "void", "no dialog before"},
		{"no call before", "new", "", m07Dialog("m07-new-1", dra), "holds", ""},
		{"a call before that is lost", "api", m07Dialog("c1", dra), "", "fail", "c1 lost or changed"},
		{"first listing failed", "new", "error: 500", "", "void", "error: 500"},
	} {
		dir := t.TempDir()
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "dialogs-before.txt"): tc.before + "# end\n", filepath.Join(dir, "dialogs-after.txt"): tc.after + "# end\n"})
		o := variantDialogs(dir, tc.kind)
		if string(o.Result) != tc.want || (len(o.Reasons) == 0) != (tc.note == "") || !strings.Contains(fmt.Sprint(o.Reasons), tc.note) {
			t.Errorf("%s: variantDialogs() = %+v, want %s and %q", tc.name, o, tc.want, tc.note)
		}
	}
}

// A new-call.json or run.json that cannot be read does not hide that
// Kamailio was not Ready again.
func TestM07Unread(t *testing.T) {
	for variant, file := range map[string]string{"new-sigterm": "new-call.json", "sigterm": "call/run.json"} {
		dir := filepath.Join(t.TempDir(), variant)
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): "kill\t1010\nsigterm\t1010\n", filepath.Join(dir, file): "",
			filepath.Join(dir, "kamailio-before.json"): m07Pods("p1", "True", 0), filepath.Join(dir, "kamailio-after.json"): m07Pods("p1", "False", 1)})
		var r g1.VariantRun
		if err := r.JudgeFiles("M07", dir, dir, M07); err != nil || r.Verdict.Value != "FAIL" {
			t.Errorf("M07's verdict without %s = %+v, %v; want FAIL", file, r.Verdict, err)
		}
	}
}

// A bad line of marks.tsv hides no failure that the others show, and shows
// none itself.
func TestM07MarksCut(t *testing.T) {
	for _, tc := range []struct {
		name, marks, ready string
		lost               int
		want               string
	}{
		{"media lost, no second listing", "kill\t1010\nsigterm\t1010\nready\t1030\nlist", "True", 3, "FAIL"},
		{"media lost, a bad signal", "kill\t1010\nsigterm\nready\t1030\nlisted\t1031\n", "True", 3, "FAIL"},
		{"a bad ready, and the Pod not Ready later", "kill\t1010\nsigterm\t1010\nready\t10", "False", 0, "INVALID"},
	} {
		dir := filepath.Join(t.TempDir(), "sigterm")
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): tc.marks,
			filepath.Join(dir, "kamailio-before.json"): m07Pods("p1", "True", 0), filepath.Join(dir, "kamailio-after.json"): m07Pods("p1", tc.ready, 1),
			filepath.Join(dir, "call", "run.json"): m07Run(t, 1000, 1120, func(r *runjson.Run) { r.Directions[0].Loss.EndToEnd.Lost = tc.lost })})
		var r g1.VariantRun
		if err := r.JudgeFiles("M07", dir, dir, M07); err != nil || string(r.Verdict.Value) != tc.want {
			t.Errorf("%s: M07's verdict = %+v, %v; want %s", tc.name, r.Verdict, err, tc.want)
		}
	}
}

// stubCall has analyzeCall return checks for the call after the restart,
// and returns that call's topology.json.
func stubCall(t *testing.T, checks ...g0a.Check) string {
	t.Helper()
	old := analyzeCall
	analyzeCall = func(_ string, _ topology.Topology, c g0a.Call) []g0a.Check {
		if c != (g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}) {
			t.Errorf("the call analyzed is %+v", c)
		}
		return checks
	}
	t.Cleanup(func() { analyzeCall = old })
	b, err := json.Marshal(topology.G0b())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// m07Judged is run, the run.json of okCall, as a run of the item M01 that
// g0run judge gave one judgment, of result.
func m07Judged(t *testing.T, run []byte, result runjson.JudgmentResult) string {
	t.Helper()
	r, err := runjson.Decode(bytes.NewReader(run))
	if err != nil {
		t.Fatal(err)
	}
	r.Purpose, r.Smoke, r.OracleSHA256 = "baseline", nil, runjson.SHA256(strings.Repeat("a", 64))
	j := runjson.Judgment{ID: "packets-ua-a", Kind: "packets", Result: result, EvidenceFrom: &r.Start, EvidenceTo: &r.End}
	if result != "holds" {
		j.Reasons = []runjson.Reason{"observation-requirement/coverage: x"}
	}
	r.Judgments, r.Outcome = []runjson.Judgment{j}, &runjson.Outcome{Declared: "pass", Holds: result == "holds", Reasons: j.Reasons}
	var out bytes.Buffer
	if err := r.Encode(&out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// A new-* run fails without a completed call, unless SIPp placed none.
func TestM07NewCall(t *testing.T) {
	last, verdict := okCall(t)
	top := stubCall(t, g0a.Check{Name: "ng delete"})
	holds, failed := m07Judged(t, last, "holds"), m07Judged(t, last, "fail")
	for _, tc := range []struct{ name, ready, call, lost, run, want string }{
		{"completed", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "", holds, "holds holds holds holds holds"},
		{"none completed", "True", `{"placed": 9, "firstCompleted": null}`, "", holds, "holds holds holds fail holds"},
		{"none placed", "True", `{"placed": 0, "firstCompleted": null}`, "", holds, "holds holds holds void holds"},
		{"none completed and SIPp ended", "True", `{"placed": 9, "firstCompleted": null, "ended": true}`, "", holds, "holds holds holds void holds"},
		{"completed and SIPp ended", "True", `{"placed": 9, "firstCompleted": 1700000003.5, "ended": true}`, "", holds, "holds holds holds holds holds"},
		{"never Ready again", "False", `{"placed": 9, "firstCompleted": null}`, "", holds, "holds fail holds fail void"},
		{"new-call.json cut", "True", `{"placed": 9`, "", holds, "holds holds holds void holds"},
		{"oracle call that the oracle failed", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "", failed, "holds holds holds holds fail"},
		{"oracle call that the oracle failed, without its verdict", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "lab/verdict.json", failed, "holds holds holds holds fail"},
		{"oracle call that does not hold", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "", m07Judged(t, last, "void"), "holds holds holds holds void"},
		{"oracle call that was not judged", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "", string(last), "holds holds holds holds void"},
		{"oracle call whose run.json is refused", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "", `{"judgments": [{"result": "fail"}], "outcome": {"holds": false}}`, "holds holds holds holds void"},
		{"oracle call without run.json", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "run.json", holds, "holds holds holds holds void"},
		{"oracle call without its verdict", "True", `{"placed": 9, "firstCompleted": 1700000003.5}`, "lab/verdict.json", holds, "holds holds holds holds void"},
	} {
		dir := filepath.Join(t.TempDir(), "new-sigterm")
		files := map[string]string{filepath.Join(dir, "kamailio-before.json"): m07Pods("p1", "True", 0),
			filepath.Join(dir, "kamailio-after.json"): m07Pods("p1", tc.ready, 1), filepath.Join(dir, "new-call.json"): tc.call,
			filepath.Join(dir, "marks.tsv"): "kill\t1010\nsigterm\t1010\n", filepath.Join(dir, "dialogs-before.txt"): "# end\n", filepath.Join(dir, "dialogs-after.txt"): "# end\n"}
		if tc.ready == "True" {
			files[filepath.Join(dir, "marks.tsv")] = "kill\t1010\nsigterm\t1010\nready\t1030\nlisted\t1031\n"
			files[filepath.Join(dir, "call", "run.json")], files[filepath.Join(dir, "call", "lab", "verdict.json")] = tc.run, string(verdict)
			files[filepath.Join(dir, "call", "topology.json")] = top
		}
		delete(files, filepath.Join(dir, "call", tc.lost))
		labfake.WriteFiles(t, files)
		t.Run(tc.name, func(t *testing.T) { wantM07(t, dir, tc.want) })
	}
}

// An oracle call whose lab verdict's smoke part is not ok fails, judged or
// not.
func TestM07OracleCallNotOK(t *testing.T) {
	run, verdict := okCall(t)
	bad := strings.Replace(string(verdict), `"ok": true`, `"ok": false`, 1)
	bad = strings.Replace(bad, `"name": "smoke",
      "ok": true`, `"name": "smoke", "reasons": ["ua-a call confirmed: no"], "ok": false`, 1)
	for name, run := range map[string]string{"judged": m07Judged(t, run, "holds"), "not judged": string(run)} {
		dir := t.TempDir()
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "call", "run.json"): run,
			filepath.Join(dir, "call", "lab", "verdict.json"): bad})
		if o := m07OracleAfter(filepath.Join(dir, "call"), map[string]time.Time{"ready": time.Unix(1030, 0)}); o.Result != "fail" || !strings.Contains(fmt.Sprint(o.Reasons), "not ok: smoke") {
			t.Errorf("%s: %+v, want fail by smoke", name, o)
		}
	}
}

// The oracle call after the restart fails by a smoke check of its own, and
// is void when the checks have nothing to go by.
func TestM07OracleCallSmoke(t *testing.T) {
	run, verdict := okCall(t)
	var r runjson.Run
	if err := json.Unmarshal(run, &r); err != nil {
		t.Fatal(err)
	}
	answer, _ := callTimes(r)
	at := map[string]time.Time{"kill": answer.Add(-42500 * time.Millisecond), "ready": answer.Add(-9 * time.Second)}
	silent, noFile := errors.New("1031 Hz magnitude 0"), errors.New("open rec.wav: no such file or directory")
	noDelete, unread := g0a.Check{Name: "ng delete", Err: errors.New("no delete to relay-1")}, errors.New("capture not read")
	for _, tc := range []struct {
		name, lost string
		checks     []g0a.Check
		want       runjson.JudgmentResult
	}{
		{"checks pass", "", []g0a.Check{{Name: "capture read"}, {Name: "ng delete"}}, "holds"},
		{"no delete", "", []g0a.Check{{Name: "capture read"}, noDelete}, "fail"},
		{"capture not read", "", []g0a.Check{{Name: "capture read", Err: unread}, {Name: "ng delete", Err: unread}}, "void"},
		{"silence", "", []g0a.Check{{Name: "ua-a recording"}, {Name: "ua-a tone", Err: silent}}, "fail"},
		{"no recording", "", []g0a.Check{{Name: "ua-a recording", Err: noFile}, {Name: "ua-a tone", Err: noFile}, {Name: "ua-b tone"}}, "void"},
		{"no recording and no delete", "", []g0a.Check{{Name: "ua-a recording", Err: noFile}, {Name: "ua-a tone", Err: noFile}, noDelete}, "fail"},
		{"no topology.json", "topology.json", []g0a.Check{noDelete}, "void"},
	} {
		dir := t.TempDir()
		files := map[string]string{filepath.Join(dir, "call", "topology.json"): stubCall(t, tc.checks...),
			filepath.Join(dir, "call", "run.json"):            m07Judged(t, run, "holds"),
			filepath.Join(dir, "call", "lab", "verdict.json"): string(verdict)}
		delete(files, filepath.Join(dir, "call", tc.lost))
		labfake.WriteFiles(t, files)
		o := m07OracleAfter(filepath.Join(dir, "call"), at)
		if o.Result != tc.want || (o.Result == "holds") != strings.Contains(fmt.Sprint(o.Reasons), "answered 42.5 s after the kill") {
			t.Errorf("%s: %+v, want %s, and the time of the answer if it holds", tc.name, o, tc.want)
		}
		if o := m07OracleAfter(filepath.Join(dir, "call"), map[string]time.Time{"ready": at["ready"]}); o.Result == "holds" {
			t.Errorf("%s, without the kill's mark: %+v, want no holds", tc.name, o)
		}
		if o := m07OracleAfter(filepath.Join(dir, "call"), map[string]time.Time{"kill": at["kill"], "ready": answer}); o.Result == "holds" {
			t.Errorf("%s, answered before Ready: %+v, want no holds", tc.name, o)
		}
	}
}

// An api-* run fails when a call completed before the API server's start,
// and shows a refusal only by SIPp's errors.
func TestM07Refused(t *testing.T) {
	const marked = "api-down\t1005\nkill\t1010\nsigkill\t1010\napi-up\t1040\n"
	refusal := func(at, status string) string {
		return "2026-12-27\t10:00:00.5\t" + at + ": Aborting call on unexpected message for Call-Id 'm07-new-1@10.77.0.21': while expecting '100' (index 1), received 'SIP/2.0 " + status + "\nVia: x\n\n'\n"
	}
	ready := refusal("1020.5", "503 Not Ready")
	for _, tc := range []struct {
		name, marks, errs string
		completed         string
		want              string
	}{
		{"refused", marked, ready, "1050", "holds"},
		{"refused and none completed", marked, ready, "null", "holds"},
		{"a call completed", marked, ready, "1039.5", "fail"},
		{"a call completed and no errors", marked, "", "1030", "fail"},
		{"no errors", marked, "", "1050", "void"},
		{"refused before the kill", marked, refusal("1009.5", "503 Not Ready"), "1050", "void"},
		{"refused by the relays", marked, refusal("1020.5", "503 No Relay"), "1050", "void"},
		{"new-call.json cut", marked, ready, "", "void"},
		{"refused and SIPp ended", marked, ready, `null, "ended": true`, "void"},
		{"a call completed and SIPp ended", marked, ready, `1039.5, "ended": true`, "fail"},
		{"killed before the stop", "kill\t1010\napi-down\t1015\napi-up\t1040\n", ready, "1050", "void"},
		{"no start", "api-down\t1005\nkill\t1010\n", ready, "1050", "void"},
		{"no stop", "kill\t1010\napi-up\t1040\n", ready, "1050", "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "marks.tsv"): tc.marks,
				filepath.Join(dir, "new-call.json"): `{"placed": 9, "firstCompleted": ` + tc.completed + "}"})
			if tc.errs != "" {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "uac-new.err"): tc.errs})
			}
			at, err := marks(filepath.Join(dir, "marks.tsv"))
			if o := refusedUntil(dir, at); err != nil || string(o.Result) != tc.want {
				t.Errorf("refusedUntil() = %+v, %v; want %s", o, err, tc.want)
			}
		})
	}
}

// What the UAs and relay-1 log of the call of a ringing-* or bye-* run, up
// to the kill and after it.
const (
	ringA = "2026-12-27T10:00:00Z send INVITE sip:ua-b@10.77.0.22 SIP/2.0 (1 INVITE)\n2026-12-27T10:00:00.1Z recv SIP/2.0 180 Ringing (1 INVITE)\n"
	ringB = "2026-12-27T10:00:00Z recv INVITE sip:ua-b@10.77.0.22 SIP/2.0 (1 INVITE)\n2026-12-27T10:00:00Z send SIP/2.0 180 Ringing (1 INVITE)\n"
	okB   = "2026-12-27T10:01:00Z send SIP/2.0 200 OK (1 INVITE)\n"
	okA   = "2026-12-27T10:01:00.1Z recv SIP/2.0 200 OK (1 INVITE)\n"
	stopA = "2026-12-27T10:01:10Z send CANCEL sip:ua-b@10.77.0.22 SIP/2.0 (1 CANCEL)\n"

	byeA       = waitA + "2026-12-27T10:00:01Z send ACK sip:ua-b@10.77.0.22 SIP/2.0 (1 ACK)\n"
	byeB       = waitB + "2026-12-27T10:00:01Z recv ACK sip:ua-b@10.77.0.22 SIP/2.0 (1 ACK)\n"
	hungA      = "2026-12-27T10:00:09Z send BYE sip:ua-b@10.77.0.22 SIP/2.0 (2 BYE)\n"
	hungB      = "2026-12-27T10:00:09Z recv BYE sip:ua-b@10.77.0.22 SIP/2.0 (2 BYE)\n"
	endB       = "2026-12-27T10:01:00Z send SIP/2.0 200 OK (2 BYE)\n"
	waitA      = ringA + "2026-12-27T10:00:01Z recv SIP/2.0 200 OK (1 INVITE)\n"
	waitB      = ringB + "2026-12-27T10:00:01Z send SIP/2.0 200 OK (1 INVITE)\n"
	ackA       = "2026-12-27T10:00:58Z send ACK sip:ua-b@10.77.0.22 SIP/2.0 (1 ACK)\n"
	ackB       = "2026-12-27T10:00:58Z recv ACK sip:ua-b@10.77.0.22 SIP/2.0 (1 ACK)\n"
	sentA      = "2026-12-27T10:01:08Z send BYE sip:ua-b@10.77.0.22 SIP/2.0 (2 BYE)\n"
	gotB       = "2026-12-27T10:01:08Z recv BYE sip:ua-b@10.77.0.22 SIP/2.0 (2 BYE)\n"
	quitB      = "2026-12-27T10:02:20Z send BYE sip:ua-a@10.77.0.21 SIP/2.0 (1 BYE)\n"
	offerLine  = "[1798336800.1] INFO: [m07-held]: [control] Received command 'offer' from 10.77.0.10:2223\n"
	deleteLine = "[1798336810.1] INFO: [m07-held/tag/0]: [control] Received command 'delete' from 10.77.0.10:2223\n"
)

// The held call is judged by what came after the copies from before the
// kill, and a cut or missing file hides no failure that the others show.
func TestM07HeldCall(t *testing.T) {
	ringing := map[string]string{"ua-a-before.log": ringA, "ua-b-before.log": ringB,
		"held/ua-a/out/sip.log": ringA + stopA, "held/ua-b/out/sip.log": ringB + okB}
	bye := map[string]string{"ua-a-before.log": byeA + hungA, "ua-b-before.log": byeB + hungB,
		"held/ua-a/out/sip.log": byeA + hungA, "held/ua-b/out/sip.log": byeB + hungB + endB,
		"relay-1-before.log": offerLine, "relay-1-after.log": offerLine + deleteLine + "# end\n"}
	at := map[string]time.Time{"kill": time.Date(2026, 12, 27, 10, 0, 30, 0, time.UTC), "ready": time.Date(2026, 12, 27, 10, 0, 50, 0, time.UTC)}
	for _, tc := range []struct {
		name  string
		files map[string]string
		edit  map[string]string // "" for a file that is missing
		want  string
	}{
		{"dropped", ringing, nil, "holds"},
		{"a 200 for the caller", ringing, map[string]string{"held/ua-a/out/sip.log": ringA + okA + stopA}, "fail"},
		{"a 200 for the caller, its log cut", ringing, map[string]string{"held/ua-a/out/sip.log": ringA + okA + "2026"}, "fail"},
		{"a 200 for the caller, the callee's log missing", ringing,
			map[string]string{"held/ua-a/out/sip.log": ringA + okA, "held/ua-b/out/sip.log": ""}, "fail"},
		{"the caller's log ends early", ringing, map[string]string{"held/ua-a/out/sip.log": ringA + strings.Replace(stopA, "10:01:10Z", "10:01:04Z", 1)}, "void"},
		{"nothing in the caller's log after the kill", ringing, map[string]string{"held/ua-a/out/sip.log": ringA}, "void"},
		{"the caller's log cut", ringing, map[string]string{"held/ua-a/out/sip.log": ringA + stopA + "2026"}, "void"},
		{"no 200 of the callee", ringing, map[string]string{"held/ua-b/out/sip.log": ringB}, "void"},
		{"answered before the kill", ringing, map[string]string{"ua-b-before.log": ringB + okB, "held/ua-b/out/sip.log": ringB + okB + okB}, "void"},
		{"the caller got the 200 before the kill", ringing,
			map[string]string{"ua-a-before.log": ringA + okA, "held/ua-a/out/sip.log": ringA + okA + stopA}, "void"},
		{"no copy of the callee's log", ringing, map[string]string{"ua-b-before.log": ""}, "void"},
		{"no copy of the caller's log", ringing, map[string]string{"ua-a-before.log": ""}, "void"},
		{"another log than the copy's", ringing, map[string]string{"held/ua-a/out/sip.log": stopA + stopA + stopA}, "void"},
		{"the 200 sent before Kamailio was Ready", ringing, map[string]string{"held/ua-b/out/sip.log": ringB + strings.Replace(okB, "10:01:00Z", "10:00:40Z", 1)}, "void"},
		{"the 200 sent before the kill", ringing, map[string]string{"held/ua-a/out/sip.log": ringA + strings.Replace(okA, "10:01:00", "10:00:20", 1) + stopA,
			"held/ua-b/out/sip.log": ringB + strings.Replace(okB, "10:01:00Z", "10:00:20Z", 1)}, "void"},
		{"the INVITE after the kill", ringing, map[string]string{"ua-b-before.log": strings.ReplaceAll(ringB, "10:00:00Z", "10:00:35Z"),
			"held/ua-b/out/sip.log": strings.ReplaceAll(ringB, "10:00:00Z", "10:00:35Z") + okB}, "void"},
		{"deleted", bye, nil, "holds"},
		{"no delete", bye, map[string]string{"relay-1-after.log": offerLine + "# end\n"}, "fail"},
		{"no delete, the callee's log cut", bye, map[string]string{"relay-1-after.log": offerLine + "# end\n", "held/ua-b/out/sip.log": byeB + hungB + endB + "2026"}, "fail"},
		{"only a delete before the BYE", bye, map[string]string{"relay-1-before.log": offerLine + deleteLine}, "fail"},
		{"another call's delete", bye, map[string]string{"relay-1-after.log": offerLine + strings.Replace(deleteLine, "m07-held", "m07-other", 1) + "# end\n"}, "fail"},
		{"relay-1's log cut", bye, map[string]string{"relay-1-after.log": offerLine}, "void"},
		{"relay-1's log cut in a line", bye, map[string]string{"relay-1-after.log": offerLine + "[1798336810.1] INFO: [m07-held/tag/0]: [control] Rece# end\n"}, "void"},
		{"relay-1's log not read to its end", bye,
			map[string]string{"relay-1-after.log": offerLine + `failed to read log file "/var/log/pods/x/relay/0.log": input/output error` + "# end\n"}, "void"},
		{"relay-1's log not found", bye, map[string]string{"relay-1-after.log": offerLine + "unable to retrieve container logs for containerd://a1\n# end\n"}, "void"},
		{"no log of relay-1", bye, map[string]string{"relay-1-after.log": ""}, "void"},
		{"no copy of relay-1's log", bye, map[string]string{"relay-1-before.log": ""}, "void"},
		{"no offer", bye, map[string]string{"relay-1-before.log": "x\n", "relay-1-after.log": "x\n# end\n"}, "void"},
		{"no BYE before the kill", bye, map[string]string{"ua-b-before.log": byeB}, "void"},
		{"no 200 to the BYE", bye, map[string]string{"held/ua-b/out/sip.log": byeB + hungB}, "void"},
		{"the BYE answered before the kill", bye, map[string]string{"ua-b-before.log": byeB + hungB + endB}, "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{}
			for name, s := range tc.files {
				if e, ok := tc.edit[name]; ok {
					s = e
				}
				if s != "" {
					files[filepath.Join(dir, name)] = s
				}
			}
			labfake.WriteFiles(t, files)
			if o := heldCall(dir, at, tc.files["relay-1-before.log"] != ""); string(o.Result) != tc.want {
				t.Errorf("heldCall() = %+v, want %s", o, tc.want)
			}
			for mark := range at {
				one := maps.Clone(at)
				delete(one, mark)
				if o := heldCall(dir, one, tc.files["relay-1-before.log"] != ""); o.Result == "holds" {
					t.Errorf("heldCall() without the mark %s = %+v, want no holds", mark, o)
				}
			}
		})
	}
}

// The caller of an ack-* run sends its ACK once Kamailio is Ready again, and
// its BYE after the copy of relay-1's log.
func TestM07HeldACK(t *testing.T) {
	const (
		endA = sentA + "2026-12-27T10:01:08.1Z recv SIP/2.0 200 OK (2 BYE)\n"
		endB = gotB + "2026-12-27T10:01:08Z send SIP/2.0 200 OK (2 BYE)\n"
		// Kamailio's own answer once the callee's did not come.
		timedOut = sentA + "2026-12-27T10:01:38Z recv SIP/2.0 408 Request Timeout (2 BYE)\n"
		answers  = "2026-12-27T10:01:08Z recv BYE sip:ua-a@10.77.0.21 SIP/2.0 (1 BYE)\n" + "2026-12-27T10:01:08Z send SIP/2.0 200 OK (1 BYE)\n"
		again    = "2026-12-27T10:01:16Z send BYE sip:ua-b@10.77.0.22 SIP/2.0 (2 BYE)\n"
	)
	whole := map[string]string{"ua-a-before.log": waitA, "ua-b-before.log": waitB,
		"held/ua-a/out/sip.log": waitA + ackA + endA, "held/ua-b/out/sip.log": waitB + ackB + endB,
		"relay-1-before.log": offerLine, "relay-1-after.log": offerLine + deleteLine + "# end\n"}
	at := map[string]time.Time{"kill": time.Date(2026, 12, 27, 10, 0, 30, 0, time.UTC), "ready": time.Date(2026, 12, 27, 10, 0, 50, 0, time.UTC),
		"logged": time.Date(2026, 12, 27, 10, 2, 10, 0, time.UTC)}
	for _, tc := range []struct {
		name string
		edit map[string]string // "" for a file that is missing
		want string            // of m07-ack-relayed and m07-delete-after
	}{
		{"relayed and deleted", nil, "holds holds"},
		{"no ACK at the callee", map[string]string{"held/ua-b/out/sip.log": waitB + endB}, "fail holds"},
		{"no ACK at the callee, relay-1's log missing", map[string]string{"held/ua-b/out/sip.log": waitB + endB, "relay-1-after.log": ""}, "fail void"},
		{"no ACK in the callee's cut log", map[string]string{"held/ua-b/out/sip.log": waitB + endB + "2026"}, "void void"},
		{"no ACK and the callee's log ends early", map[string]string{"held/ua-b/out/sip.log": waitB}, "void holds"},
		{"no delete", map[string]string{"relay-1-after.log": offerLine + "# end\n"}, "holds fail"},
		{"no delete, the callee's log missing", map[string]string{"relay-1-after.log": offerLine + "# end\n", "held/ua-b/out/sip.log": ""}, "void fail"},
		{"a delete before the BYE", map[string]string{"relay-1-before.log": offerLine + deleteLine, "relay-1-after.log": offerLine + deleteLine + deleteLine + "# end\n"}, "holds fail"},
		{"a delete before the BYE, the later log missing", map[string]string{"relay-1-before.log": offerLine + deleteLine, "relay-1-after.log": ""}, "holds fail"},
		{"relay-1's log cut", map[string]string{"relay-1-after.log": offerLine}, "holds void"},
		{"no BYE", map[string]string{"held/ua-a/out/sip.log": waitA + ackA, "relay-1-after.log": offerLine + "# end\n"}, "holds void"},
		{"a 100 before the 200 to the BYE", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + strings.Replace(endA, sentA, sentA+"2026-12-27T10:01:08.05Z recv SIP/2.0 100 trying (2 BYE)\n", 1)}, "holds holds"},
		{"the BYE lost", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again, "held/ua-b/out/sip.log": waitB + ackB + quitB}, "holds fail"},
		{"the BYE lost, relay-1's log missing", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again,
			"held/ua-b/out/sip.log": waitB + ackB, "relay-1-after.log": ""}, "holds fail"},
		{"the BYE refused, the callee's log missing", map[string]string{"held/ua-b/out/sip.log": "",
			"held/ua-a/out/sip.log": waitA + ackA + strings.Replace(endA, "200 OK", "503 Not Ready", 1)}, "void fail"},
		{"the 200 to the BYE lost", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again}, "holds fail"},
		{"the 200 to the BYE lost, the callee's log cut after it", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again, "held/ua-b/out/sip.log": waitB + ackB + endB + "2026"}, "void fail"},
		{"the BYE lost and a 408", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + timedOut, "held/ua-b/out/sip.log": waitB + ackB + quitB}, "holds fail"},
		{"the BYE not answered and a 408", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + timedOut, "held/ua-b/out/sip.log": waitB + ackB + gotB}, "holds void"},
		{"a 408, the callee's log missing", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + timedOut, "held/ua-b/out/sip.log": ""}, "void void"},
		{"the BYE lost and a 408, the caller's log cut after it", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + timedOut + "2026", "held/ua-b/out/sip.log": waitB + ackB + quitB}, "void fail"},
		{"the BYE lost, the caller's log cut", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again + "2026", "held/ua-b/out/sip.log": waitB + ackB + quitB}, "void void"},
		{"the caller only answers a BYE", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + answers + strings.ReplaceAll(answers, "10:01:08", "10:01:16")}, "holds void"},
		{"the BYE not answered", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again, "held/ua-b/out/sip.log": waitB + ackB + gotB}, "holds void"},
		{"the BYE not answered and no delete", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again, "held/ua-b/out/sip.log": waitB + ackB + gotB,
			"relay-1-after.log": offerLine + "# end\n"}, "holds fail"},
		{"the BYE lost, the callee's log cut", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA + again, "held/ua-b/out/sip.log": waitB + ackB + "2026"}, "void void"},
		{"no 200 to the BYE, the caller's log ends early", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + sentA}, "holds void"},
		{"the BYE after the copy of relay-1's log", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + strings.ReplaceAll(endA, "10:01:08", "10:02:11"),
			"relay-1-after.log": offerLine + "# end\n"}, "holds void"},
		{"no delete by 20 s after the BYE", map[string]string{"held/ua-a/out/sip.log": waitA + ackA + strings.ReplaceAll(endA, "10:01:08", "10:01:50"),
			"relay-1-after.log": offerLine + "# end\n"}, "holds void"},
		{"no ACK sent", map[string]string{"held/ua-a/out/sip.log": waitA + endA, "held/ua-b/out/sip.log": waitB + endB}, "void void"},
		{"the ACK later than Kamailio waits", map[string]string{"held/ua-a/out/sip.log": waitA + strings.Replace(ackA, "10:00:58", "10:01:02", 1) + endA,
			"held/ua-b/out/sip.log": waitB + endB}, "void void"},
		{"the ACK before Kamailio was Ready", map[string]string{"held/ua-a/out/sip.log": waitA + strings.Replace(ackA, "10:00:58", "10:00:40", 1) + endA}, "void void"},
		{"the ACK before the kill", map[string]string{"ua-a-before.log": waitA + strings.Replace(ackA, "10:00:58", "10:00:02", 1),
			"held/ua-a/out/sip.log": waitA + strings.Replace(ackA, "10:00:58", "10:00:02", 1) + ackA + endA}, "void void"},
		{"the ACK at the callee before the kill", map[string]string{"ua-b-before.log": waitB + ackB}, "void void"},
		{"no 200 before the kill", map[string]string{"ua-a-before.log": ringA}, "void void"},
		{"no copy of the caller's log", map[string]string{"ua-a-before.log": ""}, "void void"},
	} {
		dir := t.TempDir()
		files := map[string]string{}
		for name, s := range whole {
			if e, ok := tc.edit[name]; ok {
				s = e
			}
			if s != "" {
				files[filepath.Join(dir, name)] = s
			}
		}
		labfake.WriteFiles(t, files)
		results := func(at map[string]time.Time) string {
			var got []string
			for _, o := range heldACK(dir, at) {
				got = append(got, string(o.Result))
			}
			return strings.Join(got, " ")
		}
		if got := results(at); got != tc.want {
			t.Errorf("%s: heldACK() = %s, want %s\n%+v", tc.name, got, tc.want, heldACK(dir, at))
		}
		for mark := range at {
			one := maps.Clone(at)
			delete(one, mark)
			if got := results(one); mark != "logged" && got != "void void" || strings.HasSuffix(got, "holds") {
				t.Errorf("%s, without the mark %s: heldACK() = %s, want m07-delete-after not to hold, and void void without the others", tc.name, mark, got)
			}
		}
	}
}

// m07lab.sh kills Kamailio's oldest process on the VM of its node with the
// variant's signal once each relay carries its call, and lists the dialogs
// before the kill and after the Pod is Ready again. On the fake lab,
// Kamailio runs on cp, and its Pod has restarted once after the kill, or
// is not Ready again. SIPp's first completed call is timed, also when its
// UAS had ended, and the oracle call placed last. The api-* variant stops
// the API server before the kill and starts it once SIPp's calls were
// refused, without a read of it in between. The call of a ringing-* or
// bye-* variant waits for its callee's 200 from before the kill until
// Ready, and that of an ack-* variant for its caller's ACK. The api-observed
// cases and those of new-* set M07_OBSERVE_API=1, which restarts kube-proxy
// and adds files only in a check of api-sigkill and changes no observation,
// also when its reads fail.
func TestM07Lab(t *testing.T) {
	first, last := t.TempDir(), t.TempDir()
	// The oracle call comes after Ready.
	run, verdict := okCallAt(t, time.Now().Add(time.Hour).UTC().Truncate(time.Second))
	labfake.WriteFiles(t, map[string]string{filepath.Join(first, "lab", "second-call.json"): `{"toTag": "t"}`,
		filepath.Join(first, "call.json"): `{"caller": "ua-a", "callee": "ua-b", "duration": "3m0s"}`,
		filepath.Join(last, "run.json"):   m07Judged(t, run, "holds"), filepath.Join(last, "lab", "verdict.json"): string(verdict),
		filepath.Join(last, "topology.json"): stubCall(t, g0a.Check{Name: "ng delete"})})
	writeTwoCalls(t, first, 0, [2]int64{4e9, 4e9}, nil)
	for _, tc := range []struct{ name, variant, call, ready, want string }{
		{"sigterm", "sigterm", "", "True", "holds holds holds holds holds holds holds holds holds"},
		{"sigkill", "sigkill", "", "True", "holds holds holds holds holds holds holds holds holds"},
		{"uas-ended", "sigkill", "", "True", "holds holds holds holds holds holds holds holds holds"},
		{"never-ready", "sigkill", "", "False", "holds fail holds holds void void void holds void"},
		{"still-there", "sigterm", "", "False", "holds fail holds holds void void void void void"},
		{"new-sigkill", "sigkill", "new", "True", "holds holds holds holds holds"},
		{"sipp-ended", "sigkill", "new", "True", "holds holds holds holds holds"},
		{"start-failed-ended", "sigkill", "new", "True", "holds holds holds holds holds"},
		{"sipp-not-started", "sigkill", "new", "True", "holds holds holds void holds"},
		{"new-still-there", "sigterm", "new", "True", "holds holds holds void holds"},
		{"new-never-ready", "sigkill", "new", "False", "holds fail void holds void"},
		{"api-sigkill", "sigkill", "api", "True", "holds holds holds holds holds holds"},
		{"api-observed", "sigkill", "api", "True", "holds holds holds holds holds holds"},
		{"api-observed-unread", "sigkill", "api", "True", "holds holds holds holds holds holds"},
		{"api-observed-formal", "sigkill", "api", "True", "holds holds holds holds holds holds"},
		{"api-still-there", "sigkill", "api", "True", "holds holds holds void void holds"},
		{"ringing-sigterm", "sigterm", "ringing", "True", "holds holds holds holds holds holds"},
		{"ringing-never-ready", "sigterm", "ringing", "False", "holds fail void void holds void"},
		{"bye-sigkill", "sigkill", "bye", "True", "holds holds holds holds holds holds"},
		{"ack-sigterm", "sigterm", "ack", "True", "holds holds holds holds holds holds holds"},
		{"ack-bye-lost", "sigterm", "ack", "True", "holds holds holds holds fail holds holds"},
		{"ack-never-ready", "sigkill", "ack", "False", "holds fail void void void holds void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := t.TempDir()
			out := filepath.Join(t.TempDir(), tc.variant)
			if tc.call != "" {
				out = filepath.Join(t.TempDir(), tc.call+"-"+tc.variant)
			}
			if err := os.Mkdir(out, 0o755); err != nil {
				t.Fatal(err)
			}
			// Kamailio's dialogs before the kill and after it.
			dlg := m07Dialog("m07-held", "1001:u1:e1:")
			unacked := strings.Replace(dlg, "state: 4", "state: 3", 1)
			listed := map[string][2]string{"ringing": {strings.Replace(dlg, "state: 4", "state: 2", 1)}, "bye": {dlg, dlg}, "ack": {unacked, unacked}}[tc.call]
			if tc.call == "" {
				listed[0] = m07Dialog("c1", "1001:u1:e1:") + m07Dialog("c2", "1002:u2:e2:")
				listed[1] = listed[0]
			}
			for i, l := range listed {
				listed[i] = strings.ReplaceAll(l, "\n", `\n`)
			}
			env, calls := labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"pod relay-2 -o jsonpath"*) echo claim-2 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"resourceclaim -o json claim-2"*) echo '{"metadata": {"uid": "u2"}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true}, "status": {"readBack": "Matched"}},
  {"spec": {"claimUID": "u2", "candidate": true}, "status": {"readBack": "Matched"}}]}' ;;
*"get controlterm"*)
  i=1; [ ! -e `+fake+`/killed ] || i=2
  # The driver ends the reads of /readyz with the run, so this waits for three.
  case `+tc.name+`$i in api-observed2 | api-observed-unread2)
    for n in $(seq 600); do [ "$(wc -l <`+out+`/readyz.tsv)" -lt 3 ] || break; sleep 0.05; done ;;
  esac
  echo '{"status": {"admission": "Open", "fenceAck": {"incarnation": "i'$i'"}}}' ;;
*"logs -n kube-system -l "*" --timestamps --tail=-1") echo "a line"; [ `+tc.name+` != api-observed-unread ] || exit 1 ;;
*"logs -n voip-ns2 relay-2 -c relay"*) for i in 1 2 3 4; do echo "Confirmed peer address"; done ;;
*"logs -n voip-ns1 relay-1 -c relay"*)
  # No delete follows a lost BYE, so the log waits for the BYE itself.
  if [ `+tc.name+` = ack-bye-lost ] && [ -e `+out+`/held/triggers/bye ]; then
    until grep -q "send BYE" `+fake+`/ua-a.log; do sleep 0.05; done
  fi
  printf "%s" "`+offerLine+`"
  for i in 1 2 3 4; do echo "Confirmed peer address"; done
  [ ! -e `+fake+`/deleted ] || printf "%s" "`+deleteLine+`" ;;
*"get pods -n kamailio"*)
  if [ -e `+fake+`/killed ]; then echo '`+m07Pods("p1", tc.ready, 1)+`'; else echo '`+m07Pods("p1", "True", 0)+`'; fi ;;
*"kamcmd dlg.list"*)
  # The first listing after the kill fails, with kamcmd's exit status 0.
  if [ -e `+fake+`/killed ] && [ ! -e `+fake+`/tried ]; then touch `+fake+`/tried; echo "error: 500 - fake"; exit; fi
  if [ -e `+fake+`/killed ]; then printf '`+listed[1]+`'; elif [ -e `+out+`/held/triggers/bye ]; then echo "state: 5"; else printf '`+listed[0]+`'; fi ;;
*"get nodes -o jsonpath"*) printf "cp 10.78.0.10\nworker-a 10.78.0.11\n" ;;
*"get node"*) echo 10.78.0.10 ;;
*) echo '{}' ;;
esac
`)
			status := "0"
			stays := strings.HasSuffix(tc.name, "still-there")
			if stays {
				status = "1" // Kamailio's process did not end in time
			}
			sippDone := "podman kill --signal USR1"
			if stays {
				sippDone = "sudo sh -s"
			}
			bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
			state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + calls + `
case "$1" in
*https://10.96.0.1/readyz)
  [ ` + tc.name + ` != api-observed-unread ] || exit 255
  if [ -e ` + fake + `/killed ] && [ ! -e ` + fake + `/refused ]; then touch ` + fake + `/refused; printf 000; exit 7; fi
  printf 200 ;;
"sudo timeout "*)
  [ ` + tc.name + ` != api-observed-unread ] || exit 255
  PATH=` + fake + `/vm:$PATH
  exec ${1#sudo } ;;
*"sudo sh -s"*) cat >/dev/null; touch ` + fake + `/killed; exit ` + status + ` ;;
*"podman load"*) echo aa11 ;;
*"--name dravoip-load-uac-new"*) case ` + tc.name + ` in start-failed-ended | sipp-not-started) exit 125 ;; esac ;;
*"--signal USR1"*) case ` + tc.name + ` in sipp-ended | sipp-not-started) exit 125 ;; esac ;;
*State.Running*) [ ` + tc.name + ` = uas-ended ] || echo true ;;
*"cat /var/lib/dravoip/runs/r1/"*) f=${1#*/r1/}; cat ` + fake + `/$(dirname "$(dirname "$f")").log ;;
*uac-new.err*) for i in $(seq 50); do printf "d\tt\t%s.5: Aborting call on unexpected message for Call-Id 'x': while expecting '100' (index 1), received 'SIP/2.0 503 Not Ready\n" "$(($(date +%s) + 1))"; done ;;
*new.csv*) [ ` + tc.name + ` != sipp-not-started ] || exit 1
  printf 'CurrentTime;TotalCallCreated;SuccessfulCall(C)\nd\tt\t%s;1;0\nd\tt\t%s;5;2\nd\tt\t9;9;3\n' "$(date +%s)" "$(($(date +%s) + 100))" ;;
esac
`,
				// The commands on the VMs; the reads on a node run there as they are.
				filepath.Join(fake, "vm", "iptables-save"): "#!/bin/sh\nprintf '%s\\n' '-A KUBE-SERVICES -m comment --comment \"default/kubernetes:https cluster IP\"' '-A KUBE-SEP -m comment --comment \"default/kubernetes:https\"' '-A OTHER'\n",
				filepath.Join(fake, "vm", "curl"):          "#!/bin/sh\necho 'rest_client_requests_total{code=\"200\"} 4'\necho 'process_open_fds 9'\n",
				filepath.Join(fake, "vm", "kubectl"):       "#!/bin/sh\necho refused >&2\nexit 1\n",
				filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + "\n" +
					"for x; do [ \"$last\" != -oracle ] || echo \"oracle $(sha256sum \"$x\")\" >>" + calls + "; last=$x; done\n[ \"$1\" = lab ] || exit 0\n" +
					"r=" + last + "\ncase \"$*\" in *crosstalk*) r=" + first + " ;; esac\n" +
					"while [ $# -gt 1 ]; do [ \"$1\" = -out ] && o=$2; shift; done\ncp -r \"$r\" \"$o\"\n" +
					"[ \"$r\" = " + last + " ] || { for i in $(seq 300); do ! grep -q \"" + sippDone + "\" " + calls + " || break; sleep 0.1; done; sleep 1; echo \"the two calls ended\" >>" + calls + "; }\n",
				// The UAs log what they do at each trigger, and sipcase copies that once stopped.
				filepath.Join(stage, "bin", "sipcase"): `#!/bin/sh
for x; do [ "$last" = -out ] && out=$x; last=$x; done
now() { printf "%s" "$1" | sed "s/^[^ ]*/$(date -u -d "${2:-now}" +%FT%T.%NZ)/"; }
copy() { for u in ua-a ua-b; do mkdir -p "$out/$u/out"; cp ` + fake + `/$u.log "$out/$u/out/sip.log"; done; }
trap 'now "` + stopA + `" "+10 sec" >>` + fake + `/ua-a.log; [ ` + tc.name + ` != ack-bye-lost ] || { now "` + quitB + `" >>` + fake + `/ua-b.log; touch ` + fake + `/deleted; }; copy; exit 1' TERM
mkdir -p "$out/triggers"
until_trigger() { until [ -e "$out/triggers/$1" ]; do sleep 0.05; done; }
echo "sipcase $*" >>` + calls + `
if grep -q '"ack"' "$out/../ua-a.json"; then
  now "` + ringA + `" >` + fake + `/ua-a.log; now "` + ringB + `" >` + fake + `/ua-b.log
  echo r1 >"$out/run-id"
  # The driver's first copy of the logs has no 200.
  until grep -q "runs/r1/ua-b" ` + calls + `; do sleep 0.05; done
  now "` + strings.TrimPrefix(waitA, ringA) + `" >>` + fake + `/ua-a.log; now "` + strings.TrimPrefix(waitB, ringB) + `" >>` + fake + `/ua-b.log
  until_trigger release
  now "` + ackA + `" >>` + fake + `/ua-a.log; now "` + ackB + `" >>` + fake + `/ua-b.log
  echo "released" >>` + calls + `
  until_trigger bye
  now "` + sentA + `" >>` + fake + `/ua-a.log
  if [ ` + tc.name + ` != ack-bye-lost ]; then
    now "` + strings.Replace(endB, "send", "recv", 1) + `" >>` + fake + `/ua-a.log; now "` + gotB + endB + `" >>` + fake + `/ua-b.log
    touch ` + fake + `/deleted
    copy
    exit
  fi
  while :; do sleep 0.05; done
elif grep -q answerbye "$out/../ua-b.json"; then
  printf "%s" "` + byeA + `" >` + fake + `/ua-a.log; printf "%s" "` + byeB + `" >` + fake + `/ua-b.log
  echo r1 >"$out/run-id"
  until_trigger bye
  printf "%s" "` + hungA + `" >>` + fake + `/ua-a.log; printf "%s" "` + hungB + `" >>` + fake + `/ua-b.log
  touch ` + fake + `/deleted
  ok="` + endB + `"
else
  printf "%s" "` + ringA + `" >` + fake + `/ua-a.log; printf "%s" "` + ringB + `" >` + fake + `/ua-b.log
  echo r1 >"$out/run-id"
  ok="` + okB + `"
fi
until_trigger release
now "$ok" >>` + fake + `/ua-b.log
echo "released" >>` + calls + `
while :; do sleep 0.05; done
`,
				// The driver's wait of 10 s ends here once the UA sent what it held.
				filepath.Join(bin, "sleep"):                          "#!/bin/sh\n[ \"$1\" = 10 ] || exec /bin/sleep \"$1\"\nuntil grep -q released " + calls + "; do /bin/sleep 0.05; done\n",
				filepath.Join(stage, "sipp", "sipp.json"):            `{"image": "localhost/dra-voip/sipp:v1", "imageID": "aa11"}`,
				filepath.Join(state, "builds", "b1", "needs-revert"): `{"runID": "g3-m07"}`,
			})
			cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "m07lab.sh"), out)
			cmd.Env = append(append(os.Environ(), env...), "M07_VARIANT="+tc.variant, "M07_CALL="+tc.call, "M07_READY_WITHIN=1")
			if strings.HasPrefix(tc.name, "api-observed") || tc.call == "new" {
				cmd.Env = append(cmd.Env, "M07_OBSERVE_API=1")
			}
			if tc.name == "api-observed-formal" {
				cmd.Env = append(cmd.Env, "G3_PURPOSE=formal")
			}
			if tc.name == "ack-bye-lost" {
				cmd.Env = append(cmd.Env, "M07_DELETE_WITHIN=1") // no delete comes
			}
			b, err := cmd.CombinedOutput()
			c, _ := os.ReadFile(calls)
			held := slices.Contains([]string{"ringing", "bye", "ack"}, tc.call)
			// g0run runs beside the driver, so its line may come later.
			want := []string{"create -f -", "get pods -n kamailio", "kamcmd dlg.list", "ssh dravoip@10.78.0.10 sudo sh -s " + strings.ToUpper(strings.TrimPrefix(tc.variant, "sig"))}
			if tc.call == "" {
				want = slices.Insert(want, 1, "create -f -", "logs -n voip-ns1 relay-1 -c relay", "logs -n voip-ns2 relay-2 -c relay")
			} else if held {
				want = slices.Insert(want, 1, "sipcase lab")
				if tc.call == "bye" {
					want[2], want[3] = want[3], want[2] // listed before the BYE
				}
			}
			if !stays {
				want = append(want, "ssh dravoip@10.78.0.21 sudo podman run -d --name dravoip-load-uac-new")
				if !strings.Contains(string(c), " -r 2 -rp 1000 ") {
					t.Errorf("SIPp does not place 2 calls a second, which relay-1's ports allow:\n%s", c)
				}
			}
			want = append(want, "get pods -n kamailio")
			if tc.ready == "True" {
				want = append(want, "kamcmd dlg.list")
			}
			if !stays {
				want = append(want, sippDone)
			}
			after := "call"
			if tc.call == "" {
				after = "after"
				want = append(want, "the two calls ended", "g0run judge -dir "+out+"/call -oracle ")
			}
			if tc.ready == "True" {
				want = append(want, "get controlterm", "g0run lab variant -case M01 -purpose check", "g0run judge -dir "+out+"/"+after+" -oracle ")
			}
			if tc.call == "api" {
				_, down, _ := strings.Cut(string(c), "g0run apiserver stop -state "+state+" -lock-fd 3\n")
				down, _, started := strings.Cut(down, "g0run apiserver start -state "+state+" -lock-fd 3\n")
				if !started || !strings.Contains(down, "sudo sh -s KILL") || strings.Contains(down, "uac-new") == stays || strings.Contains(down, "kubectl") {
					t.Errorf("between the API server's stop and start (%t):\n%s\nwant the kill and SIPp's calls, without kubectl", started, down)
				}
			}
			if got, want := strings.Contains(string(c), `daemonset kube-proxy --type=json -p [{"op": "add", "path": "/spec/template/spec/containers/0/command/-", "value": "--v=4"}]`), strings.HasPrefix(tc.name, "api-observed") && tc.name != "api-observed-formal"; got != want {
				t.Errorf("kube-proxy got --v=4: %t, want %t", got, want)
			}
			for l := range strings.Lines(string(c)) {
				h, ok := strings.CutPrefix(l, "oracle ")
				if sum, _, _ := strings.Cut(h, " "); ok && oracle.Approved[sum] == "" {
					t.Errorf("g0run got an oracle that is not approved: %q", h)
				}
			}
			// two is the run of two calls at the kill, last the oracle call after it.
			two := regexp.MustCompile("g0run lab variant -case crosstalk -variant different-relay -purpose check .* -duration 120s\n").Match(c)
			last := regexp.MustCompile("g0run lab variant -case M01 -purpose check .* -out " + out + "/" + after + " .* -duration 20s\n").Match(c)
			if err != nil || !labfake.InOrder(string(c), want) || two != (tc.call == "") || last != (tc.ready == "True") || stays && strings.Contains(string(c), "uac-new") {
				t.Errorf("m07lab.sh: %v\n%s\ncalls:\n%s\nwant %q in order, two calls at the kill %t and an oracle call after it %t", err, b, c, want, tc.call == "", tc.ready == "True")
			}
			wantM07(t, out, tc.want)
			wantObserved(t, out, tc.name)
			if _, err := os.Stat(filepath.Join(out, "held", "triggers", "release")); (err == nil) != (held && tc.ready == "True") {
				t.Errorf("the trigger release: %v", err)
			}
			if b, _ := os.ReadFile(filepath.Join(out, "relay-1-after.log")); bytes.Contains(b, []byte("'delete'")) != (tc.name == "ack-sigterm" || tc.call == "bye") {
				t.Errorf("relay-1-after.log is %q; want a delete only of the caller's BYE", b)
			}
			scripts, _ := filepath.Glob(filepath.Join(out, "ua-*.json"))
			if (len(scripts) > 0) != held {
				t.Errorf("m07lab.sh wrote the scripts %q", scripts)
			}
			for _, script := range scripts {
				b, _ := os.ReadFile(script)
				if _, err := sipua.ReadScript(bytes.NewReader(b)); err != nil {
					t.Errorf("%s: %v\n%s", script, err, b)
				}
			}
			var timed struct {
				SecondsFromKill float64
				Ended           bool
			}
			if tc.ready == "True" && !stays && tc.name != "sipp-not-started" {
				if err := readJSON(filepath.Join(out, "new-call.json"), &timed); err != nil || timed.SecondsFromKill < 90 || timed.SecondsFromKill > 200 || timed.Ended != strings.HasSuffix(tc.name, "-ended") {
					t.Errorf("new-call.json has %+v (%v), want about 100 s from the kill, and ended as in the case", timed, err)
				}
			}
		})
	}
}

// wantObserved checks what the api-observed cases of TestM07Lab leave in out,
// and that no other case has any of it.
func wantObserved(t *testing.T, out, name string) {
	t.Helper()
	// Each read has its start and end before this.
	reads, logs := "", ""
	switch name {
	case "api-observed":
		reads, logs = `(\S+\t){2}0\t200\n(\S+\t){2}7\t000\n(\S+\t){2}0\t200\n`, "a line\n# end\n"
	case "api-observed-unread":
		reads, logs = `((\S+\t){2}255\t\n){3,}`, "a line\n"
	}
	b, _ := os.ReadFile(filepath.Join(out, "readyz.tsv"))
	if !regexp.MustCompile("^" + reads + "$").Match(b) {
		t.Errorf("readyz.tsv is %q, want %s", b, reads)
	}
	for _, f := range []string{"kube-apiserver.log", "kube-proxy.log"} {
		if b, _ := os.ReadFile(filepath.Join(out, f)); string(b) != logs {
			t.Errorf("%s is %q, want %q", f, b, logs)
		}
	}
	rows := map[string]string{
		"rules":    `0\t-A KUBE-SERVICES .* \| -A KUBE-SEP .*:https"`,
		"requests": `0\trest_client_requests_total\{code="200"\} 4`,
		"slice":    `1\trefused`,
	}
	for _, n := range []string{"cp", "worker-a"} {
		b, err := os.ReadFile(filepath.Join(out, "service-"+n+".tsv"))
		if (err == nil) != (reads != "") || strings.HasSuffix(string(b), "# end\n") != (name == "api-observed") {
			t.Errorf("service-%s.tsv is %q (%v), want it in a check that observes, whole when it was read", n, b, err)
		}
		for kind, row := range rows {
			want := name == "api-observed" && (kind != "slice" || n == "cp")
			if regexp.MustCompile(`(?m)^(\d+\.\d+\t){2}`+kind+`\t`+row+`$`).Match(b) != want {
				t.Errorf("service-%s.tsv is %q, want %s %t", n, b, kind, want)
			}
		}
	}
}
