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

import "time"

// Limits of the check of CLOCK_REALTIME against CLOCK_BOOTTIME.
const (
	ClockMaxWidth  = 100 * time.Microsecond // widest BOOTTIME bracket kept
	ClockThreshold = 10 * time.Millisecond  // smallest change taken as a step
	clockReads     = 5                      // brackets read per round at most
)

// Sample is CLOCK_REALTIME minus CLOCK_BOOTTIME in ns, with REALTIME read
// between two BOOTTIME reads. Real is the REALTIME reading and Boot the
// BOOTTIME midpoint. Delta is taken at Boot and is off by at most
// HalfWidth.
type Sample struct {
	Real, Boot, Delta, HalfWidth int64
}

// ClockCheck returns the first of up to five brackets no wider than
// maxWidth. ok is false when there is none; the round then compares
// nothing.
func ClockCheck(read func() (boot1, real, boot2 int64), maxWidth time.Duration) (s Sample, ok bool) {
	s, _, ok = clockCheck(read, maxWidth)
	return s, ok
}

func clockCheck(read func() (boot1, real, boot2 int64), maxWidth time.Duration) (s Sample, dropped int, ok bool) {
	for range clockReads {
		b1, r, b2 := read()
		if w := b2 - b1; w >= 0 && w <= maxWidth.Nanoseconds() {
			return Sample{Real: r, Boot: b1 + w/2, Delta: r - (b1 + w/2), HalfWidth: (w + 1) / 2}, dropped, true
		}
		dropped++
	}
	return Sample{}, dropped, false
}

// Stepped reports whether the delta changed by more than threshold even
// when each sample is off by its half-width toward the other.
func Stepped(prev, cur Sample, threshold time.Duration) bool {
	return abs(cur.Delta-prev.Delta)-(prev.HalfWidth+cur.HalfWidth) > threshold.Nanoseconds()
}

// LeapSecond reports whether the change from prev to cur may be a leap second:
// it may be one second either way, and a UTC midnight lies between the
// two samples. An inserted second sets REALTIME back from 00:00:00 to
// 23:59:59, so a sample in the repeated second still reads the old day;
// the midnight is then found from prev.Real plus the BOOTTIME elapsed.
func LeapSecond(prev, cur Sample) bool {
	const sec, day = int64(time.Second), 24 * int64(time.Hour)
	d, hw := cur.Delta-prev.Delta, prev.HalfWidth+cur.HalfWidth
	if abs(d-sec) > hw && abs(d+sec) > hw {
		return false
	}
	end := max(cur.Real, prev.Real+cur.Boot-prev.Boot)
	next := (prev.Real/day + 1) * day
	return next <= end
}

func abs(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// ClockCounts counts apart the brackets dropped as too wide or backwards,
// the rounds left without a sample, the steps, and the leap seconds.
type ClockCounts struct {
	Wide, Missing, Steps, Leaps uint64
}

// Read is ClockCheck, counted.
func (c *ClockCounts) Read(read func() (boot1, real, boot2 int64), maxWidth time.Duration) (Sample, bool) {
	s, dropped, ok := clockCheck(read, maxWidth)
	c.Wide += uint64(dropped)
	if !ok {
		c.Missing++
	}
	return s, ok
}

// Stepped is Stepped, counting a leap second apart from other steps.
func (c *ClockCounts) Stepped(prev, cur Sample, threshold time.Duration) bool {
	if !Stepped(prev, cur, threshold) {
		return false
	}
	if LeapSecond(prev, cur) {
		c.Leaps++
	} else {
		c.Steps++
	}
	return true
}
