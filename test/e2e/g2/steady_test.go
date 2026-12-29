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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// started is a pjsua log whose recording starts at 12:00:00.020.
var started = fmt.Sprintf("12:00:00.000 %22s  Resetting jitter buffer in stream playback start\n", "strm0x7f00")

// drainAt is the drain of the tests, 10 s into the recordings.
var drainAt = time.Date(2026, 12, 17, 12, 0, 10, 0, time.UTC)

// recording returns seconds of the tone of UA of, silent from second
// gap for a second, unless gap is negative.
func recording(t *testing.T, top topology.Topology, of string, seconds, gap int) []int16 {
	t.Helper()
	u, err := top.UA(of)
	if err != nil {
		t.Fatal(err)
	}
	s := tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, seconds*8000)
	if gap >= 0 {
		clear(s[gap*8000 : (gap+1)*8000])
	}
	return s
}

func TestSteady(t *testing.T) {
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
		want          string // in the error; "" for none
	}{
		{"whole", 30, 30, [3]int{}, true, ""},
		{"silent from second 17", 30, 17, [3]int{}, true, "ua-a does not hear ua-b throughout: second 17 of the recording, 00:00:17"},
		{"short", 20, 20, [3]int{}, false, "recorded 20s of a 30s call"},
		{"a frame in the middle second", 30, 30, [3]int{118000, 118160, 1}, false, ""},
		{"echo throughout", 30, 30, [3]int{0, 240000, 50}, false, "second 3 of the recording: its own 643 Hz"},
		{"echo of 200 ms", 30, 30, [3]int{42000, 43600, 1}, true, "second 5 of the recording: its own 643 Hz"},
		{"echo of 80 ms", 30, 30, [3]int{42000, 42640, 1}, true, ""},
		{"echo for two seconds", 30, 30, [3]int{64000, 80000, 50}, true, ""},
		{"echo for three seconds", 30, 30, [3]int{64000, 88000, 50}, true, "second 10 of the recording: its own 643 Hz"},
		{"echo in the first second", 30, 30, [3]int{0, 8000, 1}, true, ""},
		{"echo in the last second", 30, 30, [3]int{232000, 240000, 1}, true, ""},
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
		err = Throughout(call, top, c)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Throughout() = %v, want %q in it", tc.name, err, tc.want)
		}
		if err := errors.Join(Refreshed(dir)); err == nil || !strings.Contains(err.Error(), tc.want) || tc.want == "" && strings.Contains(err.Error(), "does not hear") {
			t.Errorf("%s: Refreshed() = %v, want %q in it", tc.name, err, tc.want)
		}
	}
	// The recordings of a lab call have a marker in each second.
	lab := filepath.Join("..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade")
	if err := Throughout(lab, top, PathCall); err != nil {
		t.Errorf("a recorded lab call: %v", err)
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
