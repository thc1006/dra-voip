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

package m04

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/wav"
)

const (
	kamailioPod = `{"metadata": {"name": "kamailio-1", "uid": "u1"}, "spec": {"containers": [{"name": "executor", "image": "localhost/dra-voip/voip-kamailio-executor:1"}]},
		"status": {"containerStatuses": [{"name": "executor", "containerID": "containerd://c1", "imageID": "sha256:7777777777777777777777777777777777777777777777777777777777777777"}]}}`
	formalRun   = `{"purpose": "formal"}`
	oracleCheck = `{"purpose": "check", "oracle": true}`
	checkRun    = `{"purpose": "check"}`

	kamailioLog = "summary/kamailio-kamailio.log"
	guardLines  = "1(7) WARNING: <script>: G2-SHARED-ADDRESS src=udp:10.77.0.23:5060 ci=c1\n1(7) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n"
)

// oracleRun is fullRun with run.json's content run and the files of the G2
// record.
func oracleRun(t *testing.T, run string) string {
	dir := fullRun(t)
	write(t, dir, map[string]string{"run.json": run, "kamailio-pod-at-call.json": kamailioPod, "ua.list": "1 10.77.0.21 32 5060\n",
		kamailioLog: "1(7) NOTICE: <script>: G2-READY\n", "call-a.exit": "0\n", "call-n1.exit": "0\n"})
	return dir
}

// guarded adds a guard line and a 403 reply to Kamailio's log.
func guarded(t *testing.T, dir string) {
	edit(t, dir, kamailioLog, func(s string) string { return s + guardLines })
}

func TestJudgeOracle(t *testing.T) {
	why := []runjson.Reason{"content/tone: silence"}
	call := func(purpose runjson.Purpose, v runjson.VerdictValue) runjson.Run {
		return runjson.Run{Purpose: purpose, Verdict: &runjson.Verdict{Value: v, Reasons: why}}
	}
	formal := call("formal", "PASS")
	for _, tc := range []struct {
		name   string
		run    string // run.json
		a, n1  runjson.Run
		err    error // of judging N1
		change func(t *testing.T, dir string)
		result Result
		reason string // what the first reason starts with
		more   bool   // other reasons follow
	}{
		{name: "passes", run: formalRun, a: formal, n1: formal, result: Pass},
		{name: "a check passes", run: oracleCheck, a: call("check", "PASS"), n1: call("check", "PASS"), result: Pass},
		{name: "N1 of a check fails", run: oracleCheck, a: call("check", "PASS"), n1: call("check", "FAIL"), result: Fail, reason: "m04-oracle call-n1: failed: "},
		{name: "A fails", run: formalRun, a: call("formal", "FAIL"), n1: formal, result: Fail, reason: "m04-oracle call-a: failed: "},
		{name: "N1 fails", run: formalRun, a: formal, n1: call("formal", "FAIL"), result: Fail, reason: "m04-oracle call-n1: failed: "},
		{name: "N1 invalid", run: formalRun, a: formal, n1: call("formal", "INVALID"), result: Invalid, reason: "m04-oracle call-n1: INVALID: "},
		{name: "N1 a check", run: formalRun, a: formal, n1: call("check", "PASS"), result: Invalid, reason: "m04-oracle call-n1: a check run, want formal"},
		{name: "N1 not started", run: formalRun, a: formal, n1: runjson.Run{Purpose: "formal", NotStarted: why}, result: Invalid, reason: "m04-oracle call-n1: not started: "},
		{name: "N1 not judged", run: formalRun, a: formal, n1: formal, err: errors.New("no capture"), result: Invalid, reason: "m04-oracle call-n1: not judged: no capture"},
		{name: "N1 fails without a snapshot", run: formalRun, a: formal, n1: call("formal", "FAIL"), err: errors.New("no call-n1-controlterms.json"),
			result: Fail, reason: "m04-oracle call-n1: failed: "},
		{name: "N1 fails as a check, not judged", run: formalRun, a: formal, n1: call("check", "FAIL"), err: errors.New("no capture"),
			result: Invalid, reason: "m04-oracle call-n1: not judged: no capture"},
		{name: "N1 of a check run failed before, not judged now", run: oracleCheck, a: call("check", "PASS"), n1: call("check", "FAIL"), err: errors.New("no capture"),
			result: Invalid, reason: "m04-oracle call-n1: not judged: no capture"},
		{name: "N1 has no verdict and was not judged", run: formalRun, a: formal, n1: runjson.Run{Purpose: "formal"}, err: errors.New("no capture"),
			result: Invalid, reason: "m04-oracle call-n1: not judged: no capture"},
		{name: "A fails and its caller log is cut", run: formalRun, a: call("formal", "FAIL"), n1: formal, change: cutBYE, result: Fail, reason: "m04-oracle call-a: failed: ", more: true},
		{name: "A fails and ended early", run: formalRun, a: call("formal", "FAIL"), n1: formal, change: hungUp, result: Invalid, reason: "m04-precondition: "},
		{name: "A fails and block 2 is not known", run: formalRun, a: call("formal", "FAIL"), n1: formal, change: func(t *testing.T, dir string) {
			remove(t, dir, "after/endpointownerships.json")
		}, result: Invalid, reason: "m04-witness: ", more: true},
		{name: "N1 fails and A ended early", run: formalRun, a: formal, n1: call("formal", "FAIL"), change: hungUp, result: Fail, reason: "m04-oracle call-n1: failed: ", more: true},
		{name: "guard lines", run: formalRun, a: formal, n1: formal, change: guarded, result: Fail, reason: "m04-guards: the log has 1 G2-SHARED-ADDRESS lines\nthe log has 1 G2-FORBIDDEN lines"},
		{name: "guard lines before a restart", run: formalRun, a: formal, n1: formal, change: func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "previous"), 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, dir, map[string]string{"previous/kamailio-kamailio-1-kamailio-1.log": guardLines})
		}, result: Fail, reason: "m04-guards: "},
		{name: "guard lines and A's caller log is cut", run: formalRun, a: formal, n1: formal, change: func(t *testing.T, dir string) {
			guarded(t, dir)
			cutBYE(t, dir)
		}, result: Fail, reason: "m04-guards: ", more: true},
		{name: "guard lines and no relay-3", run: formalRun, a: formal, n1: formal, change: func(t *testing.T, dir string) {
			guarded(t, dir)
			remove(t, dir, "relayepoch-3.json")
		}, result: Fail, reason: "m04-guards: ", more: true},
		{name: "counts stop in the step", run: formalRun, a: formal, n1: formal, change: func(t *testing.T, dir string) {
			edit(t, dir, "counts.txt", func(s string) string { return s[:strings.Index(s, "179779496")] })
		}, result: Invalid, reason: "m04-media: "},
		{name: "no Kamailio Pod", run: formalRun, a: formal, n1: formal, change: func(t *testing.T, dir string) {
			remove(t, dir, "kamailio-pod-at-call.json")
		}, result: Invalid, reason: "m04-g2-record: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := judgeCall
			t.Cleanup(func() { judgeCall = old })
			judgeCall = func(_, name string, rec *runjson.G2) (runjson.Run, error) {
				if rec == nil && tc.reason != "m04-g2-record: " {
					t.Errorf("%s is judged without the G2 record", name)
				}
				if name == "call-a" {
					return tc.a, nil
				}
				return tc.n1, tc.err
			}
			dir := oracleRun(t, tc.run)
			if tc.change != nil {
				tc.change(t, dir)
			}
			result, reasons := Judge(dir)
			if result != tc.result || tc.reason == "" && len(reasons) > 0 || tc.reason != "" && (len(reasons) == 0 || !strings.HasPrefix(reasons[0], tc.reason) || len(reasons) > 1 != tc.more) {
				t.Errorf("Judge() = %s, %q; want %s for %q", result, reasons, tc.result, tc.reason)
			}
		})
	}
}

