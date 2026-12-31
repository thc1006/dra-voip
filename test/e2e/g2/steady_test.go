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

package g2

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// started is a pjsua log whose recording starts at 12:00:00.020.
var started = fmt.Sprintf("12:00:00.000 %22s  Resetting jitter buffer in stream playback start\n", "strm0x7f00")

// drainAt is the drain of the tests, 10 s into the recordings.
var drainAt = time.Date(2026, 12, 17, 12, 0, 10, 0, time.UTC)

// tones are two minutes of each tone.
var tones = sync.OnceValue(func() (all [len(tone.Frequencies)][]int16) {
	for i, hz := range tone.Frequencies {
		all[i] = tone.Sine(hz, g0a.ToneAmplitude, 0, 8000, 120*8000)
	}
	return all
})

// recording returns seconds of the tone of UA of, silent from second
// gap for a second, unless gap is negative.
func recording(t *testing.T, top topology.Topology, of string, seconds, gap int) []int16 {
	t.Helper()
	u, err := top.UA(of)
	if err != nil {
		t.Fatal(err)
	}
	s := slices.Clone(tones()[u.Tone][:seconds*8000])
	if gap >= 0 {
		clear(s[gap*8000 : (gap+1)*8000])
	}
	return s
}

func TestSteady(t *testing.T) {
	t.Parallel()
	top, err := CallTopology("n", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 30 * time.Second}
	for _, tc := range []struct {
		name    string
		gapA    int    // the second ua-a heard nothing; -1 for none; -2 its own tone at 2 % in second 12; -3, -4, -5 silent 9.15 s to 10.85 s, 12 s to 12.3 s, 12 s to 12.32 s; -6 at a tenth from 12 s to 12.4 s
		logB    string // ua-b's pjsua.log
		drainAt time.Time
		want    string // in the error; "" for none
	}{
		{name: "passes", gapA: -1, logB: started, drainAt: drainAt},
		{name: "gap at the drain", gapA: 10, logB: started, drainAt: drainAt,
			want: "ua-a does not hear ua-b throughout: second 10 of the recording, 12:00:10: 1031 Hz magnitude 0, under 3.28e+06"},
		// As around a frame the jitter buffer concealed (ua-b's second 49 in
		// a kind run: its own tone at 1.3 % of the peer's).
		{name: "trace of the own tone", gapA: -2, logB: started, drainAt: drainAt},
		// Each second keeps 150 ms of the tone, enough for the floor.
		{name: "1.7 s across a second", gapA: -3, logB: started, drainAt: drainAt,
			want: "ua-a does not hear ua-b throughout: more than 15 frames of 20 ms under a quarter of the tone from 12:00:09.180"},
		{name: "300 ms silent", gapA: -4, logB: started, drainAt: drainAt},
		{name: "400 ms at a tenth", gapA: -6, logB: started, drainAt: drainAt, want: "more than 15 frames of 20 ms under a quarter of the tone from 12:00:12.020"},
		{name: "320 ms silent", gapA: -5, logB: started, drainAt: drainAt, want: "more than 15 frames of 20 ms under a quarter of the tone from 12:00:12.020"},
		{name: "gap in the first second", gapA: 0, logB: started, drainAt: drainAt},
		{name: "gap in the last second", gapA: 29, logB: started, drainAt: drainAt},
		{name: "gap late in the drain", gapA: 25, logB: started, drainAt: drainAt, want: "ua-a does not hear ua-b throughout: second 25"},
		{name: "drain before the call", gapA: -1, logB: started, drainAt: drainAt.Add(-8 * time.Second),
			want: "ua-a does not hear ua-b throughout: the drain at 12:00:02 is not 5s inside the recording from 12:00:00 to 12:00:30"},
		{name: "drain at the end", gapA: -1, logB: started, drainAt: drainAt.Add(17 * time.Second), want: "the drain at 12:00:27 is not 5s inside"},
		{name: "no playback", gapA: -1, logB: "", drainAt: drainAt, want: "ua-b does not hear ua-a throughout: pjsua.log has no playback start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, ua := range []struct {
				name, of, log string
				gap           int
			}{{"ua-a", "ua-b", started, tc.gapA}, {"ua-b", "ua-a", tc.logB, -1}} {
				out := filepath.Join(dir, ua.name, "out")
				if err := os.MkdirAll(out, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(out, "pjsua.log"), []byte(ua.log), 0o644); err != nil {
					t.Fatal(err)
				}
				rec := recording(t, top, ua.of, 30, max(ua.gap, -1))
				switch ua.gap {
				case -3:
					clear(rec[9*8000+1200 : 10*8000+6800])
				case -4:
					clear(rec[12*8000 : 12*8000+2400])
				case -5:
					clear(rec[12*8000 : 12*8000+2560])
				case -6:
					for k := 12 * 8000; k < 12*8000+3200; k++ {
						rec[k] /= 10
					}
				}
				if ua.gap == -2 {
					for k, v := range recording(t, top, ua.name, 1, -1) {
						rec[12*8000+k] += v / 50
					}
				}
				if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, rec); err != nil {
					t.Fatal(err)
				}
			}
			err := Steady(dir, top, c, tc.drainAt)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Steady() = %v, want %q in it", err, tc.want)
			}
		})
	}
}

