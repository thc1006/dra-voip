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

import "time"

// tick is the bridge's 20 ms period in ns.
const tick = 20_000_000

// Lag returns how many callbacks a's batch may have been written behind the
// earliest anchor of r, rounded up: a's poll end minus its callback number
// times 20 ms, less the least of every anchor's Prev start minus its own.
// Both terms come from the polls' clock, which also schedules the callbacks.
// a counts in the least, so Lag is never negative.
func Lag(r Result, a Anchor) int64 {
	// The writing callback is number Frames/160 + 1; the 1 is the same for
	// every anchor and cancels.
	seq := func(a Anchor) int64 { return a.Frames / framesPerCallback }
	base := a.Prev.Start - seq(a)*tick
	for _, o := range r.Ordinary {
		base = min(base, o.Prev.Start-seq(o)*tick)
	}
	lag := a.At.End - seq(a)*tick - base
	return (lag + tick - 1) / tick
}

// CatchUp bounds how much of its stops the recorder made up for after any
// frame before upto, those of r's last anchor. Both are 0 with fewer than two
// anchors. A frame can be further behind than the anchor after it, by the
// time of the callbacks since the anchor before.
func CatchUp(r Result) (most time.Duration, upto int64) {
	if len(r.Ordinary) < 2 {
		return 0, 0
	}
	var n int64
	for _, a := range r.Ordinary {
		n = max(n, Lag(r, a)+(a.Frames-upto)/framesPerCallback)
		upto = a.Frames
	}
	return time.Duration(n * tick), upto
}
