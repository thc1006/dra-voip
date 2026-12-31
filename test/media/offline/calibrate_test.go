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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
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
	late(&h)
	if m, bad := measure(h, p, b, true, nil, t0, t0.Add(6*time.Second), 0); m.W0MinusBoundMs != nil || len(bad) > 0 {
		t.Errorf("a packet a second late: w0 less the bound measured %t, %d mismatched; want nothing placed", m.W0MinusBoundMs != nil, len(bad))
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
		if got := overrun(d, calib.Direction{LengthMinusDisconnectMs: tc.length}, heard{jb: tc.jb}, p, oracle.Batch{}); got != tc.want {
			t.Errorf("%s: overrun = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestMeasureExtraFrame measures a recording without the frame it got as
// the call ended, which alone does not leave its run out.
func TestMeasureExtraFrame(t *testing.T) {
	h, p, b := calibrated(t)
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	for _, tc := range []struct {
		off, extra time.Duration
		length     float64
		why        string
	}{
		{20 * time.Millisecond, 20 * time.Millisecond, 0, ""},
		{40 * time.Millisecond, 20 * time.Millisecond, 20, "ua-b/out/rec.wav runs 40 ms past its disconnect"},
		{20 * time.Millisecond, 0, 20, "ua-b/out/rec.wav runs 20 ms past its disconnect"},
	} {
		h.length = align.Length{MinusDisconnect: tc.off, Extra: tc.extra}
		m, _ := measure(h, p, b, true, nil, t0, t0.Add(6*time.Second), 0)
		why := overrun(d, m, h, p, b)
		if *m.LengthMinusDisconnectMs != tc.length || (why == "") != (tc.why == "") || !strings.Contains(why, tc.why) {
			t.Errorf("%v off with %v extra: length %g ms, overrun %q, want %g and %q", tc.off, tc.extra, *m.LengthMinusDisconnectMs, why, tc.length, tc.why)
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

	// An empty buffer counts only with discard NONE.
	empty := fmt.Sprintf("15:00:35.000 %22s  Jitter buffer empty (prefetch=4), plc invoked\n", "strm0x1")
	for _, ua := range []string{"ua-a", "ua-b"} {
		if err := os.WriteFile(filepath.Join(dir, ua, "out", "pjsua.log"), []byte(empty), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := p.Pjmedia
	m.JBDiscard.Value = "PJMEDIA_JB_DISCARD_NONE"
	for _, own := range []*oracle.Pjmedia{nil, &m} {
		in.Oracle.Batches = slices.Clone(p.Batches)
		in.Oracle.Batches[0].Pjmedia = own
		r, _, err = Calibrate(in, &first, gate)
		losses = slices.DeleteFunc(slices.Clone(r.Reasons), func(s string) bool { return judge.KeyOf(s) != judge.ExecutionUAFrameLoss })
		want := 0
		if own != nil {
			want = 1
		}
		if err != nil || len(losses) != want || want > 0 && !strings.HasSuffix(losses[0], "/out/pjsua.log 15:00:35.000: an empty or prefetching jitter buffer, with discard NONE") {
			t.Errorf("empty buffers in both UAs' logs, batch pjmedia %+v: reasons %q, %v; want %d", own, r.Reasons, err, want)
		}
	}
}

// g0bRunDir writes run, the call file and pcaps with udps, by point, to
// a run directory, and returns its input with the UAs and relay-1 seen
// at their VMs' taps, those it has. The first pcap holds the SIP.
func g0bRunDir(t *testing.T, run runjson.Run, pcaps []Point, udps map[string][]capture.UDP) Input {
	t.Helper()
	dir := t.TempDir()
	if err := g0a.WriteRunJSON(dir, run); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, g0a.CallFile), []byte(`{"caller": "ua-a", "callee": "ua-b", "duration": "20s"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	in := Input{Dir: dir, Topology: topology.G0b(), Points: pcaps, HostPoints: map[string]string{}}
	for _, p := range pcaps {
		writePcap(t, dir, p.Path, udps[p.ID])
		if h, ok := map[string]string{"tap-ua-1": "ua-a", "tap-ua-2": "ua-b", "tap-worker-a": "relay-1"}[p.ID]; ok {
			in.HostPoints[h] = p.ID
		}
	}
	return in
}

func g0bRun(t *testing.T) runjson.Run {
	t.Helper()
	f, err := os.Open("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	run, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	return run
}

// TestCalibrateG0b measures a G0b relay stop whose captures hold no
// packet. A G0b run keeps no host state files: its host state is the
// lab host's bridge netfilter in run.json, and it records no load.
func TestCalibrateG0b(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run := g0bRun(t)
	in := g0bRunDir(t, run, []Point{{ID: "tap-ua-1", Path: "capture/ua-1.pcap"}, {ID: "tap-ua-2", Path: "capture/ua-2.pcap"}}, nil)
	in.Oracle = p
	r, first, err := Calibrate(in, nil, calib.Gate{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Variant != "stop-relay" || r.Load != (calib.Load{}) || r.Runner != nil ||
		slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s).Category() == "precondition" }) {
		t.Errorf("run %+v; want a stop-relay with no load, no runner and no precondition left out", r)
	}
	bn := &run.Lab.BridgeNetfilter
	bn.After.BridgeCtRules, bn.After.OK, bn.Changed = true, false, true
	why := runjson.Reason("execution/bridge-netfilter-change: changed")
	run.Outcome.Holds, run.Outcome.Reasons, run.Outcome.NotCounted = false, append(run.Outcome.Reasons, why), append(run.Outcome.NotCounted, why)
	if err := g0a.WriteRunJSON(in.Dir, run); err != nil {
		t.Fatal(err)
	}
	r, _, err = Calibrate(in, &first, calib.Gate{})
	if err != nil || !slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s) == judge.ExecutionHostStateChange }) {
		t.Errorf("ct rules on the bridge after the run: reasons %q, %v; want the run left out for a host state change", r.Reasons, err)
	}
}

// g0bSIP is a SIP message of the call in g0b-baseline.json, with an SDP
// offering rtp.
func g0bSIP(start, rtp string) []byte {
	a := netip.MustParseAddrPort(rtp)
	body := fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", a.Addr(), a.Addr(), a.Port())
	return fmt.Appendf(nil, "%s\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bK1\r\nFrom: <sip:ua-a@10.77.0.21>;tag=a\r\n"+
		"To: <sip:ua-b@10.77.0.22>\r\nCall-ID: a19b3c@ua-a\r\nCSeq: 1 INVITE\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s",
		start, len(body), body)
}

// portBlockG0b is g0b-baseline.json as an M20 port block 1 ms wide, its
// E_max 1 ms after the stop's, and a call through relay-1 seen at the
// VMs' taps: ua-a's packet 1 crosses to ua-b in 1.5 ms before the block,
// and packet 2, which ua-a sends 20 ms after E_max, reaches ua-b and
// relay-1's tap.
func portBlockG0b(t *testing.T) (runjson.Run, []Point, map[string][]capture.UDP) {
	t.Helper()
	run := g0bRun(t)
	run.Variant = "port-block"
	run.Directions[0], run.Directions[1] = run.Directions[1], run.Directions[0]
	// No relay stops, so worker-a leaves the clock set.
	c := run.Clocks
	c.Set = c.Set[:2]
	c.Clocksource = slices.DeleteFunc(c.Clocksource, func(x runjson.Clocksource) bool { return x.Host == "worker-a" })
	c.Probes = slices.DeleteFunc(c.Probes, func(x runjson.Probes) bool { return x.VM == "worker-a" })
	c.Chronyd = slices.DeleteFunc(c.Chronyd, func(x runjson.Chronyd) bool { return x.Host == "worker-a" })
	c.Convergence.VMs = slices.DeleteFunc(c.Convergence.VMs, func(x runjson.VMConvergence) bool { return x.VM == "worker-a" })
	run.Build.Tools.Nftclock = runjson.SHA256(strings.Repeat("a", 64))
	in := run.Injections[0]
	eMax := in.EMaxMain.Add(time.Millisecond)
	eMin := eMax.Add(-time.Millisecond)
	in.ID, in.Kind, in.Observer, in.Host, in.Clock = "block", "port-block", "nftclock", lab.HostRole, "CLOCK_REALTIME@"+lab.HostRole
	in.Target, in.FinishedAt, in.DiedEvent, in.EpsilonRelMs = nil, nil, nil, nil
	in.Rule = `add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21 ip daddr 10.77.0.11 udp dport 20000-20255 counter drop comment "dravoip:block"`
	in.EMin, in.EMax, in.EMinMain, in.EMaxMain, in.WidthMs = &eMin, &eMax, &eMin, &eMax, new(1.0)
	in.NFTCounter = &runjson.NFTCounter{After: 605}
	run.Injections = []runjson.Injection{in}

	ap := func(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }
	uaA, uaB, kam := ap("10.77.0.21:5060"), ap("10.77.0.22:5060"), ap("10.77.0.10:5060")
	inv := "INVITE sip:ua-b@10.77.0.22 SIP/2.0"
	at := eMax.Add(-20 * time.Second)
	sip := []capture.UDP{
		{At: at, Src: uaA, Dst: kam, Payload: g0bSIP(inv, "10.77.0.21:4000")},
		{At: at.Add(10 * time.Millisecond), Src: kam, Dst: uaB, Payload: g0bSIP(inv, "10.77.0.11:20002")},
		{At: at.Add(time.Second), Src: uaB, Dst: kam, Payload: g0bSIP("SIP/2.0 200 OK", "10.77.0.22:4000")},
		{At: at.Add(time.Second + 10*time.Millisecond), Src: kam, Dst: uaA, Payload: g0bSIP("SIP/2.0 200 OK", "10.77.0.11:20000")},
	}
	pkt := func(seq byte) []byte {
		return append([]byte{0x80, 0, 0, seq, 0, 0, 0, 160 * seq, 0, 0, 0, 7}, make([]byte, 160)...)
	}
	sent := func(at time.Time, seq byte) capture.UDP {
		return capture.UDP{At: at, Src: ap("10.77.0.21:4000"), Dst: ap("10.77.0.11:20000"), Payload: pkt(seq)}
	}
	got := func(at time.Time, seq byte) capture.UDP {
		return capture.UDP{At: at, Src: ap("10.77.0.11:20002"), Dst: ap("10.77.0.22:4000"), Payload: pkt(seq)}
	}
	before, after := eMax.Add(-time.Second), eMax.Add(20*time.Millisecond)
	udps := map[string][]capture.UDP{
		"tap-cp":       sip,
		"tap-ua-1":     {sent(before, 1), sent(after, 2)},
		"tap-ua-2":     {got(before.Add(1500*time.Microsecond), 1), got(after.Add(1500*time.Microsecond), 2)},
		"tap-worker-a": {sent(after.Add(500*time.Microsecond), 2)},
	}
	pcaps := []Point{{ID: "tap-cp", Path: "capture/cp.pcap"}, {ID: "tap-ua-1", Path: "capture/ua-1.pcap"},
		{ID: "tap-ua-2", Path: "capture/ua-2.pcap"}, {ID: "tap-worker-a", Path: "capture/worker-a.pcap"}}
	return run, pcaps, udps
}

// leakG0b is portBlockG0b with a BYE, and with packet 2 a second late at
// ua-b, which breaks the arrival rule.
func leakG0b(t *testing.T) (runjson.Run, []Point, map[string][]capture.UDP) {
	t.Helper()
	run, pcaps, udps := portBlockG0b(t)
	sip := udps["tap-cp"]
	bye := capture.UDP{At: run.Injections[0].EMaxMain.Add(10 * time.Second), Src: sip[0].Src, Dst: sip[0].Dst,
		Payload: bytes.Replace(g0bSIP("BYE sip:ua-b@10.77.0.22 SIP/2.0", "10.77.0.21:4000"), []byte("1 INVITE"), []byte("2 BYE"), 1)}
	udps["tap-cp"] = append(sip, bye)
	udps["tap-ua-2"][1].At = udps["tap-ua-2"][1].At.Add(time.Second)
	return run, pcaps, udps
}

// viaRelay2 moves the call of udps from relay-1's address to relay-2's.
func viaRelay2(udps map[string][]capture.UDP) {
	one, two := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.12")
	move := func(a netip.AddrPort) netip.AddrPort {
		if a.Addr() == one {
			return netip.AddrPortFrom(two, a.Port())
		}
		return a
	}
	for _, us := range udps {
		for i, u := range us {
			us[i].Src, us[i].Dst = move(u.Src), move(u.Dst)
			us[i].Payload = bytes.ReplaceAll(u.Payload, []byte(one.String()), []byte(two.String()))
		}
	}
}

// TestNegativeOtherRelay judges leakG0b's call through each relay. The
// oracle has a d_dir for relay-1 alone, so only the arrival differs.
func TestNegativeOtherRelay(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for set, arrival := range map[int]judge.Result{1: judge.Fail, 2: judge.Void} {
		run, pcaps, udps := leakG0b(t)
		if set == 2 {
			viaRelay2(udps)
		}
		in := g0bRunDir(t, run, pcaps, udps)
		in.Topology.Sets["ua-a"] = set
		in.Oracle, in.Item = p, baseline.Item{CaseID: "M20", Variant: "port-block", Declared: "negative"}
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		got := map[judge.Kind]judge.Result{}
		for _, j := range res.Seen.Judgments {
			got[j.Kind] = j.Result
		}
		for k, want := range map[judge.Kind]judge.Result{judge.SDP: judge.Holds, judge.NegativeArrival: arrival,
			judge.NegativeDelivery: judge.Fail, judge.SenderEvidence: judge.InjectionInvalid} {
			if got[k] != want {
				t.Errorf("through relay-%d: %s is %q, want %q", set, k, got[k], want)
			}
		}
	}
}

// TestAnalyzeEndMarker analyzes 3 s of a call that ua-b records whole. Its
// last marker is in the analysis when the variant has audio to the end.
func TestAnalyzeEndMarker(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run, pcaps, udps := leakG0b(t)
	run.Injections, run.Events.FaultInjections = nil, 0
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	src, err := g0a.PlaySpec(topology.G0b(), "ua-a", c, run.Seed.Value, g0a.OracleTone(p))
	if err != nil {
		t.Fatal(err)
	}
	start, rtp := udps["tap-ua-2"][0].At, udps["tap-ua-2"][0]
	pcm := playfile.Build(src)[:3*8000]
	udps["tap-ua-2"] = nil
	for i := range len(pcm) / 160 {
		head := binary.BigEndian.AppendUint32([]byte{0x80, 0, 0, byte(i)}, uint32(160*i))
		rtp.At, rtp.Payload = start.Add(time.Duration(i)*20*time.Millisecond), g711.Encode(append(head, 0, 0, 0, 7), pcm[160*i:160*(i+1)])
		copy(pcm[160*i:], g711.Decode(nil, rtp.Payload[12:]))
		udps["tap-ua-2"] = append(udps["tap-ua-2"], rtp)
	}
	in := g0bRunDir(t, run, pcaps, udps)
	in.Oracle = p
	var polls strings.Builder
	for i := range 13 {
		at := start.Add(time.Duration(i) * 240 * time.Millisecond).UnixNano()
		fmt.Fprintf(&polls, "%d %d %d\n", at, at+1000, 44+3840*i)
	}
	out := filepath.Join(in.Dir, "ua-b", "out")
	if err := errors.Join(os.MkdirAll(out, 0o755), wav.Write(filepath.Join(out, "rec.wav"), 8000, pcm),
		os.WriteFile(filepath.Join(out, "wavpoll.txt"), []byte(polls.String()), 0o644)); err != nil {
		t.Fatal(err)
	}
	for declared, want := range map[runjson.Declared]*analysis.EndMarker{
		"pass":      {Status: judge.EndLocated, Second: 2, Pos: playfile.MarkerStart(src, 2)},
		"condition": nil,
	} {
		in.Item = baseline.Item{CaseID: "M01", Variant: "clean", Declared: declared}
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range res.Analysis.Directions {
			if d.Direction.To == "ua-b" && !reflect.DeepEqual(d.EndMarker, want) {
				t.Errorf("declared %s: end marker %+v, want %+v; judgments %+v", declared, d.EndMarker, want, res.Analysis.Judgments)
			}
		}
	}
}

// TestNoPick analyzes the call of portBlockG0b when its relay may not be
// the topology's. The SDPs, and what is read by the relay's delay bound, are
// void, the sender's own packets are judged, and Calibrate leaves it out. It
// is the same when the topology has no set for the caller.
func TestNoPick(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run, pcaps, udps := leakG0b(t)
	in := g0bRunDir(t, run, pcaps, udps)
	in.Oracle, in.NoPick = p, []string{"ua-a"}
	in.Item = baseline.Item{CaseID: "M20", Variant: "port-block", Query: true}
	res, err := Analyze(in)
	if err != nil {
		t.Fatal(err)
	}
	checkPickVoids(t, res)
	r, _, err := Calibrate(in, nil, calib.Gate{})
	if err != nil || r.Included || !slices.Contains(r.Reasons, noPick) {
		t.Errorf("Calibrate() reasons %q, %v; want the run left out for the pick", r.Reasons, err)
	}
	in.Topology.Sets = nil
	if got, err := Analyze(in); err != nil || !reflect.DeepEqual(got, res) {
		t.Errorf("Analyze() without a set = %+v, %v; want %+v", got, err, res)
	}
	if got, _, err := Calibrate(in, nil, calib.Gate{}); err != nil || !reflect.DeepEqual(got, r) {
		t.Errorf("Calibrate() without a set = %+v, %v; want %+v", got, err, r)
	}
}

// checkPickVoids checks which judgments of res, of a call whose relay is
// not known, are void for that.
func checkPickVoids(t *testing.T, res Result) {
	t.Helper()
	void := map[judge.Kind]bool{}
	for _, j := range res.Seen.Judgments {
		void[j.Kind] = void[j.Kind] || slices.Contains(j.Reasons, noPick)
		// The run has no reply to the NG query.
		if j.Kind == judge.NoTranscoding && j.Result != judge.Void {
			t.Errorf("no-transcoding without a reply: %+v, want void", j)
		}
	}
	for k, want := range map[judge.Kind]bool{judge.SDP: true, judge.InjectionPreconditions: true, judge.NegativeArrival: true, judge.NegativeDelivery: true,
		judge.NegativeAudio: true, judge.NoTranscoding: false, judge.SenderEvidence: false, judge.Packets: false} {
		if got, ok := void[k]; !ok || got != want {
			t.Errorf("%s: judged %v, void for the pick %v; want %v", k, ok, got, want)
		}
	}
}

// TestNoPickOneRelay is TestNoPick with relay-2 alone, which has no d_dir in
// the oracle. A call through an address that no relay has fails its SDP.
func TestNoPickOneRelay(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []bool{false, true} {
		run, pcaps, udps := leakG0b(t)
		if !other {
			viaRelay2(udps)
		}
		in := g0bRunDir(t, run, pcaps, udps)
		in.Topology.Relays, in.Topology.Sets = in.Topology.Relays[1:], nil
		in.Oracle, in.NoPick = p, []string{"ua-a"}
		in.Item = baseline.Item{CaseID: "M20", Variant: "port-block", Query: true}
		res, err := Analyze(in)
		if err != nil {
			t.Fatal(err)
		}
		if !other {
			checkPickVoids(t, res)
		}
		if got := slices.ContainsFunc(res.Seen.Judgments, func(j judge.Judgment) bool { return j.Kind == judge.SDP && j.Result == judge.Fail }); got != other {
			t.Errorf("through another address %v: an SDP judgment fails %v", other, got)
		}
	}
}

// TestNoPickPause judges T8 on a call through relay-2, not known, during
// which ua-b's recorder paused for 400 ms. The pause is read and T8 holds
// whichever relay comes first; the oracle has a d_dir for relay-1 alone.
func TestNoPickPause(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	item, ok := baseline.Find("g0b", "T8", "400ms")
	if !ok {
		t.Fatal("no item T8 400ms")
	}
	item.Premises = slices.DeleteFunc(slices.Clone(item.Premises), func(p baseline.Premise) bool { return p == baseline.PremiseCapture })
	run, pcaps, udps := leakG0b(t)
	viaRelay2(udps)
	in := g0bRunDir(t, run, pcaps, udps)
	in.Oracle, in.Item, in.NoPick, in.Topology.Sets = p, item, []string{"ua-a"}, nil

	eMax := *run.Injections[0].EMaxMain
	stop, cont := eMax.Add(10*time.Millisecond), eMax.Add(410*time.Millisecond)
	var polls strings.Builder
	for i := range 30 {
		at := eMax.Add(time.Duration(i-10) * 240 * time.Millisecond)
		if at.After(stop) {
			at = at.Add(400 * time.Millisecond)
		}
		fmt.Fprintf(&polls, "%d %d %d\n", at.UnixNano(), at.UnixNano()+1000, 44+3840*i)
	}
	epoch := func(t time.Time) string { return fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000) }
	wrapper := fmt.Sprintf("%s %s STOP 6\n%s %s CONT 6\n", epoch(stop), epoch(stop), epoch(cont), epoch(cont))
	out := filepath.Join(in.Dir, "ua-b", "out")
	if err := errors.Join(os.MkdirAll(out, 0o755), os.WriteFile(filepath.Join(out, "wavpoll.txt"), []byte(polls.String()), 0o644),
		os.WriteFile(filepath.Join(out, "wrapper.log"), []byte(wrapper), 0o644), wav.Write(filepath.Join(out, "rec.wav"), 8000, make([]int16, 8000))); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		res, err := Analyze(in)
		if err != nil || !res.Outcome.Holds {
			t.Errorf("%s first: T8 does not hold: %s, %v", in.Topology.Relays[0].Name, res.Why, err)
		}
		slices.Reverse(in.Topology.Relays)
	}
}

// TestCalibrateG0bPackets measures a G0b port block from the VMs' taps:
// the transit pairs ua-a's packet at its tap with ua-b's copy at its
// own, and the packet ua-a sent after E_max leaked. ua-a's recording
// runs 20 ms past its disconnect with a clean log, which leaves the run
// out as a recorder overrun.
func TestCalibrateG0bPackets(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run, pcaps, udps := portBlockG0b(t)
	in := g0bRunDir(t, run, pcaps, udps)
	in.Oracle = p
	out := filepath.Join(in.Dir, "ua-a", "out")
	log := fmt.Sprintf("02:00:10.000 %22s !Resetting jitter buffer in stream playback start\n", "strm0x1") +
		fmt.Sprintf("02:00:11.000 %22s  Port 5 (sip:ua-b@10.77.0.22) stop transmitting to port 2 (%s)\n", "conf_thread.c", g0a.RecFile)
	end := run.Injections[0].EMaxMain.Add(time.Second).UnixNano()
	poll := fmt.Sprintf("%d %d 0\n", end, end+1e5)
	if err := errors.Join(os.MkdirAll(out, 0o755), os.WriteFile(filepath.Join(out, "pjsua.log"), []byte(log), 0o644),
		os.WriteFile(filepath.Join(out, "wavpoll.txt"), []byte(poll), 0o644), wav.Write(filepath.Join(out, "rec.wav"), 8000, make([]int16, 8000))); err != nil {
		t.Fatal(err)
	}
	r, _, err := Calibrate(in, nil, calib.Gate{})
	if err != nil {
		t.Fatal(err)
	}
	ab := judge.DirKey("ua-a", "relay-1", "ua-b")
	i := slices.IndexFunc(r.Directions, func(d calib.Direction) bool { return d.Key == ab })
	if i < 0 || r.Directions[i].TransitMaxMs != 1.5 {
		t.Errorf("directions %+v; want %s with a transit of 1.5 ms", r.Directions, ab)
	}
	has := func(k judge.Key, text string) bool {
		return slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s) == k && strings.Contains(s, text) })
	}
	if !has(judge.Content(judge.NegativeDelivery), "1 packets passed the block after E_max") {
		t.Errorf("reasons %q; want the packet after E_max as a leak", r.Reasons)
	}
	if !has(judge.ExecutionRecorderOverrun, "ua-a/out/rec.wav runs 20 ms past its disconnect") {
		t.Errorf("reasons %q; want ua-a's recording left out as an overrun", r.Reasons)
	}
}

// TestCalibrateG0bSteppedBack calibrates a clean G0b run that is
// included as it is, and leaves it out, for its playout order alone, once
// ua-b gets a packet a second ahead before packet 1.
func TestCalibrateG0bSteppedBack(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run, pcaps, udps := portBlockG0b(t)
	run.CaseID, run.Variant, run.Injections, run.Outcome.Declared = "M01", "", nil, "pass"
	run.Events.FaultInjections = 0
	// Healthy captures at the UAs' taps, under the points' IDs.
	c, h := run.Captures[0], run.CaptureHealth[0]
	for _, id := range []string{"tap-ua-1", "tap-ua-2"} {
		c.ID, h.Capture = runjson.ID(id), runjson.ID(id)
		run.Captures, run.CaptureHealth = append(run.Captures, c), append(run.CaptureHealth, h)
	}
	calibrate := func(udps map[string][]capture.UDP) calib.Run {
		t.Helper()
		in := g0bRunDir(t, run, pcaps, udps)
		in.Oracle = p
		r, _, err := Calibrate(in, nil, calib.Gate{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := calibrate(udps); !r.Included {
		t.Fatalf("the clean run: left out for %q, want it included", r.Reasons)
	}
	// Timestamp 16160, 101 packets ahead of packet 1.
	ahead := append([]byte{0x80, 0, 0, 101, 0, 0, 0x3f, 0x20, 0, 0, 0, 7}, make([]byte, 160)...)
	early := udps["tap-ua-2"][0]
	early.At, early.Payload = early.At.Add(-time.Millisecond), ahead
	udps["tap-ua-2"] = append([]capture.UDP{early}, udps["tap-ua-2"]...)
	r := calibrate(udps)
	if r.Included || len(r.Reasons) != 1 || judge.KeyOf(r.Reasons[0]) != judge.ObservationPlayoutOrder {
		t.Errorf("included %t, reasons %q; want the run left out for its playout order alone", r.Included, r.Reasons)
	}
}

// TestCalibrateG0bPreCut measures the pre-cut gap at relay-1's tap, as
// the judge reads it: packet 1 leaves relay-1 999.5 ms before E_max and
// reaches ua-b's tap 1 ms later.
func TestCalibrateG0bPreCut(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run, pcaps, udps := portBlockG0b(t)
	got := udps["tap-ua-2"][0]
	got.At = got.At.Add(-time.Millisecond)
	udps["tap-worker-a"] = append([]capture.UDP{got}, udps["tap-worker-a"]...)
	in := g0bRunDir(t, run, pcaps, udps)
	in.Oracle = p
	r, _, err := Calibrate(in, nil, calib.Gate{})
	if err != nil || r.Injection == nil || r.Injection.PreCutMs != 999.5 {
		t.Errorf("injection %+v, %v; want a pre-cut gap of 999.5 ms", r.Injection, err)
	}
}

// TestAnalyzeG0bPreCut judges the port block of portBlockG0b by relay-1's
// tap, where the relay's last packet to ua-b left 10 ms before E_max;
// ua-b's own tap, as behind a netem, last saw one a second before.
func TestAnalyzeG0bPreCut(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	run, pcaps, udps := portBlockG0b(t)
	late := udps["tap-ua-2"][0]
	late.At = run.Injections[0].EMaxMain.Add(-10 * time.Millisecond)
	udps["tap-worker-a"] = append([]capture.UDP{late}, udps["tap-worker-a"]...)
	in := g0bRunDir(t, run, pcaps, udps)
	in.Oracle = p
	res, err := Analyze(in)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Analysis.Judgments, func(j judge.Judgment) bool {
		return j.Kind == judge.InjectionPreconditions && slices.Contains(j.Evidence, "block")
	})
	if i < 0 || res.Analysis.Judgments[i].Result != judge.Holds {
		t.Errorf("judgments %+v; want the block's preconditions to hold", res.Analysis.Judgments)
	}
}

// TestCalibrateG0bWidth leaves out a G0b port block wider than the g0b
// batch's 2 ms limit, and keeps one just under it.
func TestCalibrateG0bWidth(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		width time.Duration
		want  bool
	}{{3 * time.Millisecond, true}, {1900 * time.Microsecond, false}} {
		run, pcaps, udps := portBlockG0b(t)
		inj := &run.Injections[0]
		eMin := inj.EMaxMain.Add(-tc.width)
		inj.EMin, inj.EMinMain, inj.WidthMs = &eMin, &eMin, new(float64(tc.width)/float64(time.Millisecond))
		in := g0bRunDir(t, run, pcaps, udps)
		in.Oracle = p
		r, _, err := Calibrate(in, nil, calib.Gate{})
		wide := slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s) == judge.LimitInjectionWidth })
		if err != nil || wide != tc.want || r.Injection == nil {
			t.Errorf("a block %v wide: reasons %q, %v; want left out for its width %v", tc.width, r.Reasons, err, tc.want)
		}
	}
}

// TestCalibrateG0bTaps measures a G0b port block of the lab, whose run.json
// has worker-b's tap never ready: no G0b call passes it, so it leaves no
// run out, as in the judgment.
func TestCalibrateG0bTaps(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("testdata/g0b-calibration-port-block.json")
	if err != nil {
		t.Fatal(err)
	}
	run, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	var pcaps []Point
	for _, vm := range []string{"cp", "ua-1", "ua-2", "worker-a", "worker-b"} {
		pcaps = append(pcaps, Point{ID: "tap-lm-" + vm, Path: "capture/" + vm + ".pcap"})
	}
	in := g0bRunDir(t, run, pcaps, nil)
	in.Oracle = p
	in.HostPoints = map[string]string{"ua-a": "tap-lm-ua-1", "ua-b": "tap-lm-ua-2", "relay-1": "tap-lm-worker-a", "relay-2": "tap-lm-worker-b"}
	r, _, err := Calibrate(in, nil, calib.Gate{})
	if err != nil || slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s) == judge.ObservationCaptureContinuity }) {
		t.Errorf("reasons %q, %v; want none for capture continuity", r.Reasons, err)
	}
}
