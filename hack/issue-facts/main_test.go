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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	testdata   = "../../test/media/runjson/testdata/"
	acceptance = "../../docs/acceptance.md"
)

// failing writes lab-formal with verdict v, changed by mod if not nil, and returns its path.
func failing(t *testing.T, v runjson.Verdict, mod func(r *runjson.Run)) string {
	t.Helper()
	return changed(t, "lab-formal.json", func(r *runjson.Run) {
		*r.Verdict = v
		if v.Value == "FAIL" {
			// A failed run has a failed judgment.
			j := &r.Judgments[0]
			j.Kind, j.Result, j.Reasons, j.MaintenanceSensitive = "sdp", "fail", v.Reasons, false
		}
		if mod != nil {
			mod(r)
		}
	})
}

// changed writes the fixture name changed by mod, valid or not, and
// returns its path.
func changed(t *testing.T, name string, mod func(r *runjson.Run)) string {
	t.Helper()
	data, err := os.ReadFile(testdata + name)
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	mod(&r)
	b, err := json.Marshal(r)
	path := filepath.Join(t.TempDir(), "run.json")
	if err := errors.Join(err, os.WriteFile(path, b, 0o644)); err != nil {
		t.Fatal(err)
	}
	return path
}

// run drafts without the notes on stderr.
func run(args []string) (string, error) { return runTo(args, io.Discard) }

var reasons = []runjson.Reason{"content/sdp: relay-2 is in the SDP of ua-b"}

func draft(t *testing.T, in string, flags ...string) string {
	t.Helper()
	path, err := run(append(append([]string{"-out", t.TempDir(), "-acceptance", acceptance}, flags...), in))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantAll(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in\n%s", w, got)
		}
	}
}

func TestFormalFacts(t *testing.T) {
	got := draft(t, failing(t, runjson.Verdict{Value: "FAIL", Cause: "upstream", Reasons: reasons}, nil))
	wantAll(t, got,
		"### Case\n\nM01\n", "### Stage\n\nG2\n", "### Verdict\n\nFAIL\n", "### Cause\n\nUpstream\n",
		"### Evidence\n\nTODO: link to the evidence bundle of run 20261210T080000Z-9c0d, attempt 3, started 2026-12-10T08:00:00.1Z.\n",
		"- `content/sdp: relay-2 is in the SDP of ua-b`\n",
		"### Environment and versions\n\nEnvironment: lab\n", "Lab commit ", "Kubernetes v1.37.3, containerd 2.1.5, runc 1.3.3, CNI plugins v1.8.0, Flannel v0.27.4\n",
		"Image pjsua sha256:", "Image rtpengine sha256:", "Image kamailio sha256:",
		"Tools: tcpdump 4.99.5, libpcap 1.10.5, Go go1.26.11, container runtime containerd 2.1.5, pjsua 2.18\n",
		"Platform libvirt 11.3.0, QEMU 10.0.2, CPU AMD EPYC 7763 64-Core Processor\n",
		" (localhost/dra-voip/pjsua:2.18), built from upstream 2.18 commit bd4a7189d83d94237b6f42f3b8274664dbe6ff94 with patch sha256:fd7404b8acc793bd8b8585656854b15d601db8aea3753456ddd2e99d0bd1eb0e",
		" (localhost/dra-voip/rtpengine:mr26.0.1.30), built from upstream mr26.0.1.30 commit b72a11e868e8a462c84d1129c0b741b752465639 on docker.io/library/debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0, apt snapshots debian 20261201T000000Z and debian-security 20261201T000000Z\n",
		"6.1.6@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4)\n",
		"Kernel lab-host 6.12.88+deb13-amd64", "Kernel ua-1 6.12.57+deb13-cloud-amd64",
		"ua-a to ua-b senderToRelay: unestimable (`no receiver capture`)\n",
		"ua-a to ua-b endToEnd: unestimable (`no receiver capture`)\n",
		"ua-b to ua-a relayToReceiver: receiver only, gap 1, receiver conflicts 0\n",
		"ua-b to ua-a endToEnd: receiver only, gap 1, receiver conflicts 0\n",
	)
	// The form puts Environment and versions in a code block itself.
	if !strings.HasPrefix(got, "<!-- Facts drafted by hack/issue-facts from run.json. Paste each field into the field of the same name in the failing acceptance case form") || strings.Contains(got, "```") {
		t.Errorf("not a draft to paste field by field:\n%s", got)
	}
	sipp := failing(t, runjson.Verdict{Value: "FAIL", Cause: "upstream", Reasons: reasons}, func(r *runjson.Run) { r.Build.Tools.SIPp = "3.7.3" })
	wantAll(t, draft(t, sipp), ", pjsua 2.18, SIPp 3.7.3\n")
	wantAll(t, draft(t, changed(t, "kind-formal.json", third)),
		"### Verdict\n\nFAIL\n", "### Cause\n\nThis project\n",
		"- `acceptance-limit/resource-slice: no ResourceSlice within 30 s`\n",
		"Tools: tcpdump 4.99.5, libpcap 1.10.5, Go go1.26.11, container runtime containerd 2.1.5\n",
		"Image driver sha256:c773ca314a687bab309d209d502e63a830c74798165a0e05418733cafbab493d (localhost/dra-voip/driver:dev), built from upstream 0.1.0 commit f910a2af2691b61e6b304748caa2f34c59b28365fdbc79a8b033acaa17593a7f on docker.io/library/debian:trixie-slim@sha256:",
		"Feature gates DRAPartitionableDevices=true\n",
		"Kubernetes v1.37.3, containerd 2.1.5, runc 1.3.3, Helm chart dra-voip-0.1.0\n",
	)
}

