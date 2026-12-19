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
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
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
		{name: "ualist of five", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-uas", "5"},
			code: 1, stderr: "path: 5 UAs, want 1 to 4"},
		{name: "new call among two UAs", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-out", t.TempDir(), "-call", "new"},
			code: 1, stderr: "ua-c"},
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
		{name: "lab ualist", args: []string{"lab-ualist"},
			stdout: "1 10.77.0.21 32 5060\n1 10.77.0.22 32 5060\n1 10.77.0.23 32 5060\n1 10.77.0.24 32 5060\n"},
		{name: "lab call without ssh", args: []string{"lab-call", "-out", "x"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call without out", args: []string{"lab-call", "-ssh", "x"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call without a key", args: []string{"lab-call", "-ssh", t.TempDir(), "-out", t.TempDir()}, code: 1, stderr: "path: "},
		{name: "no command", code: 2, stderr: "usage: path ualist"},
		{name: "judge without a directory", args: []string{"judge"}, code: 2, stderr: "usage: path ualist"},
		{name: "judge -drain of an empty directory", args: []string{"judge", "-drain", t.TempDir()}, code: 1,
			stdout: "active-drain: FAIL\nsetup: open "},
		{name: "judge -x", args: []string{"judge", "-x", t.TempDir()}, code: 2, stderr: "usage: path ualist"},
		{name: "judge of an empty directory", args: []string{"judge", t.TempDir()}, code: 1,
			stdout: "path: FAIL\nsetup: open "},
		{name: "judge -stopped of an M20 stop-relay run", args: []string{"judge", "-stopped", "testdata/stopped"}, stdout: "path-stopped: PASS\n"},
		{name: "judge of an M20 stop-relay run", args: []string{"judge", "testdata/stopped"}, code: 1, stdout: "path: FAIL\n"},
		{name: "judge -stopped of an empty directory", args: []string{"judge", "-stopped", t.TempDir()}, code: 1,
			stdout: "path-stopped: FAIL\nsetup: open "},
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

// M02's run is written for an M01 run only: one that did not start gives
// it its verdict and no judgment. An m02 that is a file fails the judge.
func TestJudgeFormalM02(t *testing.T) {
	for _, tc := range []struct {
		name, caseID string
		m02File      bool
		code         int
		want         string // M02's verdict; "" for no m02 directory
	}{
		{name: "M01", caseID: "M01", code: 1, want: "BLOCKED"},
		{name: "M20", caseID: "M20", code: 1},
		{name: "m02 a file", caseID: "M01", m02File: true, code: 1},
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
			if tc.m02File {
				if err := os.WriteFile(filepath.Join(dir, "m02"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != tc.code {
				t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want %d", code, stdout.String(), stderr.String(), tc.code)
			}
			if tc.m02File {
				if !strings.Contains(stderr.String(), "m02") {
					t.Errorf("judge -formal with m02 a file: stderr %q, want it to name m02", stderr.String())
				}
				return
			}
			if tc.want == "" {
				if _, err := os.Stat(filepath.Join(dir, "m02")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("m02: %v, want no such directory", err)
				}
				return
			}
			m := readRun(t, filepath.Join(dir, "m02"))
			if m.CaseID != "M02" || m.Verdict == nil || m.Verdict.Value != runjson.VerdictValue(tc.want) || len(m.Judgments) != 0 {
				t.Errorf("m02/run.json: case %s, verdict %+v, %d judgments; want M02, %s, none", m.CaseID, m.Verdict, len(m.Judgments), tc.want)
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

// recordRun is a path run with its formal run in call, the Kamailio Pod
// at the call and the other files the G2 record reads, with log as
// Kamailio's log.
func recordRun(t *testing.T, digest, log string) (dir, call string) {
	dir = t.TempDir()
	call = filepath.Join(dir, "call")
	if err := os.CopyFS(dir, os.DirFS("testdata/stopped")); err != nil {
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
	for name, b := range map[string]string{
		"kamailio-pod-at-call.json": `{"metadata": {"name": "kamailio-1", "uid": "u1"},
			"spec": {"containers": [{"name": "executor", "image": "localhost/dra-voip/voip-kamailio-executor:1"}]},
			"status": {"containerStatuses": [{"name": "executor", "containerID": "containerd://c1", "imageID": "` + digest + `"}]}}`,
		"ua.list": "1 10.77.0.21 32 5060\n", "summary/kamailio-kamailio.log": log,
		"setauthorities-at-call.json": `{"items": []}`, "controlterms-at-call.json": `{"items": []}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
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
}

// An M01 run whose Kamailio log is missing is judged INVALID with a G2
// record without counts, and its M02 run, without that record, is
// written all the same.
func TestJudgeFormalUncountedM02(t *testing.T) {
	dir, _ := recordRun(t, "sha256:"+strings.Repeat("7", 64), "")
	if err := os.Remove(filepath.Join(dir, "summary", "kamailio-kamailio.log")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	old := judgeRun
	t.Cleanup(func() { judgeRun = old })
	judgeRun = func(_ string, _ oracle.Params, js []runjson.Judgment, _ []runjson.File, rec *runjson.G2) (runjson.Run, error) {
		r, err := runjson.Decode(bytes.NewReader(b))
		if err != nil {
			return r, err
		}
		j := r.Judgments[0]
		j.ID, j.Kind = "rtcp-1", "rtcp"
		j.MaintenanceSensitive = runjson.Sensitive(j)
		guards := js[slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-kamailio-guards" })]
		r.Judgments, r.G2 = append(r.Judgments, j, guards), rec
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: guards.Reasons}
		return r, nil
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"judge", "-formal", dir}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "INVALID") {
		t.Fatalf("judge -formal = %d, stdout %q, stderr %q; want 1 and INVALID", code, stdout.String(), stderr.String())
	}
	m := readRun(t, filepath.Join(dir, "m02"))
	if m.CaseID != "M02" || m.G2 != nil || len(m.Judgments) != 1 {
		t.Errorf("m02/run.json: case %s, g2 %+v, %d judgments; want M02 without g2 and its rtcp judgment", m.CaseID, m.G2, len(m.Judgments))
	}
}
