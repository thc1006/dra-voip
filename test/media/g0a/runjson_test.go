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

package g0a

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// smokeRun is the evidence of a whole M01 smoke run in a run directory,
// and the directory.
func smokeRun(t *testing.T) (runjson.Run, string) {
	t.Helper()
	dir := evidenceRunDir(t)
	s := withImages(t, dir, captureSession())
	t0 := time.Unix(1764806400, 0).UTC()
	s.Start, s.End = t0.Add(-time.Second), t0.Add(32*time.Second)
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		s.Setup.CfgReads = append(s.Setup.CfgReads, runjson.CfgRead{At: at, Group: "core", Name: "use_dns_failover", Value: "0"},
			runjson.CfgRead{At: at, Group: "tm", Name: "cancel_b_method", Value: "1"})
	}
	rt := &containers.Runtime{Name: "podman", Cmd: func(context.Context, ...string) ([]byte, []byte, error) { return []byte("5.4.2\n"), nil, nil }}
	r, err := Evidence(EvidenceInput{Dir: dir, CaseID: "M01", Topology: topology.G0a(), Call: m01, Session: s, Runtime: rt})
	if err != nil {
		t.Fatal(err)
	}
	r.Smoke = SmokeChecks(append([]Check{RunCheck(nil, s)}, Analyze(dir, topology.G0a(), m01)...))
	return r, dir
}

func TestRunJSONSmoke(t *testing.T) {
	r, dir := smokeRun(t)
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	got, err := runjson.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if got.Verdict != nil || got.Purpose != "smoke" || got.Environment != "g0a-podman" || got.CaseID != "M01" || got.Attempt != 1 ||
		got.RunID != "20251203T235959Z-abcd" || got.Smoke[0] != (runjson.SmokeCheck{Name: "run", OK: true}) {
		t.Errorf("run.json %+v", got)
	}
	if got.Events != (runjson.Events{Calls: 1, NGCommands: got.Events.NGCommands}) || len(got.Resolved.CallIDs) != 1 || got.Resolved.CallIDs[0] != "c1" {
		t.Errorf("events %+v, resolved %+v", got.Events, got.Resolved)
	}
	if len(got.Resolved.RelayPorts) != 2 {
		t.Errorf("relay ports %+v", got.Resolved.RelayPorts)
	}
	for _, p := range got.Resolved.RelayPorts {
		if p.Port < 20000 || p.Port > 20255 || p.Relay != "relay-1" || p.Component != "rtp" {
			t.Errorf("relay port %+v", p)
		}
	}
	for _, f := range got.Files {
		if strings.HasPrefix(string(f.Path), "run.json") {
			t.Errorf("files list %s", f.Path)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "run.json.tmp")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("run.json.tmp: %v", err)
	}
}

func TestRunJSONInvalid(t *testing.T) {
	r, dir := smokeRun(t)
	r.UAs = r.UAs[1:]
	if err := WriteRunJSON(dir, r); err == nil || !strings.Contains(err.Error(), "is not in uas") {
		t.Errorf("WriteRunJSON = %v, want the Validate error", err)
	}
	for _, name := range []string{"run.json", "run.json.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v, want it missing", name, err)
		}
	}
}

func TestRunCheck(t *testing.T) {
	if c := RunCheck(nil, Session{}); c != (Check{Name: "run"}) {
		t.Errorf("RunCheck = %+v", c)
	}
	c := RunCheck(errors.New("start dravoip-g0a-ua-a: exit status 125"), Session{Problems: []string{"image x: build record has ID 1"}})
	if c.Name != "run" || c.Err == nil || !strings.Contains(c.Err.Error(), "exit status 125") || !strings.Contains(c.Err.Error(), "build record") {
		t.Errorf("RunCheck = %+v", c)
	}
	s := SmokeChecks([]Check{c, {Name: "capture drops", Detail: "0 packets dropped by kernel"}})
	if len(s) != 2 || s[0].OK || s[0].Error != strings.ReplaceAll(c.Err.Error(), "\n", "; ") || s[1] != (runjson.SmokeCheck{Name: "capture drops", OK: true, Detail: "0 packets dropped by kernel"}) {
		t.Errorf("SmokeChecks = %+v", s)
	}
}

func TestEvidenceProblems(t *testing.T) {
	r, _ := smokeRun(t)
	if p := EvidenceProblems(r); len(p) > 0 {
		t.Errorf("problems %q of a whole record", p)
	}
	for _, tc := range []struct {
		name   string
		change func(r *runjson.Run)
		want   string
	}{
		{"uas", func(r *runjson.Run) { r.UAs = nil }, "no UA record"},
		{"captures", func(r *runjson.Run) { r.Captures = nil }, "no capture record"},
		{"kamailio", func(r *runjson.Run) { r.Kamailio = nil }, "no Kamailio record"},
	} {
		c := r
		tc.change(&c)
		if p := EvidenceProblems(c); len(p) != 1 || !strings.Contains(p[0], tc.want) {
			t.Errorf("without %s: problems %q, want one naming %q", tc.name, p, tc.want)
		}
	}
}
