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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// calibrated is ua-b's recording of ua-a's tone in a 6 s call, as played
// gives it, with w0 12 ms after its first packet, a length 2 ms over the
// disconnect, and polls with no two batches in one.
func calibrated(t *testing.T) (heard, oracle.Params, oracle.Batch) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	h := played(p, a)
	h.play, h.own = a, playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	h.w0, h.length = t0.Add(12*time.Millisecond), align.Length{MinusDisconnect: 2 * time.Millisecond}
	// The polls of the anchors, each the size of the one before.
	h.reads = make([]anchors.Read, len(h.r.Ordinary)+1)
	return h, p, b
}

func TestMeasureClean(t *testing.T) {
	h, p, b := calibrated(t)
	m, bad := measure(h, p, b, true, nil, t0, t0.Add(6*time.Second), 0)
	// Anchors 240 ms apart, each read 5 ms after the one before and 0.1 ms long.
	if *m.LengthMinusDisconnectMs != 2 || *m.W0MinusBoundMs != 12 || math.Abs(m.AnchorGapMaxMs-245.1) > 1e-9 {
		t.Errorf("length %g, w0 %g, anchor gap %g ms; want 2, 12 and 245.1", *m.LengthMinusDisconnectMs, *m.W0MinusBoundMs, m.AnchorGapMaxMs)
	}
	if len(m.PeerCells) < 20 || m.Cell.PresentMin < 0.5 || m.Cell.AbsentMax > 1e-4 || m.Subwindow.PresentMin == 0 || len(bad) > 0 {
		t.Errorf("%d peer cells, cell levels %+v, subwindow %+v, %d mismatched; want the peer's tone alone and none", len(m.PeerCells), m.Cell, m.Subwindow, len(bad))
	}
	if m.BracketWidthMaxMs != 0 || m.NegativeCells != nil {
		t.Errorf("bracket %g ms, %d negative cells; want every packet exact and no negative window", m.BracketWidthMaxMs, len(m.NegativeCells))
	}
	clear(h.wav[125*160 : 126*160])
	if _, bad := measure(h, p, b, true, nil, t0, t0.Add(6*time.Second), 0); len(bad) == 0 {
		t.Error("a packet lost from the recording: no mismatch")
	}
}

// TestMeasureCut cuts ua-a's tone at 3 s: the negative window from E_max
// holds silence, and only the anchor gaps around the cut count.
func TestMeasureCut(t *testing.T) {
	h, p, b := calibrated(t)
	clear(h.wav[3*8000:])
	h.recv.Pkts = h.recv.Pkts[:150]
	cut := judge.Interval{From: t0.Add(3 * time.Second), To: t0.Add(3*time.Second + time.Millisecond)}
	m, _ := measure(h, p, b, false, &cut, t0, t0.Add(6*time.Second), 0)
	if len(m.NegativeCells) < 15 || m.NegativeCells[0].FromMs < 0 || m.PeerCells != nil {
		t.Fatalf("negative cells %+v, %d peer cells; want 15 or more after E_max and no PASS window", m.NegativeCells, len(m.PeerCells))
	}
	for _, c := range m.NegativeCells {
		if c.Level > 1e-6 {
			t.Errorf("negative cell at %g ms holds the peer at %g", c.FromMs, c.Level)
		}
	}
	h.r.Ordinary[2].At.End += int64(20 * time.Millisecond)
	if m, _ := measure(h, p, b, false, &cut, t0, t0.Add(6*time.Second), 0); math.Abs(m.AnchorGapMaxMs-245.1) > 1e-9 {
		t.Errorf("a late anchor at 0.58 s, before the cut: anchor gap %g ms, want 245.1", m.AnchorGapMaxMs)
	}
}

func TestSendErrorGap(t *testing.T) {
	out := t.TempDir()
	line := func(d time.Duration) string {
		return fmt.Sprintf("%s %22s  Error sending RTP: Network is unreachable\n", t0.Add(d).Format("15:04:05.000"), "strm0x7f5710023bb8")
	}
	if err := os.WriteFile(filepath.Join(out, "stdout.log"), []byte(line(time.Second)+line(2020*time.Millisecond)), 0o644); err != nil {
		t.Fatal(err)
	}
	if gap, err := sendErrorGap(out, t0.Add(500*time.Millisecond), t0.Add(3*time.Second)); gap != 1020 || err != nil {
		t.Errorf("gap %g ms, %v; want 1020 between the two lines", gap, err)
	}
	if gap, err := sendErrorGap(t.TempDir(), t0, t0.Add(3*time.Second)); gap != 0 || err == nil {
		t.Errorf("no stdout.log: gap %g ms, %v; want an error", gap, err)
	}
}