// third makes a run the third attempt of its case.
func third(r *runjson.Run) { r.Attempt = 3 }

// TestCaseVerdict checks that a draft has the verdict of the case, which
// one run may not have yet.
func TestCaseVerdict(t *testing.T) {
	void := []runjson.Rerun{{RunID: "20261209T080000Z-4b5c", Category: "void-or-invalid", Reasons: []runjson.Reason{"execution/pjsua: exited with 1"}}}
	maintenance := []runjson.Rerun{{RunID: "20261209T080000Z-4b5c", Category: "maintenance", Reasons: []runjson.Reason{"maintenance/host: host restarted"}}}
	environment := []runjson.Rerun{{RunID: "20261209T080000Z-4b5c", Category: "environment", Reasons: []runjson.Reason{"environment-assumption/clock: chronyd stepped the clock"}}}
	for _, tc := range []struct {
		v       runjson.Verdict
		attempt int
		reruns  []runjson.Rerun
		want    string
	}{
		{runjson.Verdict{Value: "FAIL", Cause: "project"}, 1, nil, "all three runs fail, and this is attempt 1"},
		{runjson.Verdict{Value: "FAIL", Cause: "unknown"}, 2, void, "all three runs fail, and this is attempt 2"},
		{runjson.Verdict{Value: "FAIL", Cause: "upstream"}, 3, nil, ""},
		{runjson.Verdict{Value: "INVALID", Cause: "unknown"}, 1, nil, "and so was its rerun, but this run replaces no voided"},
		{runjson.Verdict{Value: "INVALID", Cause: "project"}, 1, maintenance, "replaces no voided or invalid run"},
		{runjson.Verdict{Value: "INVALID", Cause: "unknown"}, 2, environment, "replaces no voided or invalid run"},
		{runjson.Verdict{Value: "INVALID", Cause: "unknown"}, 1, void, ""},
		{runjson.Verdict{Value: "INVALID", Cause: "environment"}, 1, nil, ""},
	} {
		tc.v.Reasons = reasons
		in := failing(t, tc.v, func(r *runjson.Run) { r.Attempt, r.Reruns = tc.attempt, tc.reruns })
		dir := t.TempDir()
		_, err := run([]string{"-out", dir, "-acceptance", acceptance, in})
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s, attempt %d, reruns %v: err = %v", tc.v.Value, tc.v.Cause, tc.attempt, tc.reruns, err)
		}
		if names, _ := os.ReadDir(dir); (len(names) == 1) != (tc.want == "") {
			t.Errorf("%s %s, attempt %d: wrote %v", tc.v.Value, tc.v.Cause, tc.attempt, names)
		}
	}
}

// TestFailAssumes checks that a FAIL draft and its output say that the
// other two attempts were not read.
func TestFailAssumes(t *testing.T) {
	const note = "assumes that attempts 1 and 2 of the case failed too"
	for v, want := range map[runjson.VerdictValue]bool{"FAIL": true, "INVALID": false} {
		in := failing(t, runjson.Verdict{Value: v, Cause: "unknown", Reasons: reasons}, nil)
		var out, errOut bytes.Buffer
		if code := cli([]string{"-out", t.TempDir(), "-acceptance", acceptance, in}, &out, &errOut); code != 0 {
			t.Fatalf("%s: exit %d, %s", v, code, errOut.String())
		}
		b, err := os.ReadFile(strings.TrimSpace(out.String()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), note) != want || strings.Contains(errOut.String(), note) != want {
			t.Errorf("%s: stderr %q, draft\n%s", v, errOut.String(), b)
		}
		// The stderr of one call is not where a later call writes.
		if _, err := run([]string{"-out", t.TempDir(), "-acceptance", acceptance, in}); err != nil || strings.Count(errOut.String(), note) > 1 {
			t.Errorf("%s: err %v, stderr of the earlier call %q", v, err, errOut.String())
		}
	}
}

