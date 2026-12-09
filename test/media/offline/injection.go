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
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// events judges the preconditions of the injections that cut call c,
// with legs l, as the bridge saw it in groups; see cut. Other
// injections, such as T5's pre-block, are judged by what they do to
// the recording. call is c's connect to its BYE.
func events(ins []runjson.Injection, c judge.Direction, l judge.Legs, groups []rtp.Leg, b oracle.Batch, widthMax time.Duration, call judge.Interval) []judge.Judgment {
	var out []judge.Judgment
	for _, in := range ins {
		tol := b.PreCutTolMs.PortBlock
		if in.Kind == "stop-relay" {
			tol = b.PreCutTolMs.StopRelay
		}
		f := judge.InjectionFacts{ID: string(in.ID), Stop: in.Kind == "stop-relay", Observed: in.Observed}
		f.At, _ = at(in)
		if n := in.NFTCounter; n != nil {
			f.Counter = &judge.Counter{Before: n.Before, After: n.After}
		}
		if fa := in.FinishedAt; fa != nil {
			f.Finished = &judge.Finished{At: fa.Value, StartedAt: fa.StartedAt, ExitCode: fa.ExitCode, Error: fa.Error}
		}
		for _, d := range cut(in, c) {
			relay, ua := legTo(l, c, d.To)
			f.LastBefore = time.Time{}
			for _, g := range groups {
				for _, p := range g.Packets {
					if g.Key.Src == relay && g.Key.Dst == ua && !p.At.After(f.At.To) && p.At.After(f.LastBefore) {
						f.LastBefore = p.At
					}
				}
			}
			out = append(out, judge.InjectionEvent(d, f, judge.InjectionRules{PreCutTol: ms(tol), WidthMax: widthMax}, call))
		}
	}
	return out
}

// cut returns the directions of call c, caller to callee, that injection
// in cuts: the caller to callee one for a port or half block, both for
// a relay stop, none for another injection.
func cut(in runjson.Injection, c judge.Direction) []judge.Direction {
	switch in.Kind {
	case "port-block", "half-block":
		return []judge.Direction{c}
	case "stop-relay":
		return []judge.Direction{c, {CallID: c.CallID, From: c.To, To: c.From}}
	}
	return nil
}

// at returns [E_min, E_max] of in on the main time line, if known.
func at(in runjson.Injection) (judge.Interval, bool) {
	if in.EMinMain == nil || in.EMaxMain == nil {
		return judge.Interval{}, false
	}
	return judge.Interval{From: *in.EMinMain, To: *in.EMaxMain}, true
}

// legTo returns the relay's address for UA name of call c and the UA's.
func legTo(l judge.Legs, c judge.Direction, name string) (relay, ua netip.AddrPort) {
	if name == c.From {
		return l.RelayForCaller.RTP, l.Caller.RTP
	}
	return l.RelayForCallee.RTP, l.Callee.RTP
}
