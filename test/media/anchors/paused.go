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

package anchors

import (
	"fmt"
	"strings"
	"time"
)

// Pause is what Paused finds around an injection.
type Pause struct {
	Paused bool
	// Widest is the gap with the largest upper bound in the range checked.
	Widest Span
	Why    string
}

// Paused reports whether the recorder may have stalled between the last
// anchor polled before injection, the start of the injection, and the first
// anchor written after windowStart, the start of the negative window, all
// ns on the main timeline. A stall widens the gap around it, but so does a
// late poll, so either counts: a gap whose upper bound exceeds threshold, or
// a poll that sees two or more batches at once. Without an anchor before the
// injection, nothing bounds the stretch from the injection to the first
// anchor, so that counts as a stall too. Without an anchor after windowStart,
// the range runs to the last anchor and Why says so.
func Paused(r Result, reads []Read, injection, windowStart, epsilon, threshold int64) Pause {
	if len(r.Ordinary) == 0 {
		return Pause{Paused: true, Why: "no anchor"}
	}
	from, to := checked(r, injection, windowStart, epsilon)
	var p Pause
	var why []string
	if from < 0 {
		from, p.Paused = 0, true
		why = append(why, "no anchor before the injection")
	}
	if to < 0 {
		to = len(r.Ordinary) - 1
		why = append(why, "no anchor after the window start")
	}
	for i := from + 1; i <= to; i++ {
		if g := Gap(r.Ordinary[i-1], r.Ordinary[i]); g.Upper > p.Widest.Upper {
			p.Widest = g
		}
	}
	if p.Widest.Upper > threshold {
		p.Paused = true
		why = append(why, fmt.Sprintf("anchors up to %v apart, over %v", time.Duration(p.Widest.Upper), time.Duration(threshold)))
	}
	for i := r.Ordinary[from].Index + 1; i <= r.Ordinary[to].Index; i++ {
		if reads[i].Size-reads[i-1].Size >= 2*batchBytes {
			p.Paused = true
			why = append(why, fmt.Sprintf("two batches in one poll at %d", reads[i].Start))
		}
	}
	p.Why = strings.Join(why, "; ")
	return p
}

// checked returns the indexes in r.Ordinary of the last anchor polled
// before injection and the first written after windowStart, -1 for one
// there is not.
func checked(r Result, injection, windowStart, epsilon int64) (from, to int) {
	from, to = -1, -1
	for i, a := range r.Ordinary {
		if a.At.End+epsilon < injection {
			from = i
		}
		if to < 0 && a.Prev.Start-epsilon > windowStart {
			to = i
		}
	}
	return from, to
}

// Checked returns the span, on the main timeline, of the anchors that
// Paused checks for the same arguments: from the poll of the last anchor
// before injection to the poll of the first written after windowStart.
// It is false unless both anchors exist.
func Checked(r Result, injection, windowStart, epsilon int64) (Span, bool) {
	from, to := checked(r, injection, windowStart, epsilon)
	if from < 0 || to < 0 {
		return Span{}, false
	}
	return Span{Lower: r.Ordinary[from].At.Start, Upper: r.Ordinary[to].At.End}, true
}
