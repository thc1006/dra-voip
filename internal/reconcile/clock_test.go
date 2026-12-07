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

package reconcile

import (
	"testing"
	"time"
)

// reads returns the brackets in turn and counts the calls.
func reads(t *testing.T, brackets ...[3]int64) (func() (int64, int64, int64), *int) {
	n := 0
	return func() (int64, int64, int64) {
		if n == len(brackets) {
			t.Fatalf("read %d times, have %d brackets", n+1, len(brackets))
		}
		b := brackets[n]
		n++
		return b[0], b[1], b[2]
	}, &n
}

func TestClockCheckBracket(t *testing.T) {
	if ClockMaxWidth != 100*time.Microsecond || ClockThreshold != 10*time.Millisecond {
		t.Errorf("limits %v and %v, want 100µs and 10ms", ClockMaxWidth, ClockThreshold)
	}
	const rt = 1_800_000_000_000_000_000

	// The midpoint of BOOTTIME is 1100 and half of 201 ns rounds up.
	read, n := reads(t, [3]int64{1000, rt, 1201})
	s, ok := ClockCheck(read, ClockMaxWidth)
	if want := (Sample{Real: rt, Boot: 1100, Delta: rt - 1100, HalfWidth: 101}); !ok || s != want || *n != 1 {
		t.Errorf("got %+v, %v after %d reads, want %+v", s, ok, *n, want)
	}

	// Too wide, backwards, then exactly the limit.
	var c ClockCounts
	read, n = reads(t,
		[3]int64{0, rt, 100_001},
		[3]int64{500, rt, 400},
		[3]int64{0, rt, 100_000})
	s, ok = c.Read(read, ClockMaxWidth)
	if want := (Sample{Real: rt, Boot: 50_000, Delta: rt - 50_000, HalfWidth: 50_000}); !ok || s != want || *n != 3 {
		t.Errorf("got %+v, %v after %d reads, want %+v", s, ok, *n, want)
	}
	if c != (ClockCounts{Wide: 2}) {
		t.Errorf("counts %+v after two dropped brackets", c)
	}

	// Five wide brackets: no sample this round, and no sixth read.
	wide := [3]int64{0, rt, 200_000}
	read, n = reads(t, wide, wide, wide, wide, wide)
	if s, ok = c.Read(read, ClockMaxWidth); ok || *n != 5 {
		t.Errorf("got %+v, %v after %d reads, want no sample after 5", s, ok, *n)
	}
	if c != (ClockCounts{Wide: 7, Missing: 1}) {
		t.Errorf("counts %+v after a round without a sample", c)
	}
}

func TestSteppedSubtractsHalfWidths(t *testing.T) {
	ms := int64(time.Millisecond)
	prev := Sample{Delta: 40 * ms, HalfWidth: ms * 4 / 10}
	at := func(change int64) Sample { return Sample{Delta: prev.Delta + change, HalfWidth: ms * 6 / 10} }

	var c ClockCounts
	for _, x := range []struct {
		change int64
		step   bool
	}{
		{ms * 105 / 10, false}, // at least 9.5 ms
		{11 * ms, false},       // at least 10 ms
		{ms * 115 / 10, true},  // at least 10.5 ms
		{-ms * 115 / 10, true},
	} {
		if got := c.Stepped(prev, at(x.change), ClockThreshold); got != x.step {
			t.Errorf("change of %v with half-widths of 1 ms: step %v, want %v", time.Duration(x.change), got, x.step)
		}
	}
	if c != (ClockCounts{Steps: 2}) {
		t.Errorf("counts %+v after two steps", c)
	}
}

func TestLeapSecondCrossesMidnight(t *testing.T) {
	const (
		s        = int64(time.Second)
		ms       = int64(time.Millisecond)
		midnight = 1_798_675_200 * s // 2026-12-31T00:00:00Z
	)
	// sample is taken at BOOTTIME boot, with REALTIME offset by delta.
	sample := func(boot, delta int64) Sample {
		return Sample{Real: boot + delta, Boot: boot, Delta: delta, HalfWidth: ms / 2}
	}
	base := midnight - 100*s
	for _, c := range []struct {
		name       string
		prev       int64 // REALTIME of the earlier sample, from midnight
		change     int64
		leap, step bool
	}{
		{"insertion, next sample after midnight", -3 * s, -s, true, true},
		// REALTIME goes back from 00:00:00 to 23:59:59, so the next
		// sample reads 23:59:59.5 and only BOOTTIME shows the midnight.
		{"insertion, next sample in the repeated second", -4*s - s/2, -s, true, true},
		{"deletion", -3 * s, s, true, true},
		// After a deletion the later sample may be past midnight while
		// BOOTTIME alone does not reach it.
		{"deletion, only the next sample past midnight", -5*s - s/2, s, true, true},
		{"deletion, next sample at midnight", -6 * s, s, true, true},
		{"one second within the half-widths", -3 * s, s + s/2000, true, true},
		{"one second at the half-widths", -3 * s, s + ms, true, true},
		{"one second beyond the half-widths", -3 * s, s + 2*ms, false, true},
		{"two seconds at midnight", -3 * s, 2 * s, false, true},
		{"one second at noon", -12 * 3600 * s, -s, false, true},
		{"no change at midnight", -3 * s, 0, false, false},
	} {
		prev := sample(base, midnight+c.prev-base)
		cur := sample(base+5*s, prev.Delta+c.change)
		if got := LeapSecond(prev, cur); got != c.leap {
			t.Errorf("%s: LeapSecond %v, want %v", c.name, got, c.leap)
		}
		var n ClockCounts
		if got := n.Stepped(prev, cur, ClockThreshold); got != c.step {
			t.Errorf("%s: Stepped %v", c.name, got)
		}
		want := ClockCounts{}
		if c.step && c.leap {
			want.Leaps = 1
		} else if c.step {
			want.Steps = 1
		}
		if n != want {
			t.Errorf("%s: counts %+v, want %+v", c.name, n, want)
		}
	}
}
