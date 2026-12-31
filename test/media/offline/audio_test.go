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
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// played is a 6 s call from t0 in which ua-b's recording holds, from its
// sample 0 at t0, each packet of src's play file as it arrives every
// 20 ms, with anchors every 240 ms.
func played(p oracle.Params, src playfile.Spec) heard {
	pcm := playfile.Build(src)
	var h heard
	for i := 0; (i+1)*160 <= len(pcm); i++ {
		payload := g711.Encode(nil, pcm[i*160:(i+1)*160])
		pkt := align.Pkt{At: t0.Add(time.Duration(i) * 20 * time.Millisecond), Seq: uint16(1000 + i), TS: uint32(i * 160),
			Payload: payload, Samples: g711.Decode(nil, payload)}
		h.recv.Pkts = append(h.recv.Pkts, pkt)
		h.wav = append(h.wav, pkt.Samples...)
	}
	// The polls the anchors index, one batch of 3840 bytes each.
	h.reads = []anchors.Read{{Size: 44}}
	for k := range 4 * src.Seconds {
		at := t0.Add(100*time.Millisecond + time.Duration(k)*240*time.Millisecond).UnixNano()
		frames := (at - t0.UnixNano()) / 125000
		h.r.Ordinary = append(h.r.Ordinary, anchors.Anchor{Index: k + 1, Prev: anchors.Read{Start: at - 5e6, End: at - 5e6 + 1e5},
			At: anchors.Read{Start: at, End: at + 1e5}, Frames: frames})
		h.reads = append(h.reads, anchors.Read{Start: at, End: at + 1e5, Size: 44 + 3840*int64(k+1)})
	}
	h.disc = t0.Add(time.Duration(src.Seconds) * time.Second)
	return h
}

func TestAudio(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	spec := func(ua string, tone int) playfile.Spec {
		return playfile.Spec{UA: ua, Freq: p.Tone.Frequencies[tone], Amplitude: p.Tone.Amplitude, Seconds: 6}
	}
	a, own := spec("ua-a", 0), spec("ua-b", 1)
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	// lose takes a packet at 2.5 s out of the recording.
	lose := func(h *heard) { clear(h.wav[125*160 : 126*160]) }
	for _, tc := range []struct {
		name string
		src  playfile.Spec
		edit func(h *heard)
		want []string
	}{
		{"clean", a, nil, []string{"pass holds", "own-frequency holds", "crosstalk holds"}},
		{"lost packet", a, lose, []string{"pass void derivation/clean-match", "own-frequency holds", "crosstalk holds"}},
		{"lost packet, no recorder disconnect", a, func(h *heard) { lose(h); h.disc = time.Time{} },
			[]string{"pass void observation-requirement/disconnect-log", "own-frequency holds", "crosstalk holds"}},
		// A relay that echoes plays ua-b its own file.
		{"echo", own, nil, []string{"pass fail acceptance-limit/p-percent", "own-frequency fail content/own-frequency", "crosstalk holds"}},
		{"no play file", spec("ua-c", 2), nil, []string{"pass void observation-requirement/markers", "own-frequency void observation-requirement/markers",
			"crosstalk void observation-requirement/markers"}},
		{"a packet a second late", a, late, []string{"pass void observation-requirement/playout-order",
			"own-frequency void observation-requirement/playout-order", "crosstalk void observation-requirement/playout-order"}},
	} {
		h := played(p, tc.src)
		h.play, h.own = a, own
		if tc.edit != nil {
			tc.edit(&h)
		}
		m, js, _ := audio(d, h, p, b, judge.Interval{From: t0, To: t0.Add(6 * time.Second)}, nil, 1, 0, true)
		var got []string
		for _, j := range js {
			s := fmt.Sprintf("%s %s", j.Kind, j.Result)
			if len(j.Reasons) > 0 {
				s += " " + string(judge.KeyOf(j.Reasons[0]))
			}
			got = append(got, s)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: judgments %q (%v), want %q", tc.name, got, js, tc.want)
		}
		if tc.name == "clean" && (len(m.Frames) != 2*len(h.recv.Pkts) || m.Coverage == nil) {
			t.Errorf("clean: %d frames, coverage %v, want %d frames and a coverage", len(m.Frames), m.Coverage, 2*len(h.recv.Pkts))
		}
	}
	noWindow := judge.ObservationInput.Reason("the recording has no PASS window of the call")
	for _, tc := range []struct {
		name           string
		call, recorded time.Duration
		open           []string
		want           []string
	}{
		{"a call of 1 s", time.Second, 6 * time.Second, nil, []string{noWindow}},
		{"a call of 1 s, no BYE", time.Second, 6 * time.Second, []string{noBYE}, []string{noBYE, noWindow}},
		{"a recording of 0.5 s", 6 * time.Second, 500 * time.Millisecond, nil, []string{noWindow}},
	} {
		h := played(p, a)
		h.play, h.own, h.wav = a, own, h.wav[:tc.recorded.Milliseconds()*8]
		h.r.Ordinary = slices.DeleteFunc(h.r.Ordinary, func(x anchors.Anchor) bool { return x.Frames > int64(len(h.wav)) })
		_, js, _ := audio(d, h, p, b, judge.Interval{From: t0, To: t0.Add(tc.call)}, tc.open, 1, 0, true)
		if len(js) != 3 || slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Result != judge.Void || !slices.Equal(j.Reasons, tc.want) }) {
			t.Errorf("%s: %+v, want three voids for %q", tc.name, js, tc.want)
		}
	}
}

