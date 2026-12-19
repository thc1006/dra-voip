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

package offline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// TestTiming judges w0 less the causal bound of a direction whose packets
// play as they arrive, so the bound is the call's start: within the
// batch's interval, outside it, with no frame placed by content, and with
// T2's jitter buffer delay.
func TestTiming(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	b.W0CausalMs = oracle.Interval{Lo: -4.576, Hi: 28.128}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	own := playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	arrival, empty := t0.Add(3*time.Second), t0.Add(3443*time.Millisecond)
	for _, tc := range []struct {
		name string
		w0   time.Duration
		edit func(h *heard)
		jb   *runjson.JBDelay
		want string
	}{
		{"w0 10 ms after the bound", 10 * time.Millisecond, nil, nil, "holds"},
		{"w0 100 ms after the bound", 100 * time.Millisecond, nil, nil, "void sample-tolerance/w0-causal"},
		{"no frame placed by content", 10 * time.Millisecond, func(h *heard) { clear(h.wav) }, nil, "void observation-requirement/input"},
		{"no w0", 0, nil, nil, "void observation-requirement/w0-log"},
		{"a packet a second late", 10 * time.Millisecond, late, nil, "void observation-requirement/playout-order"},
		{"T2's delay passes", 10 * time.Millisecond, nil, &runjson.JBDelay{Outcome: "pass"}, "holds"},
		{"T2's delay fails", 10 * time.Millisecond, nil, &runjson.JBDelay{Outcome: "fail", Reason: "the upper bound, 380.0 ms, is below 400 ms",
			Arrival: &arrival, Empty: &empty}, "fail content/timing"},
		{"T2's delay undetermined", 10 * time.Millisecond, nil, &runjson.JBDelay{Outcome: "undetermined", Reason: "late callbacks"},
			"void observation-requirement/input"},
	} {
		h := played(p, a)
		h.play, h.own = a, own
		if tc.w0 != 0 {
			h.w0 = t0.Add(tc.w0)
		}
		if tc.edit != nil {
			tc.edit(&h)
		}
		var m analysis.Direction
		j := timing(d, h, p, b, &m, tc.jb)
		got := string(j.Result)
		if len(j.Reasons) > 0 {
			got += " " + string(judge.KeyOf(j.Reasons[0]))
		}
		if got != tc.want || j.Kind != judge.Timing {
			t.Errorf("%s: %s %q, want %s", tc.name, j.Kind, got, tc.want)
		}
		if tc.want == "holds" && (m.W0MinusBoundMs != 10 || m.FirstSample == nil) {
			t.Errorf("%s: w0 less the bound %v ms, first sample %+v; want 10 ms and the first sample", tc.name, m.W0MinusBoundMs, m.FirstSample)
		}
		if strings.HasPrefix(got, "fail") && !j.EvidenceFrom.Equal(arrival) {
			t.Errorf("%s: evidence from %v, want the arrival %v", tc.name, j.EvidenceFrom, arrival)
		}
	}
}

// TestPreSpan ends T2's cells before its injection at the start of the
// relay's pause, as g0run.log has it, and leaves other items alone.
func TestPreSpan(t *testing.T) {
	stop := judge.Interval{From: time.Date(2026, 12, 11, 3, 28, 37, 842577605, time.UTC), To: time.Date(2026, 12, 11, 3, 28, 37, 844646131, time.UTC)}
	pause := time.Date(2026, 12, 11, 3, 28, 36, 146026432, time.UTC)
	dir := t.TempDir()
	// The lines of run 20261211T032808Z-b2c9.
	log := "2026-12-11T03:28:36.357463584Z pause dravoip-g0a-relay-1: [2026-12-11T03:28:36.146026432Z, 2026-12-11T03:28:36.357385438Z]: ok\n" +
		"2026-12-11T03:28:37.000631156Z unpause dravoip-g0a-relay-1: [2026-12-11T03:28:36.74685468Z, 2026-12-11T03:28:37.000558226Z]: ok\n"
	if err := os.WriteFile(filepath.Join(dir, "g0run.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		in   Input
		want time.Time
	}{
		{"T2", Input{Dir: dir, Item: baseline.Item{CaseID: "T2"}}, pause},
		{"T2 with no pause logged", Input{Dir: t.TempDir(), Item: baseline.Item{CaseID: "T2"}}, stop.From},
		{"M20 stop-relay", Input{Dir: dir, Item: baseline.Item{CaseID: "M20", Variant: "stop-relay"}}, stop.From},
	} {
		if got := preSpan(tc.in, stop); !got.From.Equal(tc.want) {
			t.Errorf("%s: cells end at %v, want %v", tc.name, got.From, tc.want)
		}
	}
}
