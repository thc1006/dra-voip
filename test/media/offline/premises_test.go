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
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func health(edit func(h *runjson.CaptureHealth)) []runjson.CaptureHealth {
	h := runjson.CaptureHealth{Capture: "bridge", Ready: runjson.Ready{OK: true, ConnectAt: &t0}, Stop: runjson.StopHealth{OK: true},
		Drops: runjson.Drops{OK: true}, Continuity: runjson.Continuity{Control: "ua-b rtp"}}
	edit(&h)
	return []runjson.CaptureHealth{h}
}

func TestCaptures(t *testing.T) {
	seen := []runjson.Marker{{ID: "mark-before", Side: "before", SeenAt: &t0}, {ID: "mark-after", Side: "after", SeenAt: &t0}}
	for _, tc := range []struct {
		name string
		hs   []runjson.CaptureHealth
		want baseline.Premise
	}{
		{"complete", health(func(*runjson.CaptureHealth) {}), baseline.PremiseCapture},
		{"not ready", health(func(h *runjson.CaptureHealth) { h.Ready.OK = false }), ""},
		{"not stopped cleanly", health(func(h *runjson.CaptureHealth) { h.Stop.OK = false }), ""},
		{"drops", health(func(h *runjson.CaptureHealth) { h.Drops.OK = false }), ""},
		{"no connect", health(func(h *runjson.CaptureHealth) { h.Ready.ConnectAt = nil }), ""},
		{"control gap", health(func(h *runjson.CaptureHealth) { h.Continuity.Gaps = []runjson.Gap{{From: t0, To: t0}} }), ""},
		{"by markers, no connect", health(func(h *runjson.CaptureHealth) {
			h.Continuity, h.Ready.ConnectAt = runjson.Continuity{Markers: seen}, nil
		}), baseline.PremiseCaptureByMarkers},
		{"marker after not seen", health(func(h *runjson.CaptureHealth) {
			h.Continuity = runjson.Continuity{Markers: []runjson.Marker{seen[0], {ID: "mark-after", Side: "after"}}}
		}), ""},
		{"no capture", nil, ""},
	} {
		if got, ok := captures(tc.hs); got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", tc.name, got, ok, tc.want)
		}
	}
}

