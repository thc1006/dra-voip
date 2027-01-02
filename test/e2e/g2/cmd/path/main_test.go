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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// notStarted copies testdata/notstarted, a formal run that did not start,
// since judging it writes M02's run beside it.
func notStarted(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/notstarted")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRun(t *testing.T) {
	noCase := t.TempDir()
	if err := os.WriteFile(filepath.Join(noCase, "endpointownerships.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		args   []string
		code   int
		stdout string // what it starts with; "" for none
		stderr string // in it
	}{
		{name: "ualist", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4"},
			stdout: "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n"},
		{name: "ualist of four", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-uas", "4"},
			stdout: "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n1 10.89.0.223 32 5060\n1 10.89.0.224 32 5060\n"},
		{name: "ualist with extra UAs", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-extra", "225:5060", "-extra", "225:5070", "-extra", "226:5070"},
			stdout: "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n1 10.89.0.225 32 5060\n1 10.89.0.225 32 5070\n1 10.89.0.226 32 5070\n"},
		{name: "extra UA at ua-d's address", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-extra", "224:5070"},
			code: 1, stderr: `path: extra UA "224:5070" is at the address of a UA`},
		{name: "extra UA at ua-e's address", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-uas", "6", "-extra", "225:5060"},
			code: 1, stderr: `path: extra UA "225:5060" is at the address of a UA`},
		{name: "extra UA twice", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-extra", "225:5060", "-extra", "225:5060"},
			code: 1, stderr: `extra UA "225:5060" is given twice`},
		{name: "extra UA without a port", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-extra", "225"},
			code: 1, stderr: `extra UA "225" is not LAST_OCTET:PORT`},
		{name: "extra UA past the octets", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-extra", "255:5060"},
			code: 1, stderr: `extra UA "255:5060" is not LAST_OCTET:PORT`},
		{name: "extra UA on port 0", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-extra", "225:0"},
			code: 1, stderr: `extra UA "225:0" is not LAST_OCTET:PORT`},
		{name: "extra UA in a call", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-out", "o", "-extra", "225:5060"},
			code: 2, stderr: "usage: path ualist"},
		{name: "ualist that loses a callee", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-lose-callee"},
			code: 2, stderr: "usage: path ualist"},
		{name: "ualist of eleven", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-uas", "11"},
			code: 1, stderr: "path: 11 UAs, want 1 to 10"},
		{name: "new call among two UAs", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-out", t.TempDir(), "-call", "new"},
			code: 1, stderr: "ua-c"},
		{name: "third call among four UAs", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-out", t.TempDir(), "-uas", "4", "-call", "third"},
			code: 1, stderr: "ua-e"},
		{name: "unknown call", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-out", "o", "-call", "c"},
			code: 2, stderr: "usage: path ualist"},
		{name: "ualist outside the subnet", args: []string{"ualist", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.1.4"},
			code: 1, stderr: "path: subnet 10.89.0.0/24 is not IPv4 of /24 or wider with Kamailio's 10.89.1.4"},
		{name: "ualist without a subnet", args: []string{"ualist", "-kamailio", "10.89.0.4"}, code: 1, stderr: "path: netip.ParsePrefix"},
		{name: "call without out", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4"},
			code: 2, stderr: "usage: path ualist"},
		{name: "a call length", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-duration", "60s"},
			stdout: "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n"},
		{name: "call of no length", args: []string{"call", "-network", "dravoip-g1-x", "-out", "x", "-duration", "0s"},
			code: 2, stderr: "usage: path ualist"},
		{name: "unknown flag", args: []string{"ualist", "-seed", "1"}, code: 2, stderr: "usage: path ualist"},
		{name: "run-json without a seed", args: []string{"run-json", "-case", "path", "-commit", "c0ffee", "d"}, code: 2, stderr: "usage: path ualist"},
		{name: "run-json without a directory", args: []string{"run-json", "-case", "path", "-seed", "7", "-commit", "c0ffee"}, code: 2, stderr: "usage: path ualist"},
		{name: "run-json without manifests.yaml", args: []string{"run-json", "-case", "path", "-seed", "7", "-commit", "c0ffee", t.TempDir()},
			code: 1, stderr: "path: open "},
		{name: "lab ualist", args: []string{"lab-ualist"},
			stdout: "1 10.77.0.21 32 5060\n1 10.77.0.22 32 5060\n1 10.77.0.23 32 5060\n1 10.77.0.24 32 5060\n"},
		{name: "lab ualist with the load's UAs", args: []string{"lab-ualist", "-load"},
			stdout: "1 10.77.0.21 32 5060\n1 10.77.0.22 32 5060\n1 10.77.0.23 32 5060\n1 10.77.0.24 32 5060\n1 10.77.0.21 32 5070\n1 10.77.0.22 32 5070\n"},
		{name: "lab ualist of ten", args: []string{"lab-ualist", "-ten"},
			stdout: "1 10.77.0.21 32 5060\n1 10.77.0.22 32 5060\n1 10.77.0.23 32 5060\n1 10.77.0.24 32 5060\n1 10.77.0.21 32 5070\n1 10.77.0.22 32 5070\n1 10.77.0.23 32 5070\n1 10.77.0.24 32 5070\n1 10.77.0.21 32 5080\n1 10.77.0.22 32 5080\n"},
		{name: "lab ualist with another flag", args: []string{"lab-ualist", "-uas"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call without ssh", args: []string{"lab-call", "-out", "x"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call without out", args: []string{"lab-call", "-ssh", "x"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call without a key", args: []string{"lab-call", "-ssh", t.TempDir(), "-out", t.TempDir()}, code: 1, stderr: "path: "},
		{name: "unknown lab call", args: []string{"lab-call", "-ssh", "s", "-out", "o", "-call", "c"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call of no length", args: []string{"lab-call", "-ssh", "s", "-out", "o", "-duration", "0s"}, code: 2, stderr: "usage: path ualist"},
		{name: "no command", code: 2, stderr: "usage: path ualist"},
		{name: "judge without a directory", args: []string{"judge"}, code: 2, stderr: "usage: path ualist"},
		{name: "judge -drain of an empty directory", args: []string{"judge", "-drain", t.TempDir()}, code: 1,
			stdout: "active-drain: FAIL\nsetup: open "},
		{name: "judge -control of an empty directory", args: []string{"judge", "-control", t.TempDir()}, code: 1,
			stdout: "term-fence: FAIL\nsetup: open "},
		{name: "judge -forced of a run without its case", args: []string{"judge", "-forced", noCase}, code: 1,
			stdout: "force-stop-no-executor: FAIL\nsetup: open " + noCase + "/force-stop-no-executor/relayepoch.json"},
		{name: "probe without Kamailio", args: []string{"probe", "-addr", "127.0.0.1:0", "-callee", "127.0.0.1:0"}, code: 2, stderr: "usage: path ualist"},
		{name: "probe without an answer", args: []string{"probe", "-addr", "127.0.0.1:0", "-callee", "127.0.0.1:0", "-kamailio", "127.0.0.1:9", "-limit", "1ms"}, code: 1,
			stderr: "path: no response but 503"},
		{name: "judge -x", args: []string{"judge", "-x", t.TempDir()}, code: 2, stderr: "usage: path ualist"},
		{name: "judge of an empty directory", args: []string{"judge", t.TempDir()}, code: 1,
			stdout: "path: FAIL\nua-a does not hear "},
		{name: "judge -callee of an empty directory", args: []string{"judge", "-callee", "ua-d", t.TempDir()}, code: 1,
			stdout: "path: FAIL\nua-a does not hear "},
		{name: "judge -callee of a run with its recordings alone", args: []string{"judge", "-callee", "ua-d", heardRun(t)}, code: 1,
			stdout: "path: INVALID\nopen "},
		{name: "judge -callee without a directory", args: []string{"judge", "-callee", "ua-d"}, code: 2, stderr: "usage: path ualist"},
		{name: "judge -stopped of an M20 stop-relay run", args: []string{"judge", "-stopped", stoppedRun(t)}, stdout: "path-stopped: PASS\n"},
		{name: "judge of an M20 stop-relay run", args: []string{"judge", stoppedRun(t)}, code: 1, stdout: "path: FAIL\n"},
		{name: "judge -stopped of an empty directory", args: []string{"judge", "-stopped", t.TempDir()}, code: 1,
			stdout: "path-stopped: INVALID\nopen "},
		{name: "judge -transfer of an empty directory", args: []string{"judge", "-transfer", t.TempDir()}, code: 1,
			stdout: "transfer: FAIL\nsetup: open "},
		{name: "judge -blocked of an empty directory", args: []string{"judge", "-blocked", t.TempDir()}, code: 1,
			stdout: "path-blocked: INVALID\nopen "},
		{name: "judge -refreshed of an empty directory", args: []string{"judge", "-refreshed", t.TempDir()}, code: 1,
			stdout: "path-refreshed: INVALID\nopen "},
		{name: "judge -demo of one block on a worker alone", args: []string{"judge", "-demo", oneBlock(t)}, code: 1,
			stdout: "demo: FAIL\nua-a does not hear "},
		{name: "formal judge without a run", args: []string{"judge", "-formal", t.TempDir()}, code: 1, stderr: "call/run.json"},
		{name: "formal judge of a run that did not start", args: []string{"judge", "-formal", notStarted(t)}, code: 1,
			stdout: "path: BLOCKED\nprecondition/kernel-module: sch_netem not loaded\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tc.args, &stdout, &stderr)
			got := stdout.String()
			if code != tc.code || !strings.HasPrefix(got, tc.stdout) || (got == "") != (tc.stdout == "") || !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("run(%q) = %d, stdout %q, stderr %q; want %d, %q and %q", tc.args, code, stdout.String(), stderr.String(), tc.code, tc.stdout, tc.stderr)
			}
		})
	}
}

func TestRunJSON(t *testing.T) {
	manifests, err := os.ReadFile("../../testdata/m21/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifests.yaml"), manifests, 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run(t.Context(), []string{"run-json", "-case", "path", "-seed", "7", "-commit", "c0ffee", dir}, io.Discard, &stderr); code != 0 {
		t.Fatalf("run-json exits %d: %s", code, &stderr)
	}
	b, err := os.ReadFile(filepath.Join(dir, "record/run.json"))
	if want := `"case": "path",
  "purpose": "check",
  "environment": "kind",
  "seed": 7,
  "commit": "c0ffee",
  "blocks": [`; err != nil || !strings.Contains(string(b), want) {
		t.Errorf("run.json is %s, %v; want %s in it", b, err, want)
	}
}

// lab-call places the call that -call names in the absolute -out, as long
// as -duration says or as its kind lasts.
func TestLabCall(t *testing.T) {
	var got g0a.Call
	var dir string
	placeLab = func(_ context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, _ topology.Topology, d, _ string, c g0a.Call) error {
		got, dir = c, d
		return nil
	}
	t.Cleanup(func() { placeLab = g2.PlaceLab })
	out, err := filepath.Abs("o")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want g0a.Call
	}{
		{name: "path", want: g2.PathCall},
		{name: "active", args: []string{"-call", "active"}, want: g2.ActiveCall},
		{name: "new for 30 s", args: []string{"-call", "new", "-duration", "30s"},
			want: g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 30 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, dir = g0a.Call{}, ""
			var stdout, stderr bytes.Buffer
			args := append([]string{"lab-call", "-ssh", "s", "-out", "o"}, tc.args...)
			if code := run(t.Context(), args, &stdout, &stderr); code != 0 || got != tc.want || dir != out {
				t.Errorf("run(%q) = %d, stderr %q, placed %+v in %s; want 0, %+v in %s", args, code, stderr.String(), got, dir, tc.want, out)
			}
		})
	}
}

// A run of M20's stop-relay whose second call got no relay of its own has
// no files of the path, as g2path.sh waits in vain for the relay's end.
func TestJudgeFormalUnprepared(t *testing.T) {
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"caseID": "M01",`), []byte(`"caseID": "M20", "variant": "stop-relay",`), 1)
	dir := t.TempDir()
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "call", "lab"), 0o755), os.WriteFile(filepath.Join(dir, "call", "run.json"), b, 0o644),
		os.WriteFile(filepath.Join(dir, "call", "lab", "second-call.json"), []byte(`{"first": {"relay": "relay-1"}, "tries": [{"relay": "relay-1"}]}`), 0o644)); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.HasPrefix(stdout.String(), "path: INVALID\nexecution/premise: the run ended after try 1 of the second call") {
		t.Errorf("run = %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

// A formal run whose call left no UAs keeps its verdict, which names the
// step that failed.
func TestJudgeFormalNoUAs(t *testing.T) {
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"uas", "oracleSHA256", "directions", "judgments"} {
		delete(r, field)
	}
	r["resolved"] = map[string]any{"callIDs": []string{}, "relayPorts": []string{}}
	r["events"].(map[string]any)["calls"] = 0
	r["verdict"] = map[string]any{"value": "INVALID", "cause": "environment", "reasons": []string{"execution/premise: call: no relay"}}
	if b, err = json.Marshal(r); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "call"), 0o755), os.WriteFile(filepath.Join(dir, "call", "run.json"), b, 0o644)); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.HasPrefix(stdout.String(), "path: INVALID\nexecution/premise: call: no relay") {
		t.Errorf("run = %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	for _, sub := range []string{"m02", "m15", "m21", "ng01"} {
		if v := readRun(t, filepath.Join(dir, sub)).Verdict; v.Value != "INVALID" || v.Reasons[0] != "execution/premise: call: no relay" {
			t.Errorf("%s: verdict %+v, want that of the run", sub, v)
		}
	}
}

// A held-back run that is not formal, as g2path.sh's default smoke call
// may leave, is refused, not judged as a formal one.
func TestJudgeFormalNotFormal(t *testing.T) {
	b, err := os.ReadFile("../../../../media/runjson/testdata/g0b-not-started.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "call"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "call", "run.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "not a formal run") {
		t.Errorf("judge -formal of a smoke run: exit %d, stdout %q, stderr %q; want 1 and not a formal run", code, stdout.String(), stderr.String())
	}
}

// The cases that g2path.sh refuses are refused here too.
func TestJudgeFormalOtherJudge(t *testing.T) {
	script, err := os.ReadFile("../../../../../hack/lab/g2path.sh")
	if err != nil {
		t.Fatal(err)
	}
	if want := ` -case "(` + strings.Join(otherJudges, "|") + ")"; !bytes.Contains(script, []byte(want)) {
		t.Errorf("g2path.sh does not refuse just %q", otherJudges)
	}
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range otherJudges {
		dir := t.TempDir()
		ran := bytes.Replace(b, []byte(`"caseID": "M01"`), []byte(`"caseID": "`+id+`"`), 1)
		if err := errors.Join(os.Mkdir(filepath.Join(dir, "call"), 0o755), os.WriteFile(filepath.Join(dir, "call", "run.json"), ran, 0o644)); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr)
		if want := "is of case " + id + ", which has another judge"; code != 1 || stdout.Len() > 0 || !strings.Contains(stderr.String(), want) {
			t.Errorf("judge -formal of %s: exit %d, stdout %q, stderr %q; want 1 and %q", id, code, stdout.String(), stderr.String(), want)
		}
	}
}