// TestAudioEndMarker looks for the last marker before the BYE in a call of
// 6 s whose recording may end in silence if it is not clean.
func TestAudioEndMarker(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	own := playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	at := playfile.MarkerStart(a, 5)
	for _, tc := range []struct {
		name  string
		edit  func(h *heard)
		bye   time.Duration
		open  []string
		clean bool
		want  *analysis.EndMarker
	}{
		{"found", func(*heard) {}, 5500 * time.Millisecond, nil, true, &analysis.EndMarker{Status: judge.EndLocated, Second: 5, Pos: at}},
		{"overwritten", func(h *heard) { copy(h.wav[at:], h.wav[at-800:at-640]) }, 5500 * time.Millisecond, nil, true, &analysis.EndMarker{Status: judge.EndNotLocated, Second: 5, Pos: -1}},
		{"an earlier BYE", func(*heard) {}, 4500 * time.Millisecond, nil, true, &analysis.EndMarker{Status: judge.EndLocated, Second: 4, Pos: playfile.MarkerStart(a, 4)}},
		{"not clean", func(*heard) {}, 5500 * time.Millisecond, nil, false, nil},
		{"no BYE", func(*heard) {}, 6 * time.Second, []string{noBYE}, true, nil},
	} {
		h := played(p, a)
		h.play, h.own = a, own
		tc.edit(&h)
		m, js, _ := audio(judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}, h, p, b, judge.Interval{From: t0, To: t0.Add(tc.bye)}, tc.open, 1, 0, tc.clean)
		if !reflect.DeepEqual(m.EndMarker, tc.want) {
			t.Errorf("%s: end marker %+v, want %+v", tc.name, m.EndMarker, tc.want)
		}
		// A marker that is not there is not judged beside the lost samples.
		if slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Result == judge.Fail }) {
			t.Errorf("%s: judgments %+v, want no violation", tc.name, js)
		}
	}
}

// The capture has its first 50 packets in swapped pairs, so pjmedia's
// source probation ends at packet 50. The recording starts at packet 51 and
// has the tone before marker 2, whole or without packet 90.
func TestCleanMismatch(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	src := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	for _, lost := range []int{0, 90} {
		h := played(p, src)
		h.play = src
		clear(h.wav[:51*160])
		var want []int
		if lost > 0 {
			clear(h.wav[lost*160 : (lost+1)*160])
			want = []int{lost}
		}
		for i := 0; i < 50; i += 2 {
			x, y := &h.recv.Pkts[i], &h.recv.Pkts[i+1]
			x.At, y.At = y.At, x.At
			*x, *y = *y, *x
		}
		_, _, placed, err := place(h, p)
		if err != nil {
			t.Fatal(err)
		}
		if got := cleanMismatch(h, placed, p, b); !slices.Equal(got, want) {
			t.Errorf("without packet %d: mismatched packets %v, want %v", lost, got, want)
		}
	}
}

// Each packet is played 560 ms after it arrived by clocks 20 ms apart, so
// the jitter buffer can be full. The recording skips packet 125, which
// counts as removed only if pjsua logged as many discarded frames.
func TestCleanMismatchFullBuffer(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	src := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	h := played(p, src)
	h.play = src
	h.wav = slices.Delete(h.wav, 125*160, 126*160)
	for i := range h.recv.Pkts {
		h.recv.Pkts[i].At = h.recv.Pkts[i].At.Add(-560 * time.Millisecond)
	}
	h.clk.EpsilonRel = int64(20 * time.Millisecond)
	_, _, placed, err := place(h, p)
	if err != nil {
		t.Fatal(err)
	}
	for discards, want := range map[int][]int{0: {125}, 2: nil} {
		h.discards = discards
		if got := cleanMismatch(h, placed, p, b); !slices.Equal(got, want) {
			t.Errorf("%d frames discarded: mismatched packets %v, want %v", discards, got, want)
		}
	}
}

