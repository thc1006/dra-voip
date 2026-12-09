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

package g0a

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// tick is the bridge's period, --ptime.
const tick = 20 * time.Millisecond

// logClock bounds the offset of a UA's log clock from the capture's: the
// offset is at least lo and below hi. pjsua logs a message it sends before
// the capture sees it and one it receives after, and cuts the time to the
// ms, so each sent message gives a least offset and each received one a
// bound above it. Only messages to or from sip that were logged once and
// captured once count.
func logClock(msgs []pjlog.SIP, udps []capture.UDP, sip netip.AddrPort) (lo, hi time.Duration, err error) {
	type key struct {
		sent bool
		text string
	}
	logged, captured := map[key][]time.Time{}, map[key][]time.Time{}
	for _, m := range msgs {
		k := key{m.Sent, m.Text}
		logged[k] = append(logged[k], m.At)
	}
	for _, u := range udps {
		if u.Src != sip && u.Dst != sip {
			continue
		}
		k := key{u.Src == sip, strings.ReplaceAll(string(u.Payload), "\r\n", "\n")}
		captured[k] = append(captured[k], u.At)
	}
	lo, hi = math.MinInt64, math.MaxInt64
	for k, at := range logged {
		c := captured[k]
		if len(at) != 1 || len(c) != 1 {
			continue
		}
		if d := at[0].Sub(c[0]); k.sent {
			lo = max(lo, d)
		} else {
			hi = min(hi, d+time.Millisecond)
		}
	}
	if lo == math.MinInt64 || hi == math.MaxInt64 {
		return 0, 0, errors.New("no SIP message sent and none received in both the log and the capture")
	}
	return lo, hi, nil
}

// jbBounds bounds in d the jitter buffer delay of the last packet the
// stream got, which arrived at d.Arrival, by ticks, the stream's get_frame
// lines. The first tick to find the buffer empty after that comes one tick
// and its lateness after the tick that played the packet: the lower bound
// takes both off, the upper neither, and both allow for the log's ms cut.
// The lateness is that tick's phase on the 20 ms grid less the earliest
// phase, as anchors.Lag counts the lag of a callback.
func jbBounds(d *runjson.JBDelay, ticks []pjlog.Line) error {
	i := slices.IndexFunc(ticks, func(l pjlog.Line) bool {
		return strings.HasPrefix(l.Text, "Jitter buffer empty") && !l.At.Before(d.Arrival.Truncate(time.Millisecond))
	})
	if i < 0 {
		return errors.New("no tick found the jitter buffer empty after the last arrival")
	}
	phase := func(l pjlog.Line) time.Duration { return l.At.Sub(ticks[0].At) % tick }
	var ps []time.Duration
	for _, l := range ticks[:i+1] {
		ps = append(ps, phase(l))
	}
	slices.Sort(ps)
	ps = slices.Compact(ps)
	// The earliest phase follows the widest gap around the grid.
	gap, earliest := ps[0]+tick-ps[len(ps)-1], ps[0]
	for j := 1; j < len(ps); j++ {
		if g := ps[j] - ps[j-1]; g > gap {
			gap, earliest = g, ps[j]
		}
	}
	if gap <= tick/2 {
		return fmt.Errorf("the ticks spread over %v of the %v grid, so a late one cannot be told from an early one", tick-gap, tick)
	}
	late := (phase(ticks[i])-earliest+tick)%tick + time.Millisecond
	e := ticks[i].At
	d.Empty, d.LatenessMs = &e, new(calib.Ms(late))
	d.LowerMs, d.UpperMs = new(calib.Ms(e.Sub(*d.Arrival)-tick-late)), new(calib.Ms(e.Sub(*d.Arrival)+time.Millisecond))
	return nil
}

// t2Floor is T2's condition on the delay in ms: 80% of --jb-max-size,
// pjmedia's default max prefetch.
const t2Floor = 400.0

// decide sets d's outcome from its bounds, guarded on both sides: pass
// only when the lower bound reaches t2Floor, fail only when the upper one
// is below it, and undetermined when they hold it between them.
func decide(d *runjson.JBDelay) {
	switch lo, hi := *d.LowerMs, *d.UpperMs; {
	case lo >= t2Floor:
		d.Outcome, d.Reason = "pass", fmt.Sprintf("the lower bound, %.1f ms, is at least %v ms", lo, t2Floor)
	case hi < t2Floor:
		d.Outcome, d.Reason = "fail", fmt.Sprintf("the upper bound, %.1f ms, is below %v ms", hi, t2Floor)
	default:
		d.Outcome, d.Reason = "undetermined", fmt.Sprintf("the bounds, %.1f and %.1f ms, hold %v ms between them", lo, hi, t2Floor)
	}
}

// crossCheck records in d the bounds the recording anchors give the same
// delay, dl from judge.CheckDelay in frames, and makes d invalid when its
// lower bound is outside them: one of the two measures is then wrong.
func crossCheck(d *runjson.JBDelay, dl judge.Delay) {
	least, most := float64(dl.Least)*1000/sampleRate, float64(dl.Most)*1000/sampleRate
	d.AnchorLeastMs, d.AnchorMostMs = &least, &most
	if lo := d.LowerMs; lo != nil && (*lo < least || *lo > most) {
		d.Outcome, d.Reason = "invalid", fmt.Sprintf("the lower bound, %.1f ms, is outside the anchors' bounds, %.1f and %.1f ms", *lo, least, most)
	}
}