// readRun decodes the run.json in dir.
func readRun(t *testing.T, dir string) runjson.Run {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := runjson.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// M02's, M15-MVP's, M21's and NG01's runs are written for an M01 run
// only: one that did not start gives them its verdict and no judgment. An
// m02, m15, m21 or ng01 that is a file fails the judge.
func TestJudgeFormalM02(t *testing.T) {
	for _, tc := range []struct {
		name, caseID string
		file         string // m02, m15, m21 or ng01, made a file
		code         int
		want         string // the four runs' verdict; "" for no directories
	}{
		{name: "M01", caseID: "M01", code: 1, want: "BLOCKED"},
		{name: "M20", caseID: "M20", code: 1},
		{name: "m02 a file", caseID: "M01", file: "m02", code: 1},
		{name: "m15 a file", caseID: "M01", file: "m15", code: 1},
		{name: "m21 a file", caseID: "M01", file: "m21", code: 1},
		{name: "ng01 a file", caseID: "M01", file: "ng01", code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := notStarted(t)
			if tc.caseID != "M01" {
				file := filepath.Join(dir, "call", "run.json")
				b, err := os.ReadFile(file)
				if err == nil {
					b = bytes.Replace(b, []byte(`"caseID": "M01",`), []byte(`"caseID": "`+tc.caseID+`", "variant": "port-block",`), 1)
					err = os.WriteFile(file, b, 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(dir, tc.file), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != tc.code {
				t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want %d", code, stdout.String(), stderr.String(), tc.code)
			}
			if tc.file != "" {
				if !strings.Contains(stderr.String(), tc.file) {
					t.Errorf("judge -formal with %s a file: stderr %q, want it to name it", tc.file, stderr.String())
				}
				return
			}
			if !strings.HasPrefix(stdout.String(), "path: BLOCKED") {
				t.Errorf("judge -formal: stdout %q, stderr %q; want the run's verdict BLOCKED", stdout.String(), stderr.String())
			}
			for _, c := range []string{"M02", "M15-MVP", "M21", "NG01"} {
				sub := filepath.Join(dir, strings.TrimSuffix(strings.ToLower(c), "-mvp"))
				if tc.want == "" {
					if _, err := os.Stat(sub); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("%s: %v, want no such directory", sub, err)
					}
					continue
				}
				if _, err := os.Stat(filepath.Join(dir, "ng01", "notes.txt")); err != nil {
					t.Errorf("ng01/notes.txt: %v", err)
				}
				m := readRun(t, sub)
				if m.CaseID != c || m.Verdict == nil || m.Verdict.Value != runjson.VerdictValue(tc.want) || len(m.Judgments) != 0 {
					t.Errorf("%s/run.json: case %s, verdict %+v, %d judgments; want %s, %s, none", sub, m.CaseID, m.Verdict, len(m.Judgments), c, tc.want)
				}
			}
		})
	}
}

// M02's run of a judged M01 run keeps only its rtcp judgments.
func TestWriteM02(t *testing.T) {
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	j := r.Judgments[0]
	j.ID, j.Kind = "rtcp-1", "rtcp"
	j.MaintenanceSensitive = runjson.Sensitive(j)
	r.Judgments = append(r.Judgments, j)
	dir := t.TempDir()
	if err := writeM02(dir, r); err != nil {
		t.Fatal(err)
	}
	m := readRun(t, filepath.Join(dir, "m02"))
	if m.CaseID != "M02" || m.RunID != r.RunID || len(m.Judgments) != 1 || m.Judgments[0].ID != "rtcp-1" || m.Verdict.Value != "PASS" {
		t.Errorf("m02/run.json: case %s, run %s, judgments %+v, verdict %+v; want M02, %s, rtcp-1 only, PASS", m.CaseID, m.RunID, m.Judgments, m.Verdict, r.RunID)
	}
}

// M15-MVP's run of a judged M01 run on g2.cfg is written without that
// run's G2 record.
func TestWriteM15(t *testing.T) {
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	f := r.Files[0]
	f.ID, f.Kind, f.Path = "kamailio-cfg", "kamailio-cfg", "kamailio/g2.cfg"
	r.Files = append(r.Files, f)
	dir := t.TempDir()
	if err := writeM15(dir, r); err != nil {
		t.Fatal(err)
	}
	m := readRun(t, filepath.Join(dir, "m15"))
	if m.CaseID != "M15-MVP" || len(m.Judgments) != 1 || m.Judgments[0].Kind != "packets" || m.Verdict.Value != "INVALID" {
		t.Errorf("m15/run.json: case %s, judgments %+v, verdict %+v; want M15-MVP, one of kind packets, INVALID without a capture", m.CaseID, m.Judgments, m.Verdict)
	}
}

// stoppedRun copies testdata/stopped, whose journal is only the start of
// the run's, and gives the journal its size back.
func stoppedRun(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := errors.Join(os.CopyFS(dir, os.DirFS("testdata/stopped")), os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// oneBlock is a run of which only the blocks are left, one on a worker,
// which the path case fails first.
func oneBlock(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	eos := `{"items": [{"metadata": {"name": "demo.w1"}, "spec": {"blocks": [{"name": "b0"}]}}]}`
	if err := os.WriteFile(filepath.Join(dir, "endpointownerships.json"), []byte(eos), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// heardRun is a path run of which only the recordings of ua-a and ua-d are
// left, each of the other's tone.
func heardRun(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for ua, other := range map[string]string{"ua-a": "ua-d", "ua-d": "ua-a"} {
		u, err := topology.G0a().UA(other)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "call", ua, "out")
		samples := tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, int(g2.PathCall.Duration.Seconds())*8000)
		if err := errors.Join(os.MkdirAll(out, 0o755), wav.Write(filepath.Join(out, "rec.wav"), 8000, samples)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// recordRun is a path run with its formal run in call, the Kamailio Pod
// at the call and the other files the G2 record reads, with log as
// Kamailio's log. Its journal ends with the drain's seal.
func recordRun(t *testing.T, digest, log string) (dir, call string) {
	dir = stoppedRun(t)
	call = filepath.Join(dir, "call")
	path := filepath.Join(dir, "ng.journal")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Create(path, 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Reserve(2); err != nil {
		t.Fatal(err)
	}
	for _, r := range []journal.Record{{Kind: journal.Request, ID: "k1", CallID: "c1"}, {Kind: journal.Reply, ID: "k1", CallID: "c1", Result: "ok"}} {
		if err := j.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.Seal("e1"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(j.Close(), os.Truncate(path, journal.Size)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.OracleSHA256 = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	if err := g0a.WriteRunJSON(call, r); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "previous"), 0o755); err != nil {
		t.Fatal(err)
	}
	const sum = "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881" // of x
	for name, b := range map[string]string{
		"commit": string(r.Commits.Test) + "\n",
		"kamailio-pod-at-call.json": `{"metadata": {"name": "kamailio-1", "uid": "u1"},
			"spec": {"containers": [{"name": "executor", "image": "localhost/dra-voip/voip-kamailio-executor:1"}]},
			"status": {"containerStatuses": [{"name": "executor", "containerID": "containerd://c1", "imageID": "` + digest + `"}]}}`,
		"ua.list": "1 10.77.0.21 32 5060\n", "summary/kamailio-kamailio.log": log,
		"setauthorities-at-call.json": `{"items": [{"kind": "SetAuthority"}]}`, "controlterms-at-call.json": `{"items": [{"kind": "ControlTerm"}]}`,
		"summary/kamailio-executor.log": "x", "summary/kamailio-executor-events.jsonl": "x",
		"summary/relay-relay-1-end.log": "x", "summary/relay-relay-2-end.log": "x", "previous/restarts.txt": "",
		"summary/node-worker-a-events.jsonl": "x", "summary/node-worker-b-events.jsonl": "x",
		"state-worker-a.db": "x", "state-worker-b.db": "x", "state-worker-a.db.sha256": sum, "state-worker-b.db.sha256": sum,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"g2-start", "g2"} {
		if err := os.CopyFS(filepath.Join(dir, "record", d, "kamailio"), os.DirFS("../../../g1/testdata/g2record/record/g2/kamailio")); err != nil {
			t.Fatal(err)
		}
	}
	if code := run(t.Context(), []string{"cfg-reads", dir}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("cfg-reads = %d, want 0", code)
	}
	return dir, call
}

// judged replaces the judge with one that keeps what it was given.
func judged(t *testing.T) (js *[]runjson.Judgment, files *[]runjson.File, rec **runjson.G2) {
	js, files, rec = new([]runjson.Judgment), new([]runjson.File), new(*runjson.G2)
	old := judgeRun
	t.Cleanup(func() { judgeRun = old })
	judgeRun = func(_ string, _ oracle.Params, j []runjson.Judgment, kept []runjson.File, g *runjson.G2) (runjson.Run, error) {
		*js, *files, *rec = j, kept, g
		return runjson.Run{Verdict: &runjson.Verdict{Value: "PASS"}}, nil
	}
	return js, files, rec
}

// path judge -formal gives the judge the G2 record from the Kamailio Pod
// that the path run saved, with its files.
func TestFormalRecord(t *testing.T) {
	digest := "sha256:" + strings.Repeat("7", 64)
	dir, call := recordRun(t, digest, "1(7) NOTICE: <script>: G2-READY\n")
	_, files, rec := judged(t)
	if _, err := formal(dir, call); err != nil {
		t.Fatal(err)
	}
	got := *rec
	if got == nil || got.ExecutorImage.Digest != runjson.ImageID(digest) || got.ControlTerm != "g2-controlterms" {
		t.Fatalf("judged with G2 record %+v, want the executor's digest and the ControlTerms", got)
	}
	if !slices.ContainsFunc(*files, func(f runjson.File) bool { return f.ID == got.ControlTerm }) {
		t.Errorf("files %+v lack %s", *files, got.ControlTerm)
	}
}

// Only M20's stop-relay is judged as a run whose relay was stopped, and
// not when its relay was drained and no stop was observed.
func TestFormalStopped(t *testing.T) {
	for _, tc := range []struct{ caseID, variant, end, want, not string }{
		{"M20", "stop-relay", "UnplannedEnd", "path-quarantined", "path-drained"},
		{"M20", "stop-relay", "PlannedEnd", "path-drained", "path-quarantined"},
		{"M20", "port-block", "UnplannedEnd", "path-drained", "path-quarantined"},
		{"M01", "", "UnplannedEnd", "path-drained", "path-quarantined"},
	} {
		dir, call := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		r := readRun(t, call)
		r.CaseID, r.Variant = tc.caseID, runjson.Variant(tc.variant)
		if err := g0a.WriteRunJSON(call, r); err != nil {
			t.Fatal(err)
		}
		epoch := filepath.Join(dir, "relayepoch.json")
		b, err := os.ReadFile(epoch)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(epoch, bytes.Replace(b, []byte("UnplannedEnd"), []byte(tc.end), 1), 0o644); err != nil {
			t.Fatal(err)
		}
		js, _, _ := judged(t)
		if _, err := formal(dir, call); err != nil {
			t.Fatal(err)
		}
		has := func(id string) bool {
			return slices.ContainsFunc(*js, func(j runjson.Judgment) bool { return string(j.ID) == id })
		}
		if !has(tc.want) || has(tc.not) {
			t.Errorf("%s %s, %s: judgments %+v; want %s, not %s", tc.caseID, tc.variant, tc.end, *js, tc.want, tc.not)
		}
	}
}

// M20 is judged without the call's RTCP, another case with it.
func TestFormalRTCP(t *testing.T) {
	const pcap = "../../../../media/g0b/testdata/g2-sip-ng.pcap" // a call to relay-1
	b, err := os.ReadFile(pcap)
	if err != nil {
		t.Fatal(err)
	}
	top := topology.G0b()
	top.G2 = true
	for i, r := range top.Relays {
		top.Relays[i].NGPort = map[string]uint16{"relay-1": 16450, "relay-2": 16439}[r.Name]
	}
	var id string
	udps, _, err := capture.ReadUDP(pcap)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		if m, err := sipmsg.Parse(u.Payload); err == nil && id == "" {
			id = m.CallID
		}
	}
	line := "[1797482077.152058] INFO: [" + id + "]: "
	for caseID, want := range map[string]runjson.JudgmentResult{"M20": "holds", "M01": "fail"} {
		dir, call := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		r := readRun(t, call)
		r.CaseID, r.Variant = caseID, "port-block"
		if err := errors.Join(g0a.WriteRunJSON(call, r), lab.WriteRecord(filepath.Join(call, "topology.json"), top), os.MkdirAll(filepath.Join(call, "capture"), 0o755),
			os.WriteFile(filepath.Join(call, "capture", "bridge.pcap"), b, 0o644),
			os.WriteFile(filepath.Join(dir, "summary", "relay-relay-2.log"), []byte("[1797482077.1] INFO: started\n"), 0o644),
			os.WriteFile(filepath.Join(dir, "summary", "relay-relay-1.log"), []byte(line+"[core] Creating new call\n"+
				line+"[core] Confirmed peer address as 10.77.0.21:4000\n"+line+"[core] Confirmed peer address as 10.77.0.22:4000\n"), 0o644)); err != nil {
			t.Fatal(err)
		}
		js, _, _ := judged(t)
		if _, err := formal(dir, call); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(*js, func(j runjson.Judgment) bool { return j.ID == "path-relay-log" })
		if j := (*js)[i]; j.Result != want {
			t.Errorf("%s: %+v, want %s", caseID, j, want)
		}
	}
}

func TestRelayStopped(t *testing.T) {
	for _, tc := range []struct {
		end  string
		in   runjson.Injection
		want bool
	}{
		{"PlannedEnd", runjson.Injection{Kind: "stop-relay", Observed: true}, true},
		{"PlannedEnd", runjson.Injection{Kind: "stop-relay"}, false},
		{"PlannedEnd", runjson.Injection{Kind: "port-block", Observed: true}, false},
		{"", runjson.Injection{Kind: "stop-relay", Observed: true}, true},
		{"", runjson.Injection{Kind: "stop-relay"}, false},
		{"UnplannedEnd", runjson.Injection{Kind: "stop-relay"}, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "relayepoch.json"), []byte(`{"status": {"node": {"endReason": "`+tc.end+`"}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := relayStopped(dir, runjson.Run{Injections: []runjson.Injection{tc.in}}); err != nil || got != tc.want {
			t.Errorf("%s, %s observed %v: %v, %v; want %v", tc.end, tc.in.Kind, tc.in.Observed, got, err, tc.want)
		}
	}
	if _, err := relayStopped(t.TempDir(), runjson.Run{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without a RelayEpoch: %v, want %v", err, fs.ErrNotExist)
	}
}

// X01's variant second is judged on ua-d, which answers it, and variant
// first on ua-b.
func TestFormalAnswered(t *testing.T) {
	for variant, callee := range map[string]string{"first": "ua-b", "second": "ua-d"} {
		dir, call := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		if err := os.CopyFS(filepath.Join(call, "ua-d"), os.DirFS(filepath.Join(call, "ua-b"))); err != nil {
			t.Fatal(err)
		}
		r := readRun(t, call)
		r.CaseID, r.Variant = "X01", runjson.Variant(variant)
		if err := g0a.WriteRunJSON(call, r); err != nil {
			t.Fatal(err)
		}
		js, _, _ := judged(t)
		if _, err := formal(dir, call); err != nil {
			t.Fatal(err)
		}
		if want := runjson.ID("path-in-block-" + callee); !slices.ContainsFunc(*js, func(j runjson.Judgment) bool { return j.ID == want }) {
			t.Errorf("X01 %s: judgments %+v, want %s", variant, *js, want)
		}
	}
}

// Only M15-P2 is also judged on its refreshes and the sound of its call, only
// M19 and NG15 on their rollback, and only N01 and N02 on the callee's BYE.
func TestFormalRefreshed(t *testing.T) {
	for caseID, want := range map[string][]runjson.ID{"M01": nil, "M15-P2": {"m15-session-refresh", "m15-heard-throughout", "m15-own-tone"}, "M19": {"path-rollback"}, "NG15": {"path-rollback"},
		"N01": {"nat-callee-bye"}, "N02": {"nat-callee-bye"}} {
		dir, call := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		r := readRun(t, call)
		if r.CaseID = caseID; caseID == "M15-P2" {
			r.Variant = "update"
		}
		if err := errors.Join(g0a.WriteRunJSON(call, r),
			os.WriteFile(filepath.Join(call, g0a.CallFile), []byte(`{"caller": "ua-a", "callee": "ua-b", "duration": "11m0s"}`), 0o644)); err != nil {
			t.Fatal(err)
		}
		js, _, _ := judged(t)
		if _, err := formal(dir, call); err != nil {
			t.Fatal(err)
		}
		var got []runjson.ID
		for _, j := range *js {
			if strings.HasPrefix(string(j.ID), "m15-") || j.ID == "path-rollback" || j.ID == "nat-callee-bye" {
				got = append(got, j.ID)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: judgments %q, want %q", caseID, got, want)
		}
	}
}

// judge -formal writes dtls.txt for M19 and NG15 alone, which says so when the DTLS
// cannot be read, and none for a run that did not start.
func TestWriteDTLS(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  runjson.Run
		want bool
	}{
		{"M19", runjson.Run{CaseID: "M19"}, true},
		{"NG15", runjson.Run{CaseID: "NG15"}, true},
		{"M19 not started", runjson.Run{CaseID: "M19", NotStarted: []runjson.Reason{"precondition/lab-build: none"}}, false},
		{"M15-P2", runjson.Run{CaseID: "M15-P2"}, false},
	} {
		dir, _ := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		judged(t)
		tc.run.Verdict = &runjson.Verdict{Value: "PASS"}
		judgeRun = func(string, oracle.Params, []runjson.Judgment, []runjson.File, *runjson.G2) (runjson.Run, error) {
			return tc.run, nil
		}
		if code := judgeFormal(dir, io.Discard, io.Discard); code != 0 {
			t.Errorf("%s: judge -formal = %d, want 0", tc.name, code)
		}
		file := filepath.Join(dir, "dtls.txt")
		if b, err := os.ReadFile(file); (err == nil) != tc.want || tc.want && !strings.HasPrefix(string(b), "not measured: ") {
			t.Errorf("%s: dtls.txt %q, %v; want one that is not measured: %v", tc.name, b, err, tc.want)
		}
		if !tc.want {
			continue
		}
		if err := errors.Join(os.Remove(file), os.Mkdir(file, 0o755)); err != nil {
			t.Fatal(err)
		}
		if code := judgeFormal(dir, io.Discard, io.Discard); code != 1 {
			t.Errorf("%s: judge -formal = %d when it cannot write dtls.txt, want 1", tc.name, code)
		}
	}
}

// With an empty Kamailio log, as g2path.sh keeps when kubectl logs fails,
// or none, the run is judged with the record but its guard counts, and
// path-kamailio-guards is void, so the attempt ends INVALID, not
// unjudged. Without the Pod it stops.
func TestFormalEmptyKamailioLog(t *testing.T) {
	dir, call := recordRun(t, "sha256:"+strings.Repeat("7", 64), "")
	js, _, rec := judged(t)
	uncounted := func(what string) {
		t.Helper()
		if _, err := formal(dir, call); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		i := slices.IndexFunc(*js, func(j runjson.Judgment) bool { return j.ID == "path-kamailio-guards" })
		if g := *rec; g == nil || g.GuardLines != nil || g.Replies403 != nil || g.ControlTerm != "g2-controlterms" || i < 0 || (*js)[i].Result != "void" {
			t.Errorf("%s: judged with record %+v and judgments %+v; want one without counts and path-kamailio-guards void", what, g, *js)
		}
	}
	uncounted("an empty log")
	if err := os.Remove(filepath.Join(dir, "summary", "kamailio-kamailio.log")); err != nil {
		t.Fatal(err)
	}
	*rec = nil
	uncounted("no log")
	if err := os.Remove(filepath.Join(dir, "kamailio-pod-at-call.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := formal(dir, call); err == nil {
		t.Error("formal() without the Kamailio Pod: no error")
	}
	b, err := os.ReadFile(filepath.Join(call, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if r, err := runjson.Decode(bytes.NewReader(b)); err != nil || r.Verdict == nil || r.Verdict.Value != "INVALID" {
		t.Errorf("run.json after the error: verdict %+v, %v; want INVALID", r.Verdict, err)
	}
}

// fakeJudge makes the judge return lab-formal.json with an rtcp judgment,
// the path judgments it was given and their verdict, in an environment
// that did not hold for why.
func fakeJudge(t *testing.T, verdict func([]runjson.Judgment) *runjson.Verdict, why []runjson.Reason) {
	t.Helper()
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	oldJudge, oldEnvironment := judgeRun, environmentOf
	t.Cleanup(func() { judgeRun, environmentOf = oldJudge, oldEnvironment })
	environmentOf = func(string, runjson.Run) ([]runjson.Reason, error) { return why, nil }
	judgeRun = func(_ string, _ oracle.Params, js []runjson.Judgment, files []runjson.File, rec *runjson.G2) (runjson.Run, error) {
		r, err := runjson.Decode(bytes.NewReader(b))
		if err != nil {
			return r, err
		}
		j := r.Judgments[0]
		j.ID, j.Kind = "rtcp-1", "rtcp"
		j.MaintenanceSensitive = runjson.Sensitive(j)
		// A formal run of G2 files its bridge capture, on which path judgments rest.
		bridge := runjson.File{ID: "bridge-pcap", Kind: "pcap", Path: "capture/bridge.pcap", SHA256: runjson.SHA256(strings.Repeat("ab", 32)), Bytes: 1}
		r.Judgments, r.Files, r.G2 = slices.Concat(r.Judgments, []runjson.Judgment{j}, js), slices.Concat(r.Files, files, []runjson.File{bridge}), rec
		r.Verdict = verdict(js)
		return r, nil
	}
}

// M02's run of M01's call does not pass in an environment that did not
// hold, even when M01 failed for its content.
func TestJudgeFormalEnvironment(t *testing.T) {
	failed := func([]runjson.Judgment) *runjson.Verdict {
		return &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: []runjson.Reason{"content/sdp: no telephone-event"}}
	}
	netem := []runjson.Reason{"execution/netem: the calibration did not hold"}
	for _, tc := range []struct {
		why   []runjson.Reason
		m02   runjson.VerdictValue
		cause runjson.Cause
	}{{nil, "PASS", ""}, {netem, "INVALID", "environment"}} {
		dir, _ := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		fakeJudge(t, failed, tc.why)
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.HasPrefix(stdout.String(), "path: FAIL") {
			t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want 1 and M01's FAIL", code, stdout.String(), stderr.String())
		}
		if v := readRun(t, filepath.Join(dir, "m02")).Verdict; v.Value != tc.m02 || v.Cause != tc.cause || !slices.Equal(v.Reasons, tc.why) {
			t.Errorf("environment %q: M02's verdict %+v, want %s", tc.why, v, tc.m02)
		}
	}
}

// After a judgment of M01's call that ends in an error, no run of an
// earlier one that passed does.
func TestJudgeFormalAgain(t *testing.T) {
	dir, call := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
	fakeJudge(t, func([]runjson.Judgment) *runjson.Verdict { return &runjson.Verdict{Value: "PASS"} }, nil)
	var stdout, stderr bytes.Buffer
	if code := judgeFormal(dir, &stdout, &stderr); code != 0 {
		t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want 0", code, stdout.String(), stderr.String())
	}
	if v := readRun(t, filepath.Join(dir, "m02")).Verdict; v.Value != "PASS" {
		t.Fatalf("m02: verdict %+v, want PASS", v)
	}
	judgeRun = func(string, oracle.Params, []runjson.Judgment, []runjson.File, *runjson.G2) (runjson.Run, error) {
		return runjson.Run{}, errors.New("no capture")
	}
	if code := judgeFormal(dir, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no capture") {
		t.Errorf("judge -formal again = %d, stderr %q; want 1 and no capture", code, stderr.String())
	}
	for _, sub := range []string{"m02", "m15", "m21", "ng01"} {
		if v := readRun(t, filepath.Join(dir, sub)).Verdict; v.Value == "PASS" || sub == "m02" && v.Value != "INVALID" {
			t.Errorf("%s: verdict %+v, want INVALID for m02 and no PASS", sub, v)
		}
	}

	// A run.json of M02 that is cut does not leave M01's run as passed.
	r := readRun(t, call)
	r.Verdict = &runjson.Verdict{Value: "PASS"}
	if err := g0a.WriteRunJSON(call, r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "m02", "run.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := judgeFormal(dir, &stdout, &stderr); code != 1 {
		t.Errorf("judge -formal with a cut m02/run.json = %d, want 1", code)
	}
	if v := readRun(t, call).Verdict; v.Value != "INVALID" {
		t.Errorf("call: verdict %+v, want INVALID", v)
	}
}

// Without cfg-reads.json no run of M01's call passes, M02's neither, which
// keeps no path judgment. Of the plain judge's runs, only the lab's need it.
func TestJudgeCfgReads(t *testing.T) {
	dir, _ := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
	if err := os.Remove(filepath.Join(dir, "record", "g2", "cfg-reads.json")); err != nil {
		t.Fatal(err)
	}
	fakeJudge(t, func(js []runjson.Judgment) *runjson.Verdict {
		i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-cfg-reads" })
		return &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: js[i].Reasons}
	}, nil)
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.HasPrefix(stdout.String(), "path: INVALID") {
		t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want 1 and INVALID", code, stdout.String(), stderr.String())
	}
	for _, sub := range []string{"m02", "m15", "m21", "ng01"} {
		if v := readRun(t, filepath.Join(dir, sub)).Verdict; v.Value == "PASS" || sub == "m02" && v.Value != "INVALID" {
			t.Errorf("%s: verdict %+v, want INVALID for m02 and no PASS", sub, v)
		}
	}
	// A run that fails its checks is FAIL without the file too.
	for _, tc := range []struct{ flag, want string }{{"-stopped", "path-stopped: PASS\n"}, {"-stopped", "path-stopped: INVALID\n"}, {"-blocked", "path-blocked: FAIL\n"}} {
		stdout.Reset()
		code := run(t.Context(), []string{"judge", tc.flag, dir}, &stdout, &stderr)
		if pass := strings.HasSuffix(tc.want, "PASS\n"); !strings.HasPrefix(stdout.String(), tc.want) || (code == 0) != pass || strings.Contains(stdout.String(), "cfg-reads.json") == pass {
			t.Errorf("judge %s = %d, %q; want %s and, unless it passes, 1 and the missing file named", tc.flag, code, stdout.String(), tc.want)
		}
		if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// When the SetAuthorities or ControlTerms at the call are not known, M01's
// path-control-objects is void and no run of the call passes.
func TestJudgeControlObjects(t *testing.T) {
	for _, tc := range []struct{ file, body, want string }{
		{"", "", ""},
		{"setauthorities-at-call.json", `{"items": []}`, "setauthorities-at-call.json: want one or more objects, all of kind SetAuthority"},
		{"controlterms-at-call.json", `{"items": []}`, "controlterms-at-call.json: want one or more objects, all of kind ControlTerm"},
		{"controlterms-at-call.json", `{"items": [{"kind": "Pod"}]}`, "controlterms-at-call.json: want one or more objects, all of kind ControlTerm"},
		{"setauthorities-at-call.json", `{"items": [{}`, "setauthorities-at-call.json: unexpected end of JSON input"},
	} {
		dir, _ := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		if tc.file != "" {
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		var objects runjson.Judgment
		// M01 fails for its content, which M02's run does not have.
		fakeJudge(t, func(js []runjson.Judgment) *runjson.Verdict {
			objects = js[slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-control-objects" })]
			return &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: []runjson.Reason{"content/sdp: no telephone-event"}}
		}, nil)
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.HasPrefix(stdout.String(), "path: FAIL") {
			t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want 1 and M01's FAIL", code, stdout.String(), stderr.String())
		}
		if tc.want == "" {
			if v := readRun(t, filepath.Join(dir, "m02")).Verdict; objects.Result != "holds" || v.Value != "PASS" {
				t.Errorf("both listed: %+v, M02's verdict %+v; want holds and PASS", objects, v)
			}
			continue
		}
		why := []runjson.Reason{runjson.Reason("observation-requirement/path-control-objects: " + tc.want)}
		if objects.Result != "void" || !slices.Equal(objects.Reasons, why) {
			t.Errorf("%s: %s %q, want void for %q", tc.file, objects.Result, objects.Reasons, why)
		}
		if v := readRun(t, filepath.Join(dir, "m02")).Verdict; v.Value != "INVALID" || v.Cause != "environment" || !slices.Equal(v.Reasons, why) {
			t.Errorf("%s: M02's verdict %+v, want INVALID for %q", tc.file, v, why)
		}
		for _, sub := range []string{"m15", "m21", "ng01"} {
			if v := readRun(t, filepath.Join(dir, sub)).Verdict; v.Value == "PASS" {
				t.Errorf("%s: %s's verdict %+v, want no PASS", tc.file, sub, v)
			}
		}
	}
}

// A void row of M01's that judges what each run needs voids M02's run too,
// and no run of the call passes. A 403 reply that Kamailio logged fails all
// of them.
func TestJudgeSharedRows(t *testing.T) {
	const ready = "1(7) NOTICE: <script>: G2-READY\n"
	for _, tc := range []struct{ file, body, row, m02 string }{
		{"summary/kamailio-kamailio.log", "", "path-kamailio-guards", "INVALID"},
		{"summary/kamailio-kamailio.log", ready + "1(7) NOTICE: <script>: G2-FORBIDDEN\n", "path-kamailio-guards", "FAIL"},
		{"state-worker-a.db", "", "path-evidence", "INVALID"},
		{"ng.journal", "-", "path-evidence", "INVALID"},
		{"ng.journal", "", "path-evidence", "INVALID"},
		{"previous/restarts.txt", "kamailio/kamailio-1 executor restarted 1 times: no log\n", "path-evidence", "INVALID"},
		{"commit", strings.Repeat("d", 64) + "\n", "path-stage-commit", "INVALID"},
		{"commit", "-", "path-stage-commit", "INVALID"},
	} {
		dir, _ := recordRun(t, "sha256:"+strings.Repeat("7", 64), ready)
		err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.body), 0o644)
		if tc.body == "-" {
			err = os.Remove(filepath.Join(dir, tc.file))
		}
		if err != nil {
			t.Fatal(err)
		}
		var row runjson.Judgment
		fakeJudge(t, func(js []runjson.Judgment) *runjson.Verdict {
			row = js[slices.IndexFunc(js, func(j runjson.Judgment) bool { return string(j.ID) == tc.row })]
			return &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: []runjson.Reason{"content/sdp: no telephone-event"}}
		}, nil)
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.HasPrefix(stdout.String(), "path: FAIL") {
			t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want 1 and M01's FAIL", code, stdout.String(), stderr.String())
		}
		v := readRun(t, filepath.Join(dir, "m02")).Verdict
		if string(v.Value) != tc.m02 || !slices.Equal(v.Reasons, row.Reasons) {
			t.Errorf("%s %s %q: M02's verdict %+v, want %s", row.ID, row.Result, row.Reasons, v, tc.m02)
		}
		for _, sub := range []string{"m15", "m21", "ng01"} {
			if m := readRun(t, filepath.Join(dir, sub)); m.Verdict.Value == "PASS" || tc.m02 == "FAIL" && (m.Verdict.Value != "FAIL" || m.G2 == nil) {
				t.Errorf("%s: %s's verdict %+v, g2 %+v, want no PASS, and FAIL with g2 if M02 fails", tc.row, sub, m.Verdict, m.G2)
			}
		}
	}
}

// The run.json of each run of M01's call has M01's G2 record. Without
// Kamailio's log it has no counts and stands beside M01's void
// path-kamailio-guards.
func TestJudgeFormalRecord(t *testing.T) {
	for _, counted := range []bool{true, false} {
		dir, call := recordRun(t, "sha256:"+strings.Repeat("7", 64), "1(7) NOTICE: <script>: G2-READY\n")
		if !counted {
			if err := os.Remove(filepath.Join(dir, "summary", "kamailio-kamailio.log")); err != nil {
				t.Fatal(err)
			}
		}
		rec, _, err := g2.Record(dir, call)
		if rec == nil || (rec.GuardLines != nil) != counted || (err == nil) != counted {
			t.Fatalf("Record = %+v, %v; want counts %v", rec, err, counted)
		}
		verdict, m02 := &runjson.Verdict{Value: "PASS"}, runjson.VerdictValue("PASS")
		fakeJudge(t, func(js []runjson.Judgment) *runjson.Verdict {
			if !counted {
				i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-kamailio-guards" })
				verdict, m02 = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: js[i].Reasons}, "INVALID"
			}
			return verdict
		}, nil)
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); (code == 0) != counted || stderr.Len() > 0 {
			t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want %s", code, stdout.String(), stderr.String(), verdict.Value)
		}
		for _, sub := range []string{"m02", "m15", "m21", "ng01"} {
			m := readRun(t, filepath.Join(dir, sub))
			guards := slices.ContainsFunc(m.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-kamailio-guards" && j.Result == "void" })
			if !reflect.DeepEqual(m.G2, rec) || guards == counted || sub == "m02" && m.Verdict.Value != m02 || !counted && m.Verdict.Value == "PASS" {
				t.Errorf("counts %v, %s: g2 %+v, void guards %v, verdict %+v; want M01's record %+v", counted, sub, m.G2, guards, m.Verdict, rec)
			}
		}
	}
}