// TestAttempts checks that -attempt takes failing runs of attempts 1 and
// 2 of the series, and that the draft then assumes nothing.
func TestAttempts(t *testing.T) {
	fail := runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}
	attempt := func(n int, v runjson.Verdict, mod func(r *runjson.Run)) string {
		return failing(t, v, func(r *runjson.Run) {
			r.RunID = runjson.RunID(fmt.Sprintf("20261207T080000Z-0aa%d", n))
			earlier(r)
			r.Attempt = n
			if mod != nil {
				mod(r)
			}
		})
	}
	in, one, two := failing(t, fail, nil), attempt(1, fail, nil), attempt(2, fail, nil)
	var out, errOut bytes.Buffer
	if code := cli([]string{"-out", t.TempDir(), "-acceptance", acceptance, "-attempt", one, "-attempt", two, in}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, %s", code, errOut.String())
	}
	if b, err := os.ReadFile(strings.TrimSpace(out.String())); err != nil || strings.Contains(string(b), "assumes") || errOut.Len() > 0 {
		t.Errorf("err %v, stderr %q, draft\n%s", err, errOut.String(), b)
	}
	invalid := runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: reasons}
	for _, tc := range []struct {
		name, in string
		attempts []string
		want     string
	}{
		{"one only", in, []string{one}, "attempt 1 and one of attempt 2"},
		{"twice", in, []string{one, one, two}, "attempt 1 again"},
		{"attempt 3", in, []string{one, in}, "attempt 3, not 1 or 2"},
		{"invalid", in, []string{one, attempt(2, invalid, nil)}, "verdict INVALID"},
		{"other series", in, []string{one, attempt(2, fail, func(r *runjson.Run) { r.Series = 2 })}, "not of series 1 of M01"},
		{"diagnostic", in, []string{one, attempt(2, fail, func(r *runjson.Run) { r.Role, r.Series, r.Diagnoses = "diagnostic", 2, 1 })}, "not a formal round"},
		{"not FAIL", failing(t, invalid, nil), []string{one, two}, "-attempt is for a FAIL"},
	} {
		args := []string{"-out", t.TempDir(), "-acceptance", acceptance}
		for _, a := range tc.attempts {
			args = append(args, "-attempt", a)
		}
		if _, err := run(append(args, tc.in)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
		if names, _ := os.ReadDir(args[1]); len(names) > 0 {
			t.Errorf("%s: wrote %v", tc.name, names)
		}
	}
}

