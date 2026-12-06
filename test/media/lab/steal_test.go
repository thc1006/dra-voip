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

package lab

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Unix(1796400000, 0)

// stealSamples has one sample a second from t0. Each second adds 1000
// ticks to the eight summed columns, steal[i] of them to steal, and guest
// ticks to guest and guest_nice only.
func stealSamples(guest uint64, steal ...uint64) []StatSample {
	s := []StatSample{{At: t0, CPU: CPUStat{User: 1000, System: 500, Idle: 9000}}}
	for i, st := range steal {
		c := s[i].CPU
		c.User, c.System, c.Idle, c.Steal = c.User+300, c.System+100, c.Idle+600-st, c.Steal+st
		c.Guest, c.GuestNice = c.Guest+guest, c.GuestNice+guest
		s = append(s, StatSample{At: t0.Add(time.Duration(i+1) * time.Second), CPU: c})
	}
	return s
}

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func TestStealIdle(t *testing.T) {
	if w := StealWindows(stealSamples(0, make([]uint64, 119)...), 0.10); len(w) != 0 {
		t.Errorf("idle: windows %v; want none", w)
	}
}

func TestStealOneSecond(t *testing.T) {
	got := StealWindows(stealSamples(0, 0, 0, 120, 95, 0), 0.10)
	if want := []Window{{at(2), at(3)}}; !slices.Equal(got, want) {
		t.Errorf("windows %v; want %v", got, want)
	}
}

func TestStealMerge(t *testing.T) {
	got := StealWindows(stealSamples(0, 0, 100, 150, 0, 100, 0), 0.10)
	if want := []Window{{at(1), at(3)}, {at(4), at(5)}}; !slices.Equal(got, want) {
		t.Errorf("windows %v; want %v", got, want)
	}
}

func TestStealGuestNotAdded(t *testing.T) {
	got := StealWindows(stealSamples(1000, 0, 120), 0.10)
	if want := []Window{{at(1), at(2)}}; !slices.Equal(got, want) {
		t.Errorf("windows %v; want %v", got, want)
	}
}

func TestStealSkipsZeroTotal(t *testing.T) {
	s := stealSamples(0, 500)
	s = append(s, StatSample{At: at(2), CPU: s[1].CPU})
	if got, want := StealWindows(s, 0.10), []Window{{at(0), at(1)}}; !slices.Equal(got, want) {
		t.Errorf("windows %v; want %v", got, want)
	}
}

func TestParseCPUStat(t *testing.T) {
	got, err := ParseCPUStat("cpu  10132153 290696 3084719 46828483 16683 0 25195 7 175628 3")
	want := CPUStat{User: 10132153, Nice: 290696, System: 3084719, Idle: 46828483, IOWait: 16683, SoftIRQ: 25195, Steal: 7, Guest: 175628, GuestNice: 3}
	if err != nil || got != want {
		t.Errorf("ParseCPUStat = %+v, %v; want %+v", got, err, want)
	}
	if got, err := ParseCPUStat("cpu 1 2 3 4 5 6 7 8"); err != nil || got.Steal != 8 {
		t.Errorf("eight columns: %+v, %v; want steal 8", got, err)
	}
	for _, line := range []string{
		"cpu0 10132153 290696 3084719 46828483 16683 0 25195 0 175628 0",
		"cpu 1 2 3 4 5 6 7",
		"cpu 1 2 3 4 5 6 7 x",
		"cpu 1 2 3 4 5 6 7 -8",
		"intr 1 2 3 4 5 6 7 8",
		"",
	} {
		if got, err := ParseCPUStat(line); err == nil {
			t.Errorf("ParseCPUStat(%q) = %+v, nil; want an error", line, got)
		}
	}
}

func TestParseStealSamples(t *testing.T) {
	text := "1796400000000000000 cpu  1000 0 500 9000 0 0 0 0 0 0\n" +
		"1796400001003000000 cpu  1030 0 510 9048 0 0 0 12 0 0\n"
	got, err := ParseStealSamples(strings.NewReader(text))
	if err != nil || len(got) != 2 || !got[1].At.Equal(at(1).Add(3*time.Millisecond)) || got[1].CPU.Steal != 12 {
		t.Fatalf("ParseStealSamples = %+v, %v", got, err)
	}
	if w := StealWindows(got, 0.10); !slices.Equal(w, []Window{{at(0), at(1).Add(3 * time.Millisecond)}}) {
		t.Errorf("windows %v; want one second", w)
	}
	for name, bad := range map[string]string{
		"backwards":  "1796400001000000000 cpu 1 0 0 0 0 0 0 0\n1796400000000000000 cpu 2 0 0 0 0 0 0 0\n",
		"no time":    "cpu 1 0 0 0 0 0 0 0\n",
		"bad time":   "17964000x0 cpu 1 0 0 0 0 0 0 0\n",
		"cpu1 line":  "1796400000000000000 cpu1 1 0 0 0 0 0 0 0\n",
		"blank line": "1796400000000000000 cpu 1 0 0 0 0 0 0 0\n\n",
	} {
		if s, err := ParseStealSamples(strings.NewReader(bad)); err == nil {
			t.Errorf("%s: ParseStealSamples = %+v, nil; want an error", name, s)
		}
	}
}

func TestStealCounterReset(t *testing.T) {
	// Every column shrinks, steal by a third of the total.
	s := []StatSample{{At: t0, CPU: CPUStat{User: 1000, Idle: 1000, Steal: 1000}}, {At: at(1), CPU: CPUStat{User: 10, Idle: 10, Steal: 10}}}
	if w := StealWindows(s, 0.10); len(w) != 0 {
		t.Errorf("counters reset: windows %v; want none", w)
	}
}

func TestStealExactCounters(t *testing.T) {
	wrap := CPUStat{User: 1000, Idle: 9000, Steal: math.MaxUint64 - 49}
	next := CPUStat{User: 1300, Idle: 9580, Steal: 70} // steal grows by 120
	big := CPUStat{User: 1 << 60, Idle: 1 << 60, Steal: 1 << 60}
	bigNext := CPUStat{User: 1<<60 + 900, Idle: 1 << 60, Steal: 1<<60 + 100} // share 0.10
	for name, pair := range map[string][2]CPUStat{"steal wraps": {wrap, next}, "near 2^60": {big, bigNext}} {
		s := []StatSample{{At: t0, CPU: pair[0]}, {At: at(1), CPU: pair[1]}}
		if got := StealWindows(s, 0.10); !slices.Equal(got, []Window{{at(0), at(1)}}) {
			t.Errorf("%s: windows %v; want one", name, got)
		}
	}
}