// silence silences 400 ms of ua-b's recording of call A.
func silence(t *testing.T, dir string) {
	file := filepath.Join(dir, "call-a", CallA.Callee, "out", filepath.Base(g0a.RecFile))
	info, s, err := wav.Read(file)
	if err != nil {
		t.Fatal(err)
	}
	clear(s[480000:483200])
	if err := wav.Write(file, info.SampleRate, s); err != nil {
		t.Fatal(err)
	}
}

// Without its run.json a lab run is void, also when its calls were not heard.
func TestJudgeLostPurpose(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"call-a.exit", "call-a.log"} {
		dir := oracleRun(t, formalRun)
		remove(t, dir, "run.json")
		write(t, dir, map[string]string{file: "0\n"})
		silence(t, dir)
		record(t, filepath.Join(dir, "call-n1"), g0a.Call{Caller: CallN.Caller, Callee: CallN.Caller, Duration: CallN.Duration})
		if result, reasons := Judge(dir); result != Invalid || !strings.HasPrefix(reasons[0], "m04-purpose: ") {
			t.Errorf("Judge() with %s and no run.json = %s, %q; want INVALID for m04-purpose", file, result, reasons)
		}
	}
}

func remove(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// What a recording lacks fails or voids a run only when the oracle does not
// judge its call.
func TestJudgeRecordings(t *testing.T) {
	old := judgeCall
	t.Cleanup(func() { judgeCall = old })
	judgeCall = func(string, string, *runjson.G2) (runjson.Run, error) {
		return runjson.Run{Purpose: "formal", Verdict: &runjson.Verdict{Value: "PASS"}}, nil
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir string)
		want   Result // without the oracle
	}{
		{"A heard beside its own tone", leaked("call-a", CallA.Callee, g0a.ToneAmplitude/50), Invalid},
		{"A silent for 400 ms", silence, Fail},
		{"N1 not heard", func(t *testing.T, dir string) {
			record(t, filepath.Join(dir, "call-n1"), g0a.Call{Caller: CallN.Caller, Callee: CallN.Caller, Duration: CallN.Duration})
		}, Fail},
	} {
		for run, want := range map[string]Result{formalRun: Pass, checkRun: tc.want} {
			dir := oracleRun(t, run)
			tc.change(t, dir)
			if result, reasons := Judge(dir); result != want {
				t.Errorf("%s: Judge() with run.json %s = %s, %q; want %s", tc.name, run, result, reasons, want)
			}
		}
	}
}