// TestObservedSize checks that Observed result stays short with many
// calls, and that a draft GitHub would refuse is not written.
func TestObservedSize(t *testing.T) {
	data, err := os.ReadFile(testdata + "lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r.Verdict = &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: reasons}
	side := &runjson.Side{Packets: 3000}
	clean := runjson.LossResult{Denominator: 3000, Sender: side, Receiver: side}
	lossy := clean
	lossy.Lost = 2
	r.Directions = nil
	for i := range 4000 {
		d := runjson.Direction{CallID: "c@ua-a", From: "ua-a", To: "ua-b", Loss: runjson.DirectionLoss{SenderToRelay: clean, RelayToReceiver: clean, EndToEnd: clean}}
		if i%2 == 0 {
			d.Loss.EndToEnd = lossy
		}
		r.Directions = append(r.Directions, d)
	}
	got, err := facts(r, r, "G2", "FAIL", "Unknown", "")
	if err != nil {
		t.Fatal(err)
	}
	observed := got[strings.Index(got, "### Observed result"):strings.Index(got, "### Cause")]
	if strings.Contains(observed, "lost 0/") || strings.Count(observed, "\n- ") != 41 || !strings.Contains(observed, "\n- and 1961 more, in the evidence bundle\n") {
		t.Errorf("%d characters, Observed result:\n%s", len(got), observed)
	}
	r.Verdict.Reasons = []runjson.Reason{runjson.Reason("content/sdp: " + strings.Repeat("x", 65536))}
	if _, err := facts(r, r, "G2", "FAIL", "Unknown", ""); err == nil || !strings.Contains(err.Error(), "65536") {
		t.Errorf("long reason: err = %v", err)
	}
}

func TestLossLine(t *testing.T) {
	side := &runjson.Side{Packets: 2999}
	for _, tc := range []struct {
		l    runjson.LossResult
		want string
	}{
		{runjson.LossResult{Unestimable: "one capture point"}, "unestimable (`one capture point`)"},
		{runjson.LossResult{Unestimable: "unestimable: sender capture has sequence number conflicts (2)"}, "unestimable (`sender capture has sequence number conflicts (2)`)"},
		{runjson.LossResult{ReceiverOnly: true, Gap: 1, Receiver: side}, "receiver only, gap 1, receiver conflicts 0"},
		{runjson.LossResult{Lost: 2, Denominator: 3000, Sender: side, Receiver: &runjson.Side{Packets: 2998, Conflicts: 4}}, "lost 2/3000, extra 0, receiver conflicts 4"},
	} {
		if got := loss(tc.l); got != tc.want {
			t.Errorf("loss = %q, want %q", got, tc.want)
		}
	}
}

func TestVerdictMapping(t *testing.T) {
	for _, tc := range []struct {
		v                 runjson.Verdict
		verdict, cause, e string
	}{
		{runjson.Verdict{Value: "FAIL", Cause: "project"}, "FAIL", "This project", ""},
		{runjson.Verdict{Value: "FAIL", Cause: "upstream"}, "FAIL", "Upstream", ""},
		{runjson.Verdict{Value: "FAIL", Cause: "unknown"}, "FAIL", "Unknown", ""},
		{runjson.Verdict{Value: "FAIL", Cause: "environment"}, "", "", "does not have"},
		{runjson.Verdict{Value: "INVALID", Cause: "unknown"}, "INVALID", "Unknown", ""},
		{runjson.Verdict{Value: "INVALID", Cause: "project"}, "INVALID", "This project", ""},
		{runjson.Verdict{Value: "INVALID", Cause: "upstream"}, "INVALID", "Upstream", ""},
		{runjson.Verdict{Value: "INVALID", Cause: "environment"}, "INVALID", "Environment", ""},
		{runjson.Verdict{Value: "PASS"}, "", "", "no issue"},
		{runjson.Verdict{Value: "BLOCKED", Cause: "environment"}, "", "", "feature request"},
	} {
		verdict, cause, err := formFields(tc.v)
		if verdict != tc.verdict || cause != tc.cause || (err == nil) != (tc.e == "") || err != nil && !strings.Contains(err.Error(), tc.e) {
			t.Errorf("%s %s: %q, %q, %v", tc.v.Value, tc.v.Cause, verdict, cause, err)
		}
	}
}

// TestFormOptions checks that the Verdict and Cause options of the issue
// form are the strings in formCauses, no more and no fewer.
func TestFormOptions(t *testing.T) {
	b, err := os.ReadFile("../../.github/ISSUE_TEMPLATE/failing-acceptance-case.yml")
	if err != nil {
		t.Fatal(err)
	}
	options := regexp.MustCompile(`id: (verdict|cause)\n(?:    .*\n)*?      options:\n((?:        - .*\n)+)`)
	var form, ours []string
	for _, m := range options.FindAllStringSubmatch(string(b), -1) {
		for o := range strings.Lines(m[2]) {
			form = append(form, m[1]+": "+strings.TrimSpace(strings.TrimPrefix(o, "        - ")))
		}
	}
	for v, causes := range formCauses {
		ours = append(ours, "verdict: "+string(v))
		for _, c := range causes {
			ours = append(ours, "cause: "+c)
		}
	}
	if f, o := slices.Sorted(slices.Values(form)), slices.Compact(slices.Sorted(slices.Values(ours))); !slices.Equal(f, o) {
		t.Errorf("the form has %q, but issue-facts writes %q", f, o)
	}
}

func TestRefuses(t *testing.T) {
	env := filepath.Join(t.TempDir(), "run.json")
	data, _ := os.ReadFile(testdata + "lab-formal.json")
	_ = os.WriteFile(env, bytes.Replace(data, []byte(`"value": "PASS"`), []byte(`"value": "FAIL", "cause": "environment", "reasons": ["content/x: y"]`), 1), 0o644)
	for in, want := range map[string]string{
		testdata + "g0a-smoke.json":    "a smoke run; only formal runs",
		testdata + "g0a-baseline.json": "a baseline run; only formal runs",
		testdata + "lab-formal.json":   "PASS",
		env:                            "recorded as INVALID",
	} {
		dir := t.TempDir()
		if _, err := run([]string{"-out", dir, "-acceptance", acceptance, in}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", in, err)
		}
		if names, _ := os.ReadDir(dir); len(names) > 0 {
			t.Errorf("%s: wrote %v", in, names)
		}
	}
}

// TestRefusesDiagnostic checks that a diagnostic rerun, which sets no
// verdict, gives no draft, given as the run or with -first.
func TestRefusesDiagnostic(t *testing.T) {
	fail := runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: reasons}
	diagnostic := func(r *runjson.Run) { r.Role, r.Series, r.Diagnoses = "diagnostic", 2, 1 }
	in := failing(t, fail, diagnostic)
	var out, errOut bytes.Buffer
	dir := t.TempDir()
	if code := cli([]string{"-out", dir, "-acceptance", acceptance, in}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "diagnostic") {
		t.Errorf("exit %d, stderr %q", code, errOut.String())
	}
	older := failing(t, fail, func(r *runjson.Run) {
		r.RunID = "20261207T080000Z-0aa1"
		earlier(r)
		diagnostic(r)
	})
	dir2 := t.TempDir()
	if _, err := run([]string{"-out", dir2, "-acceptance", acceptance, "-first", older, failing(t, fail, nil)}); err == nil || !strings.Contains(err.Error(), "diagnostic") {
		t.Errorf("-first of a diagnostic run: err = %v", err)
	}
	for _, d := range []string{dir, dir2} {
		if names, _ := os.ReadDir(d); len(names) > 0 {
			t.Errorf("wrote %v", names)
		}
	}
}