// Without marker 2 in the recording, only its arrival places the tone before
// it, and only if an anchor follows marker 3's first frame, the next placed.
func TestPlaceUpToLastAnchor(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	own := playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	for _, tc := range []struct {
		last  int64 // the last anchor's frames
		exact bool
	}{{25760, true}, {23840, false}} {
		h := played(p, a)
		h.play, h.own = a, own
		clear(h.wav[16000:16160])
		h.r.Ordinary = slices.DeleteFunc(h.r.Ordinary, func(x anchors.Anchor) bool { return x.Frames > tc.last })
		_, _, placed, err := place(h, p)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(placed, func(x align.Placed) bool { return x.Content == 12000 })
		if got := placed[i]; (got.Method == align.Exact) != tc.exact {
			t.Errorf("last anchor at frame %d: %+v, want exact %v", tc.last, got, tc.exact)
		}
	}
}

// TestAudioSilenceAtMarkers silences a 20 s recording around markers, which
// are then not located: the sound missing there is in no cell, so only as
// much of it as may be missing elsewhere leaves a PASS. A recorder that may
// have stopped for long leaves the tone around such a marker unplaced.
func TestAudioSilenceAtMarkers(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 20}
	own := playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 20}
	for _, tc := range []struct {
		name          string
		before, after int // samples silenced before and after the start of every step-th second plus shift
		step, shift   int
		stop          int64 // ms the recorder stopped for
		want          string
	}{
		{"one marker", 0, 160, 10, 0, 0, "holds"},
		{"one marker, a stop of 200 ms", 0, 160, 10, 0, 200, "holds"},
		{"one marker, a stop of 300 ms", 0, 160, 10, 0, 300, "void observation-requirement/coverage"},
		{"200 ms at one marker", 800, 800, 10, 0, 0, "holds"},
		{"200 ms at every second marker", 800, 800, 2, 0, 0, "void observation-requirement/coverage"},
		{"300 ms at every second marker", 1200, 1200, 2, 0, 0, "void observation-requirement/coverage"},
		{"300 ms at each marker", 1200, 1200, 1, 0, 0, "void observation-requirement/coverage"},
		{"200 ms in the middle of every second second", 800, 800, 2, 4000, 0, "fail acceptance-limit/p-percent"},
	} {
		h := played(p, a)
		h.play, h.own = a, own
		for sec := tc.step; sec < 19; sec += tc.step {
			at := 8000*sec + tc.shift
			clear(h.wav[at-tc.before : at+tc.after])
		}
		for k := 40; k < len(h.r.Ordinary); k++ {
			h.r.Ordinary[k].Prev.Start += tc.stop * 1e6
			h.r.Ordinary[k].At.End += tc.stop * 1e6
		}
		_, js, _ := audio(judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}, h, p, b, judge.Interval{From: t0, To: t0.Add(20 * time.Second)}, nil, 1, 0, false)
		got := string(js[0].Result)
		if len(js[0].Reasons) > 0 {
			got += " " + string(judge.KeyOf(js[0].Reasons[0]))
		}
		if got != tc.want {
			t.Errorf("%s: pass %s %q, want %s", tc.name, got, js[0].Reasons, tc.want)
		}
	}
}

// late captures packet 10 again after the call's last, 100 frames or
// more behind it.
func late(h *heard) { h.recv.Pkts = append(h.recv.Pkts, h.recv.Pkts[10]) }

// onVM puts h's anchors and recorder disconnect on a VM's clock theta
// ahead of the host's, within epsilon_rel |theta|.
func onVM(h *heard, theta time.Duration) {
	for i := range h.r.Ordinary {
		a := &h.r.Ordinary[i]
		for _, rd := range []*anchors.Read{&a.Prev, &a.At} {
			rd.Start += int64(theta)
			rd.End += int64(theta)
		}
	}
	h.disc = h.disc.Add(theta)
	h.clk = judge.Clocks{VM: true, EpsilonRel: int64(max(theta, -theta))}
}

