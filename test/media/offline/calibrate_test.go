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
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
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

// TestMeasureUncalibrated measures with a batch not yet calibrated,
// whose derivation total is 0: the tail bound is then the sum of its
// pinned terms, so the last packet, still in the jitter buffer at the
// disconnect, is not a mismatch, and a cut's anchors are read as far.
func TestMeasureUncalibrated(t *testing.T) {
	h, p, b := calibrated(t)
	clear(h.wav[299*160:])
	b.Derivation.TotalMs = 0
	if _, bad := measure(h, p, b, true, nil, t0, t0.Add(6*time.Second), 0); len(bad) > 0 {
		t.Errorf("the last packet missing from the recording: mismatched %v, want none", bad)
	}
	cut := judge.Interval{From: t0.Add(3 * time.Second), To: t0.Add(3*time.Second + time.Millisecond)}
	summed := b
	summed.Derivation.TotalMs = b.Derivation.Sum()
	// An anchor late at 3.7 s, inside the tail after E_max.
	h.r.Ordinary[15].At.End += int64(20 * time.Millisecond)
	got, _ := measure(h, p, b, false, &cut, t0, t0.Add(6*time.Second), 0)
	want, _ := measure(h, p, summed, false, &cut, t0, t0.Add(6*time.Second), 0)
	if got.AnchorGapMaxMs != want.AnchorGapMaxMs || math.Abs(want.AnchorGapMaxMs-265.1) > 1e-9 {
		t.Errorf("anchor gap %g ms with total 0, %g with the sum of the terms; want 265.1 both", got.AnchorGapMaxMs, want.AnchorGapMaxMs)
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

// TestOverrun leaves out a run whose recording runs a bridge frame or
// more past its disconnect with no lost or empty frame in its UA's log,
// as ua-b's did in a docker calibration run (20 ms, log clean).
func TestOverrun(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	for _, tc := range []struct {
		name   string
		length *float64
		jb     []time.Time
		want   string
	}{
		{"one frame over, log clean", new(20.0), nil, "execution/recorder-overrun: ua-b/out/rec.wav runs 20 ms past its disconnect, a bridge frame of 20 ms or more, and ua-b/out/pjsua.log has no lost or empty frame"},
		{"under a frame", new(19.0), nil, ""},
		{"one frame over after an empty buffer", new(20.0), []time.Time{t0}, ""},
		{"not measured", nil, nil, ""},
	} {
		if got := overrun(d, calib.Direction{LengthMinusDisconnectMs: tc.length}, heard{jb: tc.jb}, p); got != tc.want {
			t.Errorf("%s: overrun = %q, want %q", tc.name, got, tc.want)
		}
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

// TestCalibrate measures a port block whose capture holds no packet: it
// records the injection's width and the load, and leaves the run out for
// the gap run.json shows in the capture, and then also for a NAT chain
// that came during the capture, and for a start over the gate or after
// its wait ran out.
func TestCalibrate(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	f, err := os.Open("../runjson/testdata/g0a-calibration.json")
	if err != nil {
		t.Fatal(err)
	}
	run, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close(), g0a.WriteRunJSON(dir, run)); err != nil {
		t.Fatal(err)
	}
	// A pcap file header with no packet.
	pcap := binary.LittleEndian.AppendUint32(nil, 0xa1b2c3d4)
	pcap = binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint16(pcap, 2), 4)
	pcap = binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(pcap, 0), 0), 65535), 1)
	for name, b := range map[string][]byte{g0a.CallFile: []byte(`{"caller": "ua-a", "callee": "ua-b", "duration": "20s"}`), "capture/bridge.pcap": pcap} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st := g0a.HostState{Bridge: runjson.BridgeFlags{Name: "podman1"}, Load: runjson.Load{SomeAvg10: 0.5, Load1: 3}, Containers: &runjson.Containers{Running: 6}, CPUModel: "AMD EPYC 7763 64-Core Processor"}
	for _, f := range g0a.HostStateFiles {
		if err := g0a.WriteHostState(filepath.Join(dir, f), st); err != nil {
			t.Fatal(err)
		}
	}
	in := Input{Dir: dir, Oracle: p, Topology: topology.G0a(), Points: G0aPoints}
	gate := calib.Gate{Load1: 32}
	r, first, err := Calibrate(in, nil, gate)
	if err != nil {
		t.Fatal(err)
	}
	if want := (oracle.Runner{Kernel: run.Build.Kernels[0].Release, CPU: st.CPUModel}); r.Runner == nil || *r.Runner != want {
		t.Errorf("runner %v, want %v", r.Runner, want)
	}
	// Seed 4242 picks phase 18 of 32.
	if r.Variant != "port-block" || r.TonePhase != 18 || r.Injection == nil || r.Injection.WidthMs != 0.512 || r.Load != (calib.Load{CPUSomeAvg10: 0.5, LoadAvg1: 3, Containers: 6}) {
		t.Errorf("run %+v; want a port block at tone phase 18, 0.512 ms wide, under load 3", r)
	}
	if r.Included || len(r.Reasons) != 1 || judge.KeyOf(r.Reasons[0]) != judge.ObservationCaptureContinuity {
		t.Errorf("a gap in the capture: reasons %q; want the run left out for capture continuity alone", r.Reasons)
	}
	if got, err := calib.ReadRun(dir); err != nil || !reflect.DeepEqual(got, r) {
		t.Errorf("calib.json %+v, %v; want %+v", got, err, r)
	}
	if err := g0a.WriteHostState(filepath.Join(dir, g0a.HostStateFiles[1]), g0a.HostState{Bridge: st.Bridge, Ruleset: runjson.Ruleset{NatChain: true}}); err != nil {
		t.Fatal(err)
	}
	r, _, err = Calibrate(in, &first, gate)
	if err != nil || len(r.Reasons) != 2 || !slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s) == judge.ExecutionHostStateChange }) {
		t.Errorf("a NAT chain after the capture: reasons %q, %v; want the run left out for a host state change", r.Reasons, err)
	}
	for _, g := range []calib.Gate{{Load1: 2.5}, {Load1: 32, Expired: true}} {
		r, _, err = Calibrate(in, &first, g)
		if err != nil || !slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s) == judge.PreconditionHostLoad }) {
			t.Errorf("load1 3 before the capture, gate %+v: reasons %q, %v; want the run left out for the load gate", g, r.Reasons, err)
		}
	}
	// Both UAs log a lost frame; only the direction the block left alone counts.
	poll := fmt.Sprintf("%d %d 0\n", t0.UnixNano(), t0.UnixNano()+1e5)
	lost := fmt.Sprintf("15:00:35.000 %22s  Frame lost, recovered!\n", "strm0x1")
	for _, ua := range []string{"ua-a", "ua-b"} {
		out := filepath.Join(dir, ua, "out")
		if err := errors.Join(os.MkdirAll(out, 0o755), os.WriteFile(filepath.Join(out, "wavpoll.txt"), []byte(poll), 0o644),
			os.WriteFile(filepath.Join(out, "pjsua.log"), []byte(lost), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	r, _, err = Calibrate(in, &first, gate)
	var losses []string
	for _, s := range r.Reasons {
		if judge.KeyOf(s) == judge.ExecutionUAFrameLoss {
			losses = append(losses, s)
		}
	}
	if err != nil || len(losses) != 1 || !strings.HasSuffix(losses[0], "/out/pjsua.log 15:00:35.000: Frame lost, recovered!") {
		t.Errorf("lost frames in both UAs' logs: reasons %q, %v; want one, with the log line, for the direction not blocked", r.Reasons, err)
	}
}