func TestOutFlag(t *testing.T) {
	dir := t.TempDir()
	in := failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}, nil)
	if _, err := run([]string{"-acceptance", acceptance, in}); err == nil || !strings.Contains(err.Error(), "-out") {
		t.Errorf("no -out: err = %v", err)
	}
	if _, err := run([]string{"-out", dir, "-acceptance", acceptance, in, in}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("two runs: err = %v", err)
	}
	if _, err := run([]string{"-out", filepath.Join(dir, "missing"), "-acceptance", acceptance, in}); err == nil {
		t.Error("missing -out directory: no error")
	}
	path, err := run([]string{"-out", dir, "-acceptance", acceptance, in})
	if err != nil || filepath.Base(path) != "M01-20261210T080000Z-9c0d.md" {
		t.Fatalf("path %q, err %v", path, err)
	}
	if err := os.WriteFile(path, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run([]string{"-out", dir, "-acceptance", acceptance, in}); err == nil {
		t.Error("existing file: no error")
	}
	if b, _ := os.ReadFile(path); string(b) != "edited" {
		t.Errorf("overwrote the existing file: %q", b)
	}
}

func TestHelpAndSize(t *testing.T) {
	var out, errOut bytes.Buffer
	// The draft copies free text from run.json, which may name the host.
	if code := cli([]string{"-h"}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "usage: issue-facts -out DIR") || !strings.Contains(out.String(), "hack/verify-evidence-mask.sh DIR") {
		t.Errorf("-h: exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	in, err := os.ReadFile(failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}, nil))
	if err != nil {
		t.Fatal(err)
	}
	// The limit is written out here, so that the test also holds maxSize.
	// Spaces after the object keep the file a valid run.json.
	for size, want := range map[int]string{4 << 20: "", 4<<20 + 1: "too large"} {
		path := filepath.Join(t.TempDir(), "run.json")
		if err := os.WriteFile(path, append(bytes.Clone(in), bytes.Repeat([]byte(" "), size-len(in))...), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		_, err := run([]string{"-out", dir, "-acceptance", acceptance, path})
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%d bytes: err = %v", size, err)
		}
		if names, _ := os.ReadDir(dir); (len(names) == 1) != (want == "") {
			t.Errorf("%d bytes: wrote %v", size, names)
		}
	}
}

func TestNoNetwork(t *testing.T) {
	// -buildvcs=false: go list fails where git cannot read the tree's .git.
	out, err := exec.Command("go", "list", "-buildvcs=false", "-deps", ".").Output()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		t.Fatalf("%v: %s", err, ee.Stderr)
	} else if err != nil {
		t.Fatal(err)
	}
	if deps := strings.Fields(string(out)); len(deps) < 10 || slices.Contains(deps, "net") || slices.Contains(deps, "net/http") {
		t.Errorf("deps: %v", deps)
	}
}

// shift moves every time in v by d.
func shift(v reflect.Value, d time.Duration) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			shift(v.Elem(), d)
		}
	case reflect.Slice:
		for i := range v.Len() {
			shift(v.Index(i), d)
		}
	case reflect.Struct:
		if t, ok := v.Interface().(time.Time); ok {
			v.Set(reflect.ValueOf(t.Add(d)))
			return
		}
		for i := range v.NumField() {
			shift(v.Field(i), d)
		}
	}
}

func TestFirstFailure(t *testing.T) {
	fail := runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}
	in := failing(t, fail, nil)
	// lab-formal is attempt 3 and replaces a voided run.
	wantAll(t, draft(t, in), "### Failing since\n\nTODO: Not given. Run 20261210T080000Z-9c0d is attempt 3 of the case and replaces run 20261209T080000Z-4b5c, and FAIL means that the earlier attempts failed too. Draft again with -first and the run.json of the first run that failed.\n")
	wantAll(t, draft(t, failing(t, fail, func(r *runjson.Run) { r.Reruns = nil })), "\n\nTODO: Not given. Run 20261210T080000Z-9c0d is attempt 3 of the case, and FAIL means")
	env := runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: reasons}
	for attempt, want := range map[int]string{1: ", run 20261210T080000Z-9c0d on 2026-12-10, first seen in this run.\n", 2: "TODO: Not given. Run 20261210T080000Z-9c0d is attempt 2 of the case. If no earlier run of the case failed or was voided, this run is the first: Test commit `"} {
		wantAll(t, draft(t, failing(t, env, func(r *runjson.Run) { r.Attempt, r.Reruns = attempt, nil })), want)
	}
	// The voided run it replaces did not pass either.
	wantAll(t, draft(t, failing(t, env, func(r *runjson.Run) { r.Attempt = 1 })), "TODO: Not given. Run 20261210T080000Z-9c0d is attempt 1 of the case and replaces run 20261209T080000Z-4b5c, which did not pass either. Draft again with -first and the run.json of the first run that did not pass.\n")
	environment := func(r *runjson.Run) { r.Attempt, r.Reruns[0].Category = 2, "environment" }
	wantAll(t, draft(t, failing(t, env, environment)), "is attempt 2 of the case and replaces run 20261209T080000Z-4b5c, which did not pass either.")
	maintenance := func(r *runjson.Run) { r.Attempt, r.Reruns[0].Category = 1, "maintenance" }
	wantAll(t, draft(t, failing(t, env, maintenance)), "TODO: Not given. Run 20261210T080000Z-9c0d is attempt 1 of the case and replaces run 20261209T080000Z-4b5c. If no earlier run of the case failed or was voided, this run is the first: Test commit `", ", run 20261210T080000Z-9c0d on 2026-12-10. Otherwise draft again with -first.\n")
	older := failing(t, fail, func(r *runjson.Run) {
		r.RunID, r.Commits.Test = "20261207T080000Z-0aa1", runjson.Commit(strings.Repeat("c", 64))
		earlier(r)
	})
	want := "Test commit `" + strings.Repeat("c", 64) + "`, run 20261207T080000Z-0aa1 on 2026-12-07.\n"
	// Evidence is still this run.
	wantAll(t, draft(t, in, "-first", older), want, "TODO: link to the evidence bundle of run 20261210T080000Z-9c0d, attempt 3, started 2026-12-10T08:00:00.1Z.\n")
	dir := t.TempDir()
	if _, err := run([]string{"-out", dir, "-acceptance", acceptance, "-first", testdata + "kind-formal.json", in}); err == nil || !strings.Contains(err.Error(), "D01") {
		t.Errorf("-first of another case: err = %v", err)
	}
	if _, err := run([]string{"-out", dir, "-acceptance", acceptance, "-first", testdata + "lab-formal.json", in}); err == nil || !strings.Contains(err.Error(), "PASS") {
		t.Errorf("-first of a run that passed: err = %v", err)
	}
	if names, _ := os.ReadDir(dir); len(names) > 0 {
		t.Errorf("wrote %v", names)
	}
}