func TestPremises(t *testing.T) {
	dir := t.TempDir()
	for _, ua := range []string{"ua-a", "ua-b"} {
		if err := os.MkdirAll(filepath.Join(dir, ua, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stop := "1796788852.903823 1796788852.904212 START 6\n1796788864.908130 1796788864.908225 STOP 6\n"
	cont := "1796788866.411847 1796788866.411962 CONT 6\n"
	if err := os.WriteFile(filepath.Join(dir, "ua-b", "out", "wrapper.log"), []byte(stop+cont), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := wav.Write(filepath.Join(dir, "ua-a", "out", "rec.wav"), 8000, nil); err != nil {
		t.Fatal(err)
	}
	r := runjson.Run{UAs: []runjson.UA{{Name: "ua-a"}, {Name: "ua-b"}}, CaptureHealth: health(func(*runjson.CaptureHealth) {})}
	want := []baseline.Premise{baseline.PremiseCapture, baseline.PremiseStopAndCont, baseline.PremiseNoFrames}
	if got, _ := premises(dir, r, r.CaptureHealth, t0, t0, nil); !slices.Equal(got, want) {
		t.Errorf("premises %q, want %q", got, want)
	}
	// STOP in one wrapper and CONT in another are no pause and resume.
	if err := os.WriteFile(filepath.Join(dir, "ua-a", "out", "wrapper.log"), []byte(stop), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ua-b", "out", "wrapper.log"), []byte(cont), 0o644); err != nil {
		t.Fatal(err)
	}
	want = []baseline.Premise{baseline.PremiseCapture, baseline.PremiseNoFrames}
	if got, _ := premises(dir, r, r.CaptureHealth, t0, t0, nil); !slices.Equal(got, want) {
		t.Errorf("STOP and CONT in two wrappers: premises %q, want %q", got, want)
	}
}

func TestInjected(t *testing.T) {
	before := t0.Add(-2 * time.Second)
	stop := runjson.Injection{Kind: "stop-relay", Observer: "pidwatch", Observed: true, EMax: &before}
	late := stop
	late.EMax = new(t0.Add(40 * time.Second))
	pre := runjson.Injection{Kind: "pre-block", Observer: "nftclock", Observed: true, NFTCounter: &runjson.NFTCounter{After: 855}}
	block := runjson.Injection{Kind: "port-block", Observer: "nftclock", Observed: true}
	unseen := func(in runjson.Injection) runjson.Injection { in.Observed = false; return in }
	running := func(at time.Time) runjson.Injection { in := unseen(stop); in.EMin = &at; return in }
	died := func(in runjson.Injection) runjson.Injection { in.DiedEvent = new(true); return in }
	finished := func(in runjson.Injection, ok bool) runjson.Injection {
		in.FinishedAt = &runjson.FinishedAt{Accepted: ok}
		return in
	}
	for _, tc := range []struct {
		name string
		ins  []runjson.Injection
		want []baseline.Premise
	}{
		{"stop seen", []runjson.Injection{stop}, []baseline.Premise{baseline.PremisePidwatchExit}},
		{"stop not seen", []runjson.Injection{unseen(stop)}, nil},
		{"stop after the BYE", []runjson.Injection{late}, nil},
		{"running after the BYE", []runjson.Injection{running(t0.Add(time.Second))}, []baseline.Premise{baseline.PremisePidwatchRunning}},
		{"running only up to the BYE", []runjson.Injection{running(t0.Add(-time.Second))}, nil},
		{"running, with a died event", []runjson.Injection{died(running(t0.Add(time.Second)))}, nil},
		{"running, with an accepted FinishedAt", []runjson.Injection{finished(running(t0.Add(time.Second)), true)}, nil},
		{"running, FinishedAt not accepted", []runjson.Injection{finished(running(t0.Add(time.Second)), false)},
			[]baseline.Premise{baseline.PremisePidwatchRunning}},
		{"T5 port-block", []runjson.Injection{pre, block},
			[]baseline.Premise{baseline.PremisePreBlockLoad, baseline.PremisePreBlockCounter, baseline.PremiseBothLoads}},
		{"counter unchanged", []runjson.Injection{{Kind: "pre-block", Observer: "nftclock", Observed: true, NFTCounter: &runjson.NFTCounter{}}, block},
			[]baseline.Premise{baseline.PremisePreBlockLoad, baseline.PremiseBothLoads}},
		{"pre-block not seen", []runjson.Injection{unseen(pre), block}, nil},
		{"T5 stop-relay", []runjson.Injection{pre, stop},
			[]baseline.Premise{baseline.PremisePidwatchExit, baseline.PremisePreBlockLoad, baseline.PremisePreBlockCounter}},
	} {
		if got := injected(tc.ins, t0, t0); !slices.Equal(got, tc.want) {
			t.Errorf("%s: premises %q, want %q", tc.name, got, tc.want)
		}
	}
	// With a call that has no BYE, nothing shows pidwatch saw it end.
	if got := injected([]runjson.Injection{running(t0), stop}, time.Time{}, time.Time{}); got != nil {
		t.Errorf("no BYE: premises %q, want none", got)
	}
}

// TestPauseInCheck takes the pause of ua-b's pjsua in a T8 400ms run of
// the G0a podman baseline suite of 2026-12-11 as inside the span the
// recording's anchors check around the port block, and a CONT moved past
// that span as outside it.
func TestPauseInCheck(t *testing.T) {
	reads, err := g0a.ReadPolls("testdata/t8-400ms")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := oracle.Load("../oracle/approved/d9677a3cbd56120733414244d6fcde8e0c5250aec07529ba60ff8fa22ee2ff6d.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	// The run's port block, E_min to E_max.
	eMin := time.Date(2026, 12, 11, 5, 49, 19, 316730490, time.UTC)
	eMax := time.Date(2026, 12, 11, 5, 49, 19, 318186005, time.UTC)
	span, ok := anchors.Checked(anchors.Find(reads, math.MaxInt64), eMin.UnixNano(), eMax.Add(ms(tailMs(b))).UnixNano(), 0)
	if !ok {
		t.Fatal("no span the anchors check")
	}
	stop, cont := "1796968159.419632", "1796968159.823606"
	if in, why := pauseInCheck(stop, cont, span, true); !in {
		t.Errorf("the run's pause: not in the check, %s", why)
	}
	late := time.Unix(0, span.Upper).Add(time.Millisecond)
	cont = fmt.Sprintf("%d.%06d", late.Unix(), late.Nanosecond()/1000)
	if in, why := pauseInCheck(stop, cont, span, true); in || !strings.Contains(why, "not inside") {
		t.Errorf("CONT past the span: %v, %q; want not in the check, with the times", in, why)
	}
	if in, _ := pauseInCheck(stop, "1796968159.823606", anchors.Span{}, false); in {
		t.Error("with no span checked: in the check")
	}
}