// TestReaches compares reaches with grid.Pass from each start, or to each
// end, every half cell. In the recordings each letter is a cell: p has the
// peer's tone, s is silent and x is a marker's.
func TestReaches(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	th := grid.Thresholds{CellDb: b.Detection.Cell.MidpointDb, SubDb: b.Detection.Subwindow.MidpointDb}
	cover := grid.Coverage{MinCells: p.Counts.MinCells, CMin: p.Coverage.CMin, GMax: int64(p.Coverage.GMaxMs * 8)}
	const cell = 800
	run := strings.Repeat
	for _, tc := range []struct {
		rec  string
		want bool // from a start to the last cell
	}{
		{run("p", 40), true},
		{run("s", 40), false},
		{run("p", 20) + run("s", 20), false},
		{run("s", 20) + run("p", 20), true},
		{run("s", 38) + "pp", true}, // enough, in too few cells for a PASS
		{run("p", 39) + "s", true},
		{run("p", 38) + "ss", false},
		{run("p", 5) + run("s", 35), false},
		{run("sp", 20), true},
		{run("ps", 20), false},
		{run("p", 5), true},
		{run("s", 5), false},
		{run("s", 20) + run("x", 20), false},
		{run("s", 20) + run("x", 10) + run("p", 10), true},
		{run("x", 40), false},
	} {
		var masks []grid.Exclude
		for i, c := range tc.rec {
			if c == 'x' {
				masks = append(masks, grid.Exclude{Span: grid.Span{From: int64(i) * cell, To: int64(i+1) * cell}})
			}
		}
		n := int64(len(tc.rec)) * cell
		plan := func(from, to int64) ([]grid.Cell, grid.Levels) {
			cells := grid.Plan(n, grid.Span{From: from, To: to}, masks, p.Grid)
			var l grid.Levels
			for _, c := range cells {
				v := [4]float64{-90, -90, -90, -90}
				l.Subs = append(l.Subs, slices.Repeat([][4]float64{v}, len(c.Subs)))
				if tc.rec[c.Index] == 'p' {
					v[0] = 0
				}
				l.Cells = append(l.Cells, v)
			}
			return cells, l
		}
		enough := func(from, to int64) bool {
			cells, l := plan(from, to)
			res := grid.Pass(grid.Span{From: from, To: to}, cells, l, Roles(p, 0), th, cover, b.P)
			return res.Participating > 0 && !slices.Contains(res.Reasons, string(judge.AcceptancePPercent))
		}
		var back, forth bool
		for at := int64(0); at < n; at += cell / 2 {
			back, forth = back || enough(at, n), forth || enough(0, n-at)
		}
		cells, l := plan(0, n)
		if got := reaches(cells, l, 0, th.CellDb, b.P, true); got != back || got != tc.want {
			t.Errorf("%s: reaches back is %v, by grid.Pass %v, want %v", tc.rec, got, back, tc.want)
		}
		if got := reaches(cells, l, 0, th.CellDb, b.P, false); got != forth {
			t.Errorf("%s: reaches is %v, by grid.Pass %v", tc.rec, got, forth)
		}
	}
}