// earlier moves lab-formal and the times in it three days back, with no
// reruns.
func earlier(r *runjson.Run) {
	r.Reruns = nil
	shift(reflect.ValueOf(r).Elem(), -72*time.Hour)
}

// TestDirty checks that a draft says when a test commit had uncommitted
// changes and so may not give the same result again.
func TestDirty(t *testing.T) {
	fail := runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}
	dirty := func(r *runjson.Run) { r.Commits.TestDirty = true }
	env := runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: reasons}
	got := draft(t, failing(t, env, func(r *runjson.Run) { dirty(r); r.Attempt, r.Reruns = 1, nil }))
	wantAll(t, got, "` (worktree had uncommitted changes), run 20261210T080000Z-9c0d on 2026-12-10, first seen", " (worktree had uncommitted changes), analyzer commit ")
	older := failing(t, fail, func(r *runjson.Run) {
		dirty(r)
		r.RunID = "20261207T080000Z-0aa1"
		earlier(r)
	})
	got = draft(t, failing(t, fail, nil), "-first", older)
	wantAll(t, got, "` (worktree had uncommitted changes), run 20261207T080000Z-0aa1 on 2026-12-07.\n")
	if strings.Count(got, "uncommitted") != 1 {
		t.Errorf("this run had no uncommitted changes:\n%s", got)
	}
}

// TestUnsafeText checks that no value from run.json can end its line in
// the draft or hide text.
func TestUnsafeText(t *testing.T) {
	// Reasons are ASCII, so the other characters go in a kernel release.
	release := func(s string) func(r *runjson.Run) {
		return func(r *runjson.Run) {
			// The lab host's release, wherever run.json gives it.
			k := &r.Lab.KernelState
			r.Build.Kernels[0].Release, k.Declared.Releases[0].Release = s, s
			k.Before[0].Release, k.After[0].Release = s, s
		}
	}
	for _, tc := range []struct {
		want string
		mod  func(r *runjson.Run)
	}{
		{"U+000D", release("6.12\r### Cause\r\rUpstream\r\r### Steps to reproduce")},
		{"U+202E", release("6.12 \u202eb-au fo PDS\u202c ok")},
		{"U+0000", release("6.12\x00bc d")},
		{"U+0085", release("6.12\u0085### Cause")},
		{"U+2028", release("6.12\u2028b")},
		{"U+2029", release("6.12\u2029### Cause")},
		{"U+200B", release("6.12 @\u200bmention")},
		{"U+000A", callID("x\n\n### Cause\n\nUpstream\n\n<!--")},
		{"U+0009", func(r *runjson.Run) { r.Build.Tools.Pjsua = "2.18\t" }},
		{"U+000A", func(r *runjson.Run) { r.Build.Tools.Pjsua = "2.18\n```\n\n### Cause\n\nUpstream\n\n```text" }},
		{"U+000A", func(r *runjson.Run) { r.Build.Kubernetes.Version = "v1.37.3\n```\n# Hi" }},
		{"U+000A", func(r *runjson.Run) { r.Directions[0].Loss.SenderToRelay.Unestimable = "x\n\n### Cause\n\nUpstream" }},
	} {
		in := failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}, tc.mod)
		dir := t.TempDir()
		if _, err := run([]string{"-out", dir, "-acceptance", acceptance, in}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %s: err = %v", tc.want, err)
		}
		if names, _ := os.ReadDir(dir); len(names) > 0 {
			t.Errorf("want %s: wrote %v", tc.want, names)
		}
	}
}