// Throughout looks at each second and Heard at the middle one, which is
// from 14.5 s to 15.5 s here. path judge -refreshed wants Throughout alone.
func TestThroughout(t *testing.T) {
	t.Parallel()
	top := topology.G0a()
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 30 * time.Second}
	for _, tc := range []struct {
		name          string
		seconds, from int    // ua-a's recording, silent from second from
		echo          [3]int // from sample, to sample, ua-a's own tone at 1/n
		heard         bool
		results       string // Throughout's, for the peer's tone and for its own
		want          string // in the reasons; "" for none
	}{
		{"whole", 30, 30, [3]int{}, true, "holds holds", ""},
		{"silent from second 17", 30, 17, [3]int{}, true, "fail holds", "ua-a does not hear ua-b throughout: second 17 of the recording, 00:00:17"},
		{"short", 20, 20, [3]int{}, false, "void void", "ua-a recorded 20s of a 30s call"},
		{"a frame in the middle second", 30, 30, [3]int{118000, 118160, 1}, false, "holds holds", ""},
		{"echo throughout", 30, 30, [3]int{0, 240000, 50}, false, "holds fail", "ua-a hears itself: second 3 of the recording: its own 643 Hz"},
		{"echo a little over the bound", 30, 30, [3]int{0, 240000, 90}, false, "holds fail", "ua-a hears itself: second 3"},
		{"echo a little under the bound", 30, 30, [3]int{0, 240000, 110}, true, "holds holds", ""},
		{"echo of 200 ms", 30, 30, [3]int{42000, 43600, 1}, true, "holds fail", "second 5 of the recording: its own 643 Hz"},
		{"echo of 120 ms", 30, 30, [3]int{42000, 42960, 1}, true, "holds fail", "second 5 of the recording: its own 643 Hz"},
		{"echo of 80 ms", 30, 30, [3]int{42000, 42640, 1}, true, "holds holds", ""},
		{"echo for two seconds", 30, 30, [3]int{64000, 80000, 50}, true, "holds holds", ""},
		{"echo for three seconds", 30, 30, [3]int{64000, 88000, 50}, true, "holds fail", "second 10 of the recording: its own 643 Hz"},
		{"echo of 200 ms in a silence", 30, 5, [3]int{42000, 43600, 1}, false, "fail fail", "second 5 of the recording: its own 643 Hz"},
		{"echo in a short one", 20, 20, [3]int{42000, 43600, 1}, false, "void fail", "second 5 of the recording: its own 643 Hz"},
		{"echo in the first second", 30, 30, [3]int{0, 8000, 1}, true, "holds holds", ""},
		{"echo in the last second", 30, 30, [3]int{232000, 240000, 1}, true, "holds holds", ""},
	} {
		dir := passing().write(t)
		call := filepath.Join(dir, "call")
		peer, err := top.UA("ua-b")
		if err != nil {
			t.Fatal(err)
		}
		rec := playfile.Build(playfile.Spec{UA: "ua-b", Freq: tone.Frequencies[peer.Tone], Amplitude: g0a.ToneAmplitude, Seconds: tc.seconds})
		clear(rec[tc.from*8000:])
		own := recording(t, top, "ua-a", tc.seconds, -1)
		for k := tc.echo[0]; k < tc.echo[1]; k++ {
			rec[k] += own[k] / int16(tc.echo[2])
		}
		for ua, s := range map[string][]int16{"ua-a": rec, "ua-b": recording(t, top, "ua-a", 30, -1)} {
			out := filepath.Join(call, ua, "out")
			if err := errors.Join(os.MkdirAll(out, 0o755), wav.Write(filepath.Join(out, "rec.wav"), 8000, s)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(call, "call.json"), []byte(`{"caller": "ua-a", "callee": "ua-b", "duration": "30s"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Heard(call, top, c); (err == nil) != tc.heard {
			t.Errorf("%s: Heard() = %v, want none %t", tc.name, err, tc.heard)
		}
		heard, echo := Throughout(call, top, c)
		if got := fmt.Sprint(heard.Result, " ", echo.Result); got != tc.results || !strings.Contains(fmt.Sprint(heard.Reasons, echo.Reasons), tc.want) {
			t.Errorf("%s: Throughout() = %+v, %+v; want %s with %q", tc.name, heard, echo, tc.results, tc.want)
		}
		if err := errors.Join(Refreshed(dir)); err == nil || !strings.Contains(err.Error(), tc.want) || tc.want == "" && strings.Contains(err.Error(), "m15-heard-throughout") {
			t.Errorf("%s: Refreshed() = %v, want %q in it", tc.name, err, tc.want)
		}
	}
	// The recordings of a lab call have a marker in each second.
	lab := filepath.Join("..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade")
	if heard, own := Throughout(lab, top, PathCall); heard.Result != "holds" || own.Result != "holds" {
		t.Errorf("a recorded lab call: %+v, %+v", heard, own)
	}
}

// A recording that cannot be read or is too short voids path judge
// -refreshed, which still fails for what the recordings show.
func TestThroughoutUnread(t *testing.T) {
	t.Parallel()
	rewrite := func(ua string, change func([]byte) []byte) func(string) error {
		return func(call string) error {
			file := filepath.Join(call, ua, "out/rec.wav")
			b, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			return os.WriteFile(file, change(b), 0o644)
		}
	}
	remove := func(ua string) func(string) error {
		return func(call string) error { return os.Remove(filepath.Join(call, ua, "out/rec.wav")) }
	}
	// 400 ms from second 12 without a sound, after the header's 44 bytes.
	gap := func(b []byte) []byte { clear(b[44+12*16000:][:6400]); return b }
	silent := func(b []byte) []byte { clear(b[44:]); return b }
	const heard, own = "m15-heard-throughout", "m15-own-tone"
	for _, tc := range []struct {
		name       string
		recorded   int // seconds, of a call of 30
		change     []func(string) error
		fail, void []string
	}{
		{"missing", 30, []func(string) error{remove("ua-b")}, nil, []string{heard, own, "the recording of ua-b"}},
		{"empty", 30, []func(string) error{rewrite("ua-b", func([]byte) []byte { return nil })}, nil, []string{"the recording of ua-b"}},
		{"cut", 30, []func(string) error{rewrite("ua-b", func(b []byte) []byte { return b[:len(b)-1] })}, nil, []string{"the recording of ua-b"}},
		{"another byte rate", 30, []func(string) error{rewrite("ua-b", func(b []byte) []byte { b[28]++; return b })}, nil, []string{heard, own, "the recording of ua-b", "ByteRate"}},
		{"short", 20, nil, nil, []string{"ua-a recorded 20s of a 30s call", "ua-b recorded 20s"}},
		{"2 silent seconds", 2, []func(string) error{rewrite("ua-b", silent)}, nil, []string{"ua-b recorded 2s"}},
		{"a gap in a short one", 20, []func(string) error{rewrite("ua-a", gap)}, []string{heard, "ua-a does not hear ua-b", "ua-a recorded 20s"}, []string{own}},
		{"a gap, and the other missing", 30, []func(string) error{rewrite("ua-b", gap), remove("ua-a")},
			[]string{heard, "ua-b does not hear ua-a", "the recording of ua-a"}, []string{own}},
	} {
		r := passing()
		r.recorded = time.Duration(tc.recorded) * time.Second
		dir := r.write(t)
		call := filepath.Join(dir, "call")
		err := os.WriteFile(filepath.Join(call, "call.json"), []byte(`{"caller": "ua-a", "callee": "ua-b", "duration": "30s"}`), 0o644)
		for _, change := range tc.change {
			err = errors.Join(err, change(call))
		}
		if err != nil {
			t.Fatal(err)
		}
		fail, void := Refreshed(dir)
		if (fail != nil) != (tc.fail != nil) || void == nil || strings.Contains(void.Error(), "open "+call+"/ua-") {
			t.Errorf("%s: Refreshed() = %v, %v; want failed %t, and void without the path", tc.name, fail, void, tc.fail != nil)
			continue
		}
		for _, in := range tc.fail {
			if !strings.Contains(fail.Error(), in) {
				t.Errorf("%s: failed for %v, want %q in it", tc.name, fail, in)
			}
		}
		for _, in := range tc.void {
			if !strings.Contains(void.Error(), in) {
				t.Errorf("%s: void for %v, want %q in it", tc.name, void, in)
			}
		}
	}
}

// A recording may be 2 seconds shorter than its call.
func TestThroughoutSlack(t *testing.T) {
	t.Parallel()
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 30 * time.Second}
	for short, want := range map[time.Duration]runjson.JudgmentResult{1900 * time.Millisecond: "holds", 2 * time.Second: "holds", 2100 * time.Millisecond: "void"} {
		r := passing()
		r.recorded = c.Duration - short
		if heard, own := Throughout(filepath.Join(r.write(t), "call"), topology.G0a(), c); heard.Result != want || own.Result != want {
			t.Errorf("%v short: %+v, %+v; want both %s", short, heard, own, want)
		}
	}
}

// Throughout names each gap once, in order.
func TestThroughoutGaps(t *testing.T) {
	t.Parallel()
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 30 * time.Second}
	dir := passing().write(t)
	for _, tc := range []struct {
		name   string
		change func(s []int16)
		want   string // the gaps of ua-a
	}{
		{"none", func([]int16) {}, "[]"},
		{"two", func(s []int16) { clear(s[25*8000:][:3200]); clear(s[12*8000:][:3200]) }, "[12s to 12.4s 25s to 25.4s]"},
		{"a long one", func(s []int16) { clear(s[5*8000+1600 : 9*8000+4000]) }, "[5.2s to 9.5s]"},
		{"to the end", func(s []int16) { clear(s[20*8000:]) }, "[20s to 29s]"},
		{"its own tone instead", func(s []int16) { copy(s[10*8000:12*8000], recording(t, topology.G0a(), "ua-a", 2, -1)) }, "[10s to 12s]"},
		{"the tone turned over in the middle", func(s []int16) {
			for k := range s[15*8000:] {
				s[15*8000+k] *= -1
			}
		}, "[14.5s to 15.5s]"},
	} {
		for ua, peer := range map[string]string{"ua-a": "ua-b", "ua-b": "ua-a"} {
			s := recording(t, topology.G0a(), peer, 30, -1)
			if ua == "ua-a" {
				tc.change(s)
			}
			if err := wav.Write(filepath.Join(dir, "call", ua, "out/rec.wav"), 8000, s); err != nil {
				t.Fatal(err)
			}
		}
		gaps, heard, _ := throughout(filepath.Join(dir, "call"), topology.G0a(), c)
		got := []string{}
		for _, g := range gaps["ua-a"] {
			got = append(got, fmt.Sprintf("%v to %v", g.from, g.to))
		}
		if fmt.Sprint(got) != tc.want || len(gaps["ua-b"]) > 0 || len(heard.Reasons) != len(got) {
			t.Errorf("%s: gaps %v and %v, reasons %q; want %s of ua-a alone, with a reason each", tc.name, got, gaps["ua-b"], heard.Reasons, tc.want)
		}
	}
}

// counts returns a count a second from from to to, of the drain of the
// tests, at rate packets a second, and at 0 in the second after stall.
func counts(from, to, stall time.Duration, rate int64) []byte {
	var b strings.Builder
	var n int64
	for at := from; at <= to; at += time.Second {
		fmt.Fprintf(&b, "%d packets %d\n", drainAt.Add(at).UnixNano(), n)
		if at != stall {
			n += rate
		}
	}
	return []byte(b.String())
}

func TestCounted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		counts []byte
		want   string // in the error; "" for none
	}{
		{name: "passes", counts: counts(-8*time.Second, 12*time.Second, time.Hour, 100)},
		{name: "stall after the drain", counts: counts(-8*time.Second, 12*time.Second, 2*time.Second, 100),
			want: "0 packets a second from 12:00:12 to 12:00:13, want 75 or more"},
		{name: "stall long after the drain", counts: counts(-8*time.Second, 20*time.Second, 11*time.Second, 100)},
		{name: "one direction", counts: counts(-8*time.Second, 12*time.Second, time.Hour, 50), want: "50 packets a second from 12:00:05 to 12:00:06"},
		{name: "counts end early", counts: counts(-8*time.Second, 8*time.Second, time.Hour, 100),
			want: "no counts from 12:00:05 to 12:00:20"},
		{name: "counts start late", counts: counts(-4*time.Second, 12*time.Second, time.Hour, 100), want: "no counts from"},
		{name: "unreadable", counts: []byte("1 bytes 2\n"), want: `count 1: "1 bytes 2"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs, err := ReadCounts(tc.counts)
			if err == nil {
				err = Counted(cs, drainAt)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Counted() = %v, want %q in it", err, tc.want)
			}
		})
	}
}

