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

package sip

import (
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// m19Held is the directory of the call that M19's variant mixed holds, with
// its queries and its relay's Pod and log.
const m19Held = "held"

// ReadM19Mixed judges M19's variant mixed as ReadM13 does M13: ua-a's call
// by M19Mixed, and by M19Held the call from ua-c to ua-d, whose caller hung
// up at hangup.
func ReadM19Mixed(dir, sha, env string, hangup time.Time) ([]g1.Observation, []string, error) {
	obs, notes, err := readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		return M19Mixed(r, queries, readRelay(dir, r.Unread))
	})
	if err != nil {
		return nil, nil, err
	}
	r, err := ReadCall(dir, m19Held, "ua-c", "ua-d", sha, env)
	if err != nil {
		return nil, nil, err
	}
	of := filepath.Join(dir, m19Held)
	queries, err := answered(of)
	if err != nil {
		r.Unread["queries/queries.jsonl"] = g0a.MaskText(dir, err.Error())
	}
	held, more := M19Held(r, queries, readRelay(of, r.Unread), hangup)
	return append(obs, held...), append(notes, more...), nil
}

// M19Held judges a call as M19 does, but until its caller hung up at
// hangup, by the capture's clock, and that its UAs lost no packet. Without
// hangup it judges the first m13Length of the call.
func M19Held(r Run, queries []Query, relay RelayLog, hangup time.Time) (obs []g1.Observation, notes []string) {
	const kase = "m19-held"
	length := m13Length
	if !hangup.IsZero() {
		// The UAs' clocks may run apart from the capture's.
		length = r.lasted(hangup) - time.Second
	}
	obs, notes = r.rollbacks(kase, length, queries, relay, rolledBack, "1")
	fails, voids := r.lossless(length)
	return append(obs, g1.NewObservation(kase+"-loss", fails, voids)), notes
}

// lossless returns why a UA of r did not get each packet that its peer sent
// in the span of the call of length, without the time from a second before
// each re-INVITE to two seconds after its final response, when the relay may
// have had the refused offer.
func (r Run) lossless(length time.Duration) (fails, voids []string) {
	r = r.untilStop(length)
	t0, cs, c := r.setUp(length)
	w, voids := r.span(c, t0, length)
	if r.unclocked() != nil {
		return nil, voids
	}
	lines := slices.Concat(r.A.SIP, r.onBridge(c.ID))
	reinvited := func(at time.Time) bool {
		return slices.ContainsFunc(cs, func(c uint32) bool {
			i := slices.IndexFunc(lines, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == c })
			end := final(lines, false, c).At
			return i < 0 || !at.Before(lines[i].At.Add(-time.Second-r.Clock)) && (end.IsZero() || at.Before(end.Add(2*time.Second+r.Clock)))
		})
	}
	for _, d := range []struct {
		s, h UA
		window
	}{{r.A, r.B, w.a}, {r.B, r.A, w.b}} {
		got, n, lost := sent(d.h.In), 0, 0
		for _, p := range d.s.Out {
			if !d.has(p.At) || reinvited(p.At) {
				continue
			}
			n++
			if _, ok := got[p.id()]; !ok {
				lost++
			}
		}
		why := r.unread(d.h.Name+"/out/rtp-in.tsv", d.h.Name+"/out/exit-status")
		if len(why) == 0 && d.h.Exit != "0" {
			why = append(why, fmt.Sprintf("%s's sipua exited with %q, want 0", d.h.Name, d.h.Exit))
		}
		if lost > 0 && len(why) == 0 {
			fails = append(fails, fmt.Sprintf("%s did not get %d of the %d packets that %s sent it", d.h.Name, lost, n, d.s.Name))
		}
		if n == 0 {
			why = append(why, d.s.Name+" logged no packet to judge")
		}
		voids = slices.Concat(voids, why, r.unread(d.s.Name+"/out/rtp-out.tsv", d.s.Name+"/out/exit-status"))
	}
	return fails, voids
}