// Decode now refuses these characters first, so printable is checked on
// its own.
func TestPrintable(t *testing.T) {
	for _, c := range "\r\x00\t\n\u0085\u202e\u2028\u2029\u200b" {
		if err := printable("6.12" + string(c) + "b"); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%U", c)) {
			t.Errorf("%U: err = %v", c, err)
		}
	}
	if err := printable("6.12.88+deb13-amd64 µs"); err != nil {
		t.Errorf("plain text: %v", err)
	}
}

// callID gives the call of lab-formal the Call-ID id.
func callID(id string) func(r *runjson.Run) {
	return func(r *runjson.Run) {
		r.Resolved.CallIDs[0], r.Directions[0].CallID, r.Directions[1].CallID = id, id, id
		for _, j := range r.Judgments {
			j.Direction.CallID = id
		}
	}
}

// TestCodeSpans checks that the text from run.json in the Markdown fields
// is code, where GitHub neither renders it nor mentions anyone.
func TestCodeSpans(t *testing.T) {
	v := runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: []runjson.Reason{
		"content/sdp: ping @kubernetes/sig-network-leads <!-- hidden",
		"content/sdp: a `b` c`",
	}}
	got := draft(t, failing(t, v, func(r *runjson.Run) {
		callID("`*x*`@ua-a")(r)
		r.Directions[0].Loss.SenderToRelay.Unestimable = "no <b>receiver</b> capture"
	}))
	wantAll(t, got,
		"\n- `content/sdp: ping @kubernetes/sig-network-leads <!-- hidden`\n",
		"\n- `` content/sdp: a `b` c` ``\n",
		"\n- `` `*x*`@ua-a `` ua-a to ua-b senderToRelay: unestimable (`no <b>receiver</b> capture`)\n",
	)
}

func TestCheckFirst(t *testing.T) {
	r := runjson.Run{CaseID: "M01", Purpose: "formal", Environment: "lab", Start: time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), Verdict: &runjson.Verdict{Value: "FAIL"}}
	verdict := func(v runjson.VerdictValue, c ...runjson.Cause) func(f *runjson.Run) {
		return func(f *runjson.Run) { f.Verdict = &runjson.Verdict{Value: v, Cause: append(c, "")[0]} }
	}
	for _, tc := range []struct {
		mod  func(f *runjson.Run)
		want string
	}{
		{func(f *runjson.Run) {}, ""},
		{verdict("INVALID"), ""},
		{verdict("INVALID", "project"), ""},
		{verdict("INVALID", "environment"), "traced to the environment"},
		{verdict("PASS"), "PASS"},
		{verdict("BLOCKED"), "BLOCKED"},
		{func(f *runjson.Run) { f.Purpose = "smoke" }, "smoke"},
		{func(f *runjson.Run) { f.CaseID = "M02" }, "M02"},
		{func(f *runjson.Run) { f.Environment = "kind" }, "kind"},
		{func(f *runjson.Run) { f.Start = r.Start }, "not before"},
	} {
		first := r
		first.Start, first.Verdict = r.Start.Add(-time.Hour), &runjson.Verdict{Value: "FAIL"}
		tc.mod(&first)
		if err := checkFirst(r, first); (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q: err = %v", tc.want, err)
		}
	}
	// An INVALID case may have failed first for the same reason.
	first := r
	first.Start, first.Verdict = r.Start.Add(-time.Hour), &runjson.Verdict{Value: "INVALID", Cause: "environment"}
	r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment"}
	if err := checkFirst(r, first); err != nil {
		t.Errorf("INVALID after INVALID: %v", err)
	}
}

func TestStage(t *testing.T) {
	wantAll(t, draft(t, changed(t, "kind-formal.json", third)), "### Stage\n\nG1\n")
	in := failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}, nil)
	head := "| Case | Stage | Core | Formal environment |\n|---|---|---|---|\n"
	for name, tc := range map[string]struct{ table, want string }{
		"real":          {"", "### Stage\n\nG2\n"},
		"reordered":     {"| Formal environment | Core | Stage | Case |\n|:--|---|--:|---|\n| lab | Yes | G3 | M01 |\n", "### Stage\n\nG3\n"},
		"prose":         {"Note: | M01 | was moved, see below |\n" + head + "| D01 | G1 | Yes | kind |\n", "no row for M01"},
		"other table":   {"| Case | Meaning |\n|---|---|\n| M01 | G2 |\n\n" + head + "| D01 | G1 | Yes | kind |\n", "no row for M01"},
		"no case table": {"| Case | Stage | Core |\n|---|---|---|\n| M01 | G2 | Yes |\n", "no table with the columns Case, Stage and Formal environment"},
		"unknown case":  {head + "| D01 | G1 | Yes | kind |\n", "no row for M01"},
		"linked case":   {head + "| [M01](cases/g2.md#m01) | G2 | Yes | lab |\n", "### Stage\n\nG2\n"},
		"open link":     {head + "| [M01](cases/g2.md | G2 | Yes | lab |\n", "no row for M01"},
		"no bracket":    {head + "| xM01](cases/g2.md) | G2 | Yes | lab |\n", "no row for M01"},
		"text after":    {head + "| [M01](cases/g2.md) x | G2 | Yes | lab |\n", "no row for M01"},
		"paren after":   {head + "| [M01](cases/g2.md) x (y) | G2 | Yes | lab |\n", "no row for M01"},
		"two links":     {head + "| [M01](cases/g2.md) [M02](cases/g2.md) | G2 | Yes | lab |\n", "no row for M01"},
		"stage G9":      {head + "| M01 | G9 | Yes | lab |\n", `stage "G9"`},
		"two rows":      {head + "| M01 | G2 | Yes | lab |\n| M01 | G3 | Yes | lab |\n", "two rows for M01"},
		"short row":     {head + "| D01 | G1 |\n| M01 | G2 | Yes | lab |\n", "has 2 cells, not 4"},
		"long row":      {head + "| M01 | G2 | Yes | lab | x |\n", "has 5 cells, not 4"},
	} {
		t.Run(name, func(t *testing.T) { stage(t, in, tc.table, tc.want) })
	}
	if _, err := run([]string{"-out", t.TempDir(), in}); err == nil || !strings.Contains(err.Error(), "-acceptance") {
		t.Errorf("no -acceptance: err = %v", err)
	}
}

