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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

const testdata = "../../test/media/runjson/testdata/"

// failing writes lab-formal with verdict v and returns its path.
func failing(t *testing.T, v runjson.Verdict) string {
	t.Helper()
	data, err := os.ReadFile(testdata + "lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	*r.Verdict = v
	var b bytes.Buffer
	path := filepath.Join(t.TempDir(), "run.json")
	if err := errors.Join(r.Encode(&b), os.WriteFile(path, b.Bytes(), 0o644)); err != nil {
		t.Fatal(err)
	}
	return path
}

var reasons = []runjson.Reason{"content/sdp: relay-2 is in the SDP of ua-b"}

func draft(t *testing.T, in string, flags ...string) string {
	t.Helper()
	path, err := run(append(append([]string{"-out", t.TempDir()}, flags...), in))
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
	got := draft(t, failing(t, runjson.Verdict{Value: "FAIL", Cause: "upstream", Reasons: reasons}))
	wantAll(t, got,
		"### Case\n\nM01\n", "### Verdict\n\nFAIL\n", "### Cause\n\nUpstream\n",
		"Run 20261210T080000Z-9c0d, attempt 3, started 2026-12-10T08:00:00.1Z",
		"- content/sdp: relay-2 is in the SDP of ua-b\n",
		"Environment: lab\n", "Lab commit ", "Kubernetes v1.37.3, containerd 2.1.5, runc 1.3.3\n",
		"Image pjsua sha256:", "Image rtpengine sha256:", "Image kamailio sha256:",
		"Tools: tcpdump 4.99.5, libpcap 1.10.5, go1.26.11, containerd 2.1.5, pjsua 2.18\n",
		"Kernel lab-host 6.12.88+deb13-amd64", "Kernel ua-1 6.12.57+deb13-cloud-amd64",
		"ua-a to ua-b senderToRelay: unestimable (no receiver capture)\n",
		"ua-a to ua-b endToEnd: unestimable (no receiver capture)\n",
		"ua-b to ua-a relayToReceiver: receiver only, gap 1, receiver conflicts 0\n",
		"ua-b to ua-a endToEnd: receiver only, gap 1, receiver conflicts 0\n",
	)
	wantAll(t, draft(t, testdata+"kind-formal.json"),
		"### Verdict\n\nFAIL\n", "### Cause\n\nThis project\n",
		"- acceptance-limit/resource-slice: no ResourceSlice within 30 s\n",
		"Tools: tcpdump 4.99.5, libpcap 1.10.5, go1.26.11, containerd 2.1.5\n",
	)
}

func TestLossLine(t *testing.T) {
	side := &runjson.Side{Packets: 2999}
	for _, tc := range []struct {
		l    runjson.LossResult
		want string
	}{
		{runjson.LossResult{Unestimable: "one capture point"}, "unestimable (one capture point)"},
		{runjson.LossResult{Unestimable: "unestimable: sender capture has sequence number conflicts (2)"}, "unestimable (sender capture has sequence number conflicts (2))"},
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
		testdata + "g0a-smoke.json":    "#36",
		testdata + "g0a-baseline.json": "#36",
		testdata + "lab-formal.json":   "PASS",
		env:                            "recorded as INVALID",
	} {
		dir := t.TempDir()
		if _, err := run([]string{"-out", dir, in}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", in, err)
		}
		if names, _ := os.ReadDir(dir); len(names) > 0 {
			t.Errorf("%s: wrote %v", in, names)
		}
	}
}

func TestOutFlag(t *testing.T) {
	dir := t.TempDir()
	in := failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons})
	if _, err := run([]string{in}); err == nil || !strings.Contains(err.Error(), "-out") {
		t.Errorf("no -out: err = %v", err)
	}
	if _, err := run([]string{"-out", filepath.Join(dir, "missing"), in}); err == nil {
		t.Error("missing -out directory: no error")
	}
	path, err := run([]string{"-out", dir, in})
	if err != nil || filepath.Base(path) != "M01-20261210T080000Z-9c0d.md" {
		t.Fatalf("path %q, err %v", path, err)
	}
	if err := os.WriteFile(path, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run([]string{"-out", dir, in}); err == nil {
		t.Error("existing file: no error")
	}
	if b, _ := os.ReadFile(path); string(b) != "edited" {
		t.Errorf("overwrote the existing file: %q", b)
	}
}

func TestNoNetwork(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	if deps := strings.Fields(string(out)); len(deps) < 10 || slices.Contains(deps, "net/http") {
		t.Errorf("deps: %v", deps)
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
	in := failing(t, runjson.Verdict{Value: "FAIL", Cause: "project", Reasons: reasons})
	for failWrite, want := range map[bool]string{true: "no space left", false: "input/output error"} {
		openDraft = func(path string) (io.WriteCloser, error) {
			f, err := create(path)
			return faulty{f, failWrite}, err
		}
		dir := t.TempDir()
		if _, err := run([]string{"-out", dir, in}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q: err = %v", want, err)
		}
		if names, _ := os.ReadDir(dir); len(names) > 0 {
			t.Errorf("want %q: left %v", want, names)
		}
		openDraft = create
		if _, err := run([]string{"-out", dir, in}); err != nil {
			t.Errorf("next attempt: %v", err)
		}
	}
}