// TestCountedIn takes a window that ends later than Counted's.
func TestCountedIn(t *testing.T) {
	from, to := drainAt.Add(-5*time.Second), drainAt.Add(30*time.Second)
	for _, tc := range []struct {
		name   string
		counts []byte
		want   string // in the error; "" for none
	}{
		{name: "passes", counts: counts(-8*time.Second, 32*time.Second, time.Hour, 100)},
		{name: "stall before the end", counts: counts(-8*time.Second, 32*time.Second, 25*time.Second, 100),
			want: "0 packets a second from 12:00:35 to 12:00:36"},
		{name: "stall after the end", counts: counts(-8*time.Second, 32*time.Second, 31*time.Second, 100)},
		{name: "counts end early", counts: counts(-8*time.Second, 25*time.Second, time.Hour, 100), want: "no counts from 12:00:05 to 12:00:40"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs, err := ReadCounts(tc.counts)
			if err == nil {
				err = CountedIn(cs, from, to)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("CountedIn() = %v, want %q in it", err, tc.want)
			}
		})
	}
}

func TestSettled(t *testing.T) {
	cs, err := ReadCounts(counts(-2*time.Second, 2*time.Second, 0, 100))
	if err != nil {
		t.Fatal(err)
	}
	// The counts rise to 200 at drainAt plus 2 s; one more reading of 200.
	cs = append(cs, Count{drainAt.Add(3 * time.Second), 400})
	cs = append(cs, Count{drainAt.Add(4 * time.Second), 400})
	if got, want := Settled(cs), drainAt.Add(3*time.Second); !got.Equal(want) {
		t.Errorf("Settled() = %v, want %v", got, want)
	}
	if got := Settled(nil); !got.IsZero() {
		t.Errorf("Settled(nil) = %v, want the zero time", got)
	}
}