func TestFormalEnvironment(t *testing.T) {
	fail := runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}
	for _, tc := range []struct {
		in, table, want string
	}{
		{changed(t, "kind-formal.json", func(r *runjson.Run) { r.CaseID, r.Attempt = "M01", 3 }), "", "ran in kind, but the formal environment of M01 is lab"},
		{failing(t, fail, func(r *runjson.Run) { r.CaseID = "K01" }), "", "ran in lab, but the formal environment of K01 is kind"},
		{failing(t, fail, func(r *runjson.Run) { r.CaseID = "M09-P2" }), "", "### Stage\n\nG4\n"},
		{failing(t, fail, nil), "| Case | Stage | Formal environment |\n|---|---|---|\n| M01 | G2 | kind and lab |\n", "### Stage\n\nG2\n"},
		{failing(t, fail, nil), "| Case | Stage | Formal environment |\n|---|---|---|\n| M01 | G2 | laboratory |\n", "formal environment of M01 is laboratory"},
	} {
		stage(t, tc.in, tc.table, tc.want)
	}
}

// stage drafts in with the case table table, docs/acceptance.md if
// empty, and checks the draft or the error for want.
func stage(t *testing.T, in, table, want string) {
	t.Helper()
	path := acceptance
	if table != "" {
		path = filepath.Join(t.TempDir(), "acceptance.md")
		if err := os.WriteFile(path, []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	out, err := run([]string{"-out", dir, "-acceptance", path, in})
	if strings.HasPrefix(want, "###") {
		if b, _ := os.ReadFile(out); err != nil || !strings.Contains(string(b), want) {
			t.Errorf("err = %v, draft\n%s", err, b)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
	if names, _ := os.ReadDir(dir); len(names) > 0 {
		t.Errorf("wrote %v", names)
	}
}

func TestTableSize(t *testing.T) {
	in := failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}, nil)
	dir := t.TempDir()
	if _, err := run([]string{"-out", dir, "-acceptance", "/dev/zero", in}); err == nil || !strings.Contains(err.Error(), "too large for docs/acceptance.md") {
		t.Errorf("err = %v", err)
	}
	if names, _ := os.ReadDir(dir); len(names) > 0 {
		t.Errorf("wrote %v", names)
	}
}

// faulty is a draft whose write stops halfway with an error, or whose
// close reports one after all was written.
type faulty struct {
	io.WriteCloser
	failWrite bool
}

func (f faulty) Write(p []byte) (int, error) {
	if !f.failWrite {
		return f.WriteCloser.Write(p)
	}
	n, _ := f.WriteCloser.Write(p[:len(p)/2])
	return n, errors.New("no space left on device")
}

func (f faulty) Close() error {
	if err := f.WriteCloser.Close(); err != nil || f.failWrite {
		return err
	}
	return errors.New("input/output error")
}

func TestFailedDraftIsRemoved(t *testing.T) {
	create := openDraft
	t.Cleanup(func() { openDraft = create })
	in := failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons}, nil)
	for failWrite, want := range map[bool]string{true: "no space left", false: "input/output error"} {
		openDraft = func(path string) (io.WriteCloser, error) {
			f, err := create(path)
			return faulty{f, failWrite}, err
		}
		dir := t.TempDir()
		if _, err := run([]string{"-out", dir, "-acceptance", acceptance, in}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q: err = %v", want, err)
		}
		if names, _ := os.ReadDir(dir); len(names) > 0 {
			t.Errorf("want %q: left %v", want, names)
		}
		openDraft = create
		if _, err := run([]string{"-out", dir, "-acceptance", acceptance, in}); err != nil {
			t.Errorf("next attempt: %v", err)
		}
	}
}
