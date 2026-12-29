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
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// voidUnseen voids those of js that hold because a capture shows no wrong
// packet or RTCP, where that capture, with its health in hs, may lack part
// of its call. ran reports whether a capture ran through the calls (see
// ranThrough). spans and legs are the calls' by Call-ID; first is the call
// that hs is about.
func voidUnseen(hs []runjson.CaptureHealth, js []judge.Judgment, t topology.Topology, s sights, ran func(string) bool, first string, spans map[string]judge.Interval, legs map[string]callLegs) {
	for i, j := range js {
		if j.Result != judge.Holds || j.Kind != judge.Packets && j.Kind != judge.RTCP {
			continue
		}
		id, l := j.Evidence[0], legs[j.Direction.CallID].Legs
		quiet := ran(id) && s.idle(t, id, legs[first].Legs) && (s.idle(t, id, l) || s.heard(id, l))
		if why := lost(hs, id, spans[j.Direction.CallID], quiet); why != nil {
			js[i].Result, js[i].Reasons = judge.Void, why
		}
	}
}

// idle reports whether id is a tap at relays of t that gets no RTP of the
// call with legs l: the SDPs name relays at other taps, or a variant gives
// each relay here the wrong address. The tap of a VM without a host of t is
// idle for a call by other relays only if it saw no RTP or SRTP at all.
func (s sights) idle(t topology.Topology, id string, l judge.Legs) bool {
	here := slices.DeleteFunc(slices.Clone(t.Relays), func(r topology.Relay) bool { return s.hosts[r.Name] != id })
	other := func(e judge.Endpoint) bool {
		return slices.ContainsFunc(t.Relays, func(r topology.Relay) bool { return s.hosts[r.Name] != "" && s.hosts[r.Name] != id && r.InMedia(e.RTP) })
	}
	if slices.Contains(s.noHost, id) {
		return len(s.legs[id]) == 0 && !slices.Contains(s.srtp, id) && other(l.RelayForCaller) && other(l.RelayForCallee)
	}
	right := func(r topology.Relay) bool { return r.IP != g0a.WrongAdvertisedIP }
	return len(here) > 0 && (!slices.ContainsFunc(here, right) || other(l.RelayForCaller) && other(l.RelayForCallee))
}

// ranThrough reports whether the capture id of r listened before the first
// INVITE, was stopped at least a second after each of byes, exited 0 and left
// a whole file. Unlike StopHealth.OK it needs no packet after the BYE.
func ranThrough(r runjson.Run, pts []seen, id string, byes map[string]time.Time) bool {
	c := slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return string(c.ID) == id })
	h := slices.IndexFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool { return string(h.Capture) == id })
	p := slices.IndexFunc(pts, func(p seen) bool { return p.ID == id })
	if c < 0 || h < 0 || p < 0 {
		return false
	}
	ready, stop := r.CaptureHealth[h].Ready, r.Captures[c].Stop
	if ready.ListeningAt == nil || !ready.ListeningAt.Before(ready.CallStartAt) || stop.At == nil {
		return false
	}
	for _, bye := range byes {
		if bye.IsZero() || stop.At.Before(bye.Add(time.Second)) {
			return false
		}
	}
	return stop.ExitCode == 0 && r.Captures[c].TailComplete && pts[p].st.Lost() == nil
}

// heard reports whether the tap id saw RTP to both of the relay's ports of
// the call with legs l, the one for each UA.
func (s sights) heard(id string, l judge.Legs) bool {
	to := func(dst judge.Endpoint) bool {
		return slices.ContainsFunc(s.legs[id], func(g rtp.Leg) bool { return g.Key.Dst == dst.RTP })
	}
	return to(l.RelayForCaller) && to(l.RelayForCallee)
}

// lost says why the capture id may lack packets of call, or returns nil. A
// quiet tap ran through the calls and gets no RTP of the one hs is about, so
// it is never ready and may see nothing after the BYE: only its drops count.
func lost(hs []runjson.CaptureHealth, id string, call judge.Interval, quiet bool) []string {
	h := pointHealth(hs, id)
	ok, why := h.Complete(call.From, call.To)
	if ok || quiet && h.DropsOK {
		return nil
	}
	for i, w := range why {
		key := judge.KeyOf(w)
		why[i] = key.Reason(id + ": " + strings.TrimPrefix(w, string(key)+": "))
	}
	return why
}
