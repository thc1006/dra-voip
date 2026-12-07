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

package g0a_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0a/cli"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// failures returns the failed lines of a g0run report.
func failures(report string) []string {
	var out []string
	for l := range strings.Lines(report) {
		if strings.HasPrefix(l, "failed ") {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// TestAnalyzeOutcomes runs g0run analyze on a synthetic M01 run directory,
// whose SIP, NG and RTP the tests built and whose recordings are test
// tones: the good run, a recording of the wrong tone, and a capture that
// is not one.
func TestAnalyzeOutcomes(t *testing.T) {
	dir := g0a.EvidenceRunDir(t)
	analyze := func() (int, string, string) {
		var stdout, stderr strings.Builder
		code := cli.Run([]string{"analyze", "-out", dir}, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, report, stderr := analyze(); code != 0 || len(failures(report)) > 0 || !strings.HasPrefix(report, "ok capture listening\n") {
		t.Fatalf("good run: exit %d, failed %q, stderr %q", code, failures(report), stderr)
	}

	// Media negative control: ua-b recorded its own tone instead of ua-a's.
	rec := filepath.Join(dir, "ua-b/out/rec.wav")
	good, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := wav.Write(rec, 8000, tone.Sine(tone.Frequencies[1], g0a.ToneAmplitude, 0, 8000, 3*8000)); err != nil {
		t.Fatal(err)
	}
	code, report, _ := analyze()
	if f := failures(report); code != 1 || len(f) != 1 || !strings.HasPrefix(f[0], "failed ua-b tone: ") {
		t.Errorf("wrong tone: exit %d, failed %q; want 1 and only ua-b tone", code, f)
	}
	if err := os.WriteFile(rec, good, 0o644); err != nil {
		t.Fatal(err)
	}

	// An input that does not parse: every check of the capture fails and
	// says why, and none passes on what it could not read.
	if err := os.WriteFile(filepath.Join(dir, "capture/bridge.pcap"), []byte("not a capture"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, report, _ = analyze()
	f := failures(report)
	if code != 1 || !strings.Contains(report, "failed capture read: ./capture/bridge.pcap: ") ||
		!strings.Contains(report, "failed rtp ua-a to relay-1: capture not read") {
		t.Errorf("broken capture: exit %d, failed %q", code, f)
	}
	for _, l := range strings.Split(strings.TrimSpace(report), "\n") {
		if name := strings.Fields(l)[1]; (strings.HasPrefix(name, "sip") || strings.HasPrefix(name, "rtp") || strings.HasPrefix(name, "ng")) && strings.HasPrefix(l, "ok ") {
			t.Errorf("%q passed on a capture that was not read", l)
		}
	}
}