// TestAudioVMClock judges recordings whose anchors and recorder
// disconnect are read on a VM's clock 400 ms ahead of the host's.
func TestAudioVMClock(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	own := playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	for _, tc := range []struct {
		name  string
		edit  func(h *heard)
		clean bool
		want  []string
	}{
		// Taken at 0 ms, the anchors would start the PASS window at 0.84 s.
		{"own tone up to 1 s", func(h *heard) { copy(h.wav, playfile.Build(own)[:8000]) }, false,
			[]string{"pass holds", "own-frequency holds", "crosstalk holds"}},
		// The packet at 5.3 s comes within 800 ms of the disconnect at 6 s.
		{"packet lost at 5.3 s", func(h *heard) { clear(h.wav[265*160 : 266*160]) }, true,
			[]string{"pass holds", "own-frequency holds", "crosstalk holds"}},
		{"void clock", func(h *heard) { h.clockVoid = []string{"declared-limit/epsilon-rel: 25 ms during the run, over 20 ms"} }, false,
			[]string{"pass void declared-limit/epsilon-rel", "own-frequency void declared-limit/epsilon-rel", "crosstalk void declared-limit/epsilon-rel"}},
	} {
		h := played(p, a)
		h.play, h.own, h.probes = a, own, "probe-ua-2"
		tc.edit(&h)
		onVM(&h, 400*time.Millisecond)
		_, js, _ := audio(d, h, p, b, judge.Interval{From: t0, To: t0.Add(6 * time.Second)}, nil, 1, 0, tc.clean)
		var got []string
		for _, j := range js {
			s := fmt.Sprintf("%s %s", j.Kind, j.Result)
			if len(j.Reasons) > 0 {
				s += " " + string(judge.KeyOf(j.Reasons[0]))
			}
			got = append(got, s)
			if !slices.Equal(j.Evidence, []string{"ua-b-wav", "probe-ua-2"}) {
				t.Errorf("%s: %s on %q, want ua-b-wav and probe-ua-2", tc.name, j.Kind, j.Evidence)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: judgments %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestAudioMix judges a play file that mixes in a third tone from its
// third second, as self-test 4a's does: crosstalk fails, and the third
// tone came in where the file mixes it in.
func TestAudioMix(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6,
		Mix: &playfile.Mix{Freq: p.Tone.Frequencies[2], FromSecond: 3}}
	h := played(p, a)
	h.play, h.own = a, playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	m, js, mix := audio(judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}, h, p, b, judge.Interval{From: t0, To: t0.Add(6 * time.Second)}, nil, 1, 0, false)
	if js[2].Kind != judge.Crosstalk || js[2].Result != judge.Fail {
		t.Errorf("crosstalk %+v, want it to fail", js[2])
	}
	if mix == nil || !mix.Holds() || m.Mix == nil || !m.Mix.Holds {
		t.Errorf("mix %+v, analysis %+v, want one that holds", mix, m.Mix)
	}
}

// TestNegativeAudio cuts ua-a's tone to ua-b in a 6 s call, or leaves
// it alone as an injection that cuts the other direction does.
func TestNegativeAudio(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	// The approved podman batch's threshold; anchors 240 ms apart are under it.
	b.AnchorGapMs.PortBlock.ThresholdMs = 255.06
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	own := playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	// stall writes the anchors after at 400 ms late, as a pjsua stopped
	// for 400 ms at at would.
	stall := func(at time.Duration) func(h *heard) {
		return func(h *heard) {
			for i, an := range h.r.Ordinary {
				if an.At.Start > t0.Add(at).UnixNano() {
					an.Prev.Start, an.Prev.End = an.Prev.Start+4e8, an.Prev.End+4e8
					an.At.Start, an.At.End = an.At.Start+4e8, an.At.End+4e8
					h.r.Ordinary[i] = an
				}
			}
		}
	}
	// cut ends the relayed packets at the injection and silences the rest.
	cut := func(h heard, at time.Duration) heard {
		n := int(at / (20 * time.Millisecond))
		h.recv.Pkts = h.recv.Pkts[:n]
		clear(h.wav[n*160:])
		return h
	}
	// key is a judgment's kind, result and first reason's key.
	key := func(j judge.Judgment) string {
		s := fmt.Sprintf("%s %s", j.Kind, j.Result)
		if len(j.Reasons) > 0 {
			s += " " + string(judge.KeyOf(j.Reasons[0]))
		}
		return s
	}
	bye := t0.Add(6 * time.Second)
	for _, tc := range []struct {
		name string
		at   time.Duration
		cut  bool
		edit func(h *heard)
		want []string
	}{
		{"cut", 2 * time.Second, true, nil, []string{"injection-preconditions holds", "negative-audio holds"}},
		{"not cut", 2 * time.Second, false, nil, []string{"injection-preconditions holds", "negative-audio fail content/negative-audio"}},
		{"too late", 3500 * time.Millisecond, true, nil,
			[]string{"injection-preconditions injection-invalid observation-requirement/negative-window-cells", "negative-audio holds"}},
		{"no cell left", 5 * time.Second, true, nil, []string{"injection-preconditions injection-invalid observation-requirement/negative-window-cells",
			"negative-audio void observation-requirement/negative-window-cells"}},
		{"cut, on a VM's clock within 700 ms", 2 * time.Second, true, func(h *heard) { h.clk = judge.Clocks{VM: true, EpsilonRel: 7e8} },
			[]string{"injection-preconditions injection-invalid observation-requirement/negative-window-cells", "negative-audio holds"}},
		{"no anchor", 2 * time.Second, true, func(h *heard) { h.r = anchors.Result{Void: "no anchor"} }, []string{"negative-audio void derivation/no-anchor"}},
		{"no recording", 2 * time.Second, true, func(h *heard) { h.wav = nil }, []string{"negative-audio void observation-requirement/input"}},
		{"recorder stopped 400 ms after the injection", 2 * time.Second, true, stall(2100 * time.Millisecond),
			[]string{"negative-audio void sample-tolerance/anchor-gap"}},
		{"recording cut short", 2 * time.Second, true, func(h *heard) { h.wav = h.wav[:3*8000] }, []string{"negative-audio void observation-requirement/input"}},
		{"not cut, a packet a second late", 2 * time.Second, false, late, []string{"negative-audio void observation-requirement/playout-order"}},
	} {
		h := played(p, a)
		h.play, h.own = a, own
		if tc.cut {
			h = cut(h, tc.at)
		}
		if tc.edit != nil {
			tc.edit(&h)
		}
		inj := judge.Interval{From: t0.Add(tc.at), To: t0.Add(tc.at + time.Millisecond)}
		var got []string
		for _, j := range negativeAudio(d, h, p, b, inj, "port-block", "relay-1", bye, 0) {
			got = append(got, key(j))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	inj := judge.Interval{From: t0.Add(2 * time.Second), To: t0.Add(2*time.Second + time.Millisecond)}
	// Played 700 ms late, over the derived delay of 515 ms, a derived tail
	// is void; a measured one, which this delay does not touch, is not.
	delayed := cut(played(p, a), 4*time.Second)
	delayed.play, delayed.own = a, own
	delayed.wav = append(make([]int16, 5600), delayed.wav[:len(delayed.wav)-5600]...)
	at4 := judge.Interval{From: t0.Add(4 * time.Second), To: t0.Add(4*time.Second + time.Millisecond)}
	derived := b
	derived.BracketWidthTolMs = -1
	if js := negativeAudio(d, delayed, p, derived, at4, "port-block", "relay-1", bye, 0); len(js) != 1 || key(js[0]) != "negative-audio void derivation/tail-bound-exceeded" || !strings.Contains(js[0].Reasons[0], " for packet 1004,") {
		t.Errorf("own delay over the derived one: %+v, want negative-audio void for the tail bound of packet 1004", js)
	}
	if js := negativeAudio(d, delayed, p, b, at4, "port-block", "relay-1", bye, 0); slices.ContainsFunc(js, func(j judge.Judgment) bool { return j.Result == judge.Void }) {
		t.Errorf("own delay over the derived one, measured tail: %+v, want no void", js)
	}
	js := negativeAudio(d, cut(played(p, a), 2*time.Second), p, b, inj, "port-block", "relay-1", time.Time{}, 0)
	if got := key(js[0]); len(js) != 1 || got != "negative-audio void observation-requirement/input" {
		t.Errorf("no BYE: %q of %d, want negative-audio void observation-requirement/input alone", got, len(js))
	}
	// The probes of the VM's clock are evidence, which run.json's rule
	// voids with that clock.
	h := cut(played(p, a), 2*time.Second)
	h.play, h.own, h.clk, h.probes = a, own, judge.Clocks{VM: true, EpsilonRel: 1e6}, "probe-ua-2"
	js = negativeAudio(d, h, p, b, inj, "port-block", "relay-1", bye, 0)
	for _, j := range js {
		if !slices.Equal(j.Evidence, []string{"ua-b-wav", "probe-ua-2"}) {
			t.Errorf("on a VM's clock: %s on %q, want ua-b-wav and probe-ua-2", j.Kind, j.Evidence)
		}
	}
	// Only the window needs the d_dir, which relay-2 has none of.
	if js := negativeAudio(d, h, p, b, inj, "port-block", "relay-2", bye, 0); len(js) != 1 || key(js[0]) != "negative-audio void observation-requirement/input" {
		t.Errorf("without a d_dir: %+v, want negative-audio void for the input", js)
	}
	stall(2100 * time.Millisecond)(&h)
	if js := negativeAudio(d, h, p, b, inj, "port-block", "relay-2", bye, 0); len(js) != 1 || key(js[0]) != "negative-audio void sample-tolerance/anchor-gap" {
		t.Errorf("without a d_dir, recorder stopped 400 ms: %+v, want negative-audio void for the anchor gap", js)
	}
	// The PASS from E_max of a direction the injection leaves alone.
	for _, tc := range []struct {
		name string
		edit func(h *heard)
		bye  time.Time
		want string
	}{
		{"unaffected", func(*heard) {}, bye, "injection-preconditions holds"},
		{"unaffected, silent from 3 s", func(h *heard) { clear(h.wav[3*8000:]) }, bye,
			"injection-preconditions injection-invalid observation-requirement/unaffected-pass"},
		{"unaffected, no recording", func(h *heard) { h.wav = nil }, bye, "injection-preconditions void observation-requirement/input"},
		{"unaffected, no BYE", func(*heard) {}, time.Time{}, "injection-preconditions void observation-requirement/input"},
		{"unaffected, a packet a second late", late, bye, "injection-preconditions void observation-requirement/playout-order"},
	} {
		h := played(p, a)
		h.play, h.own = a, own
		tc.edit(&h)
		if got := key(unaffected(d, h, p, b, inj, tc.bye, 0)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestPreCells judges the cells before an injection at 4 s of a 6 s call.
func TestPreCells(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	own := playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	inj := judge.Interval{From: t0.Add(4 * time.Second), To: t0.Add(4*time.Second + time.Millisecond)}
	var connect time.Time
	for _, tc := range []struct {
		name   string
		edit   func(h *heard)
		result judge.Result
		key    judge.Key
	}{
		{"tone", func(*heard) {}, judge.Holds, ""},
		// As T5's pre-block does from 3 s.
		{"silent from 3 s", func(h *heard) { clear(h.wav[3*8000:]) }, judge.InjectionInvalid, judge.ObservationPreInjectionCells},
		{"no anchor", func(h *heard) { h.r = anchors.Result{Void: "no anchor"} }, judge.Void, judge.DerivationNoAnchor},
		{"no recording", func(h *heard) { h.wav = nil }, judge.Void, judge.ObservationInput},
		{"recording cut short", func(h *heard) { h.wav = h.wav[:2*8000] }, judge.Void, judge.ObservationInput},
		{"no connect", func(*heard) { connect = time.Time{} }, judge.Void, judge.ObservationInput},
		{"injection within a second of the connect", func(*heard) { connect = t0.Add(3500 * time.Millisecond) }, judge.Void, judge.ObservationInput},
		// Taken at 0 ms, anchors 400 ms behind would end the cells at 4.18 s.
		{"silent from 4 s, on a VM's clock 400 ms behind", func(h *heard) { clear(h.wav[4*8000:]); onVM(h, -400*time.Millisecond) }, judge.Holds, ""},
		{"void clock", func(h *heard) { h.clockVoid = []string{"environment-assumption/clock-step: chronyd stepped the clock"} },
			judge.Void, "environment-assumption/clock-step"},
		{"a packet a second late", late, judge.Void, judge.ObservationPlayoutOrder},
		{"jitter buffer restart", func(h *heard) { h.restarts = []time.Time{t0.Add(2 * time.Second)} }, judge.Void, judge.ObservationPlayoutOrder},
	} {
		h := played(p, a)
		h.play, h.own = a, own
		connect = t0
		tc.edit(&h)
		j := preCells(d, h, Input{Oracle: p}, b, inj, connect, 0)
		var key judge.Key
		if len(j.Reasons) > 0 {
			key = judge.KeyOf(j.Reasons[0])
		}
		if j.Kind != judge.InjectionPreconditions || j.Result != tc.result || key != tc.key {
			t.Errorf("%s: %s %s %v, want %s %q", tc.name, j.Kind, j.Result, j.Reasons, tc.result, tc.key)
		}
	}
	// In T2 the cells end where the relay's pause began, here at 3 s.
	dir := t.TempDir()
	line := fmt.Sprintf("%s pause dravoip-g0a-relay-1: [%s, %s]: ok\n", t0.Add(3200*time.Millisecond).Format(time.RFC3339Nano),
		t0.Add(3*time.Second).Format(time.RFC3339Nano), t0.Add(3200*time.Millisecond).Format(time.RFC3339Nano))
	if err := os.WriteFile(filepath.Join(dir, "g0run.log"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		item string
		want judge.Result
	}{{"T2", judge.Holds}, {"M20", judge.InjectionInvalid}} {
		h := played(p, a)
		h.play, h.own = a, own
		clear(h.wav[3*8000:])
		in := Input{Dir: dir, Oracle: p, Item: baseline.Item{CaseID: tc.item}}
		if j := preCells(d, h, in, b, inj, t0, 0); j.Result != tc.want {
			t.Errorf("%s silent from its pause at 3 s: %s %v, want %s", tc.item, j.Result, j.Reasons, tc.want)
		}
	}
}

// TestExcludesUnlocatedMarker excludes a marker that was received whole
// but not located by the brackets of its frames, not by position -1.
func TestExcludesUnlocatedMarker(t *testing.T) {
	play := playfile.Spec{UA: "ua-a", Seconds: 2}
	m0, m1 := playfile.MarkerStart(play, 0), playfile.MarkerStart(play, 1)
	hits := []align.MarkerHit{{Second: 0, Content: m0, Pos: 400, Method: align.Exact}, {Second: 1, Content: m1, Pos: -1, Method: align.Unplaced}}
	placed := []align.Placed{
		{Content: m0 + playfile.MarkerSamples, Method: align.Exact, Pos: 560, Lo: 560, Hi: 560},
		{Content: m1, Method: align.Bracketed, Pos: -1, Lo: 8100, Hi: 8500},
		{Content: m1 + 80, Method: align.Bracketed, Pos: -1, Lo: 8180, Hi: 8580},
	}
	want := []grid.Exclude{{Span: grid.Span{From: 400, To: 560}}, {Span: grid.Span{From: 8100, To: 8580}, Bracket: true},
		{Span: grid.Span{From: 8180, To: 8660}, Bracket: true}}
	if got := excludes(play, hits, placed); !slices.Equal(got, want) {
		t.Errorf("excludes = %+v, want %+v", got, want)
	}
}

// TestExcludesPlacedFramesOfUnlocatedMarker excludes the frames that carry
// a marker not located when they were placed by content, spilling as a
// located marker does when the packet after it was not matched exactly.
func TestExcludesPlacedFramesOfUnlocatedMarker(t *testing.T) {
	play := playfile.Spec{UA: "ua-a", Seconds: 1}
	m := playfile.MarkerStart(play, 0)
	hits := []align.MarkerHit{{Second: 0, Content: m, Pos: -1, Method: align.Unplaced}}
	placed := []align.Placed{
		{Content: m, Method: align.Exact, Pos: 8000, Lo: 8000, Hi: 8000},
		{Content: m + 80, Method: align.Correlated, Pos: 8080, Lo: 8080, Hi: 8080},
		{Content: m + playfile.MarkerSamples, Method: align.Correlated, Pos: 8160, Lo: 8160, Hi: 8160},
	}
	want := []grid.Exclude{{Span: grid.Span{From: 8000, To: 8080}, Spill: true}, {Span: grid.Span{From: 8080, To: 8160}, Spill: true}}
	if got := excludes(play, hits, placed); !slices.Equal(got, want) {
		t.Errorf("excludes = %+v, want %+v", got, want)
	}
}

// TestExcludesLocatedMarkers excludes each located marker at its position
// alone, spilling only when the packet after it was not matched exactly.
func TestExcludesLocatedMarkers(t *testing.T) {
	play := playfile.Spec{UA: "ua-a", Seconds: 2}
	m0, m1 := playfile.MarkerStart(play, 0), playfile.MarkerStart(play, 1)
	hits := []align.MarkerHit{{Second: 0, Content: m0, Pos: 400, Method: align.Exact}, {Second: 1, Content: m1, Pos: 8400, Method: align.Exact}}
	placed := []align.Placed{
		{Content: m0, Method: align.Exact, Pos: 400, Lo: 400, Hi: 400},
		{Content: m0 + playfile.MarkerSamples, Method: align.Exact, Pos: 560, Lo: 560, Hi: 560},
		{Content: m1, Method: align.Exact, Pos: 8400, Lo: 8400, Hi: 8400},
		{Content: m1 + playfile.MarkerSamples, Method: align.Correlated, Pos: 8560, Lo: 8560, Hi: 8560},
	}
	want := []grid.Exclude{{Span: grid.Span{From: 400, To: 560}}, {Span: grid.Span{From: 8400, To: 8560}, Spill: true}}
	if got := excludes(play, hits, placed); !slices.Equal(got, want) {
		t.Errorf("excludes = %+v, want %+v", got, want)
	}
}

// TestNegativeWhole judges a direction with no RTP over its whole
// recording, which is not aligned: silence holds, the peer's tone fails,
// and no recording is void.
func TestNegativeWhole(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6}
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	call := judge.Interval{From: t0, To: t0.Add(6 * time.Second)}
	silent := heard{wav: make([]int16, 6*8000), r: anchors.Result{Void: "no anchor"}}
	for _, tc := range []struct {
		name string
		h    heard
		want []judge.Result
	}{
		{"silence", silent, []judge.Result{judge.Holds, judge.Holds}},
		{"the peer's tone", played(p, a), []judge.Result{judge.Holds, judge.Fail}},
		{"no recording", heard{}, []judge.Result{judge.Void}},
	} {
		var got []judge.Result
		for _, j := range negativeWhole(d, tc.h, p, b, call, 0) {
			got = append(got, j.Result)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
