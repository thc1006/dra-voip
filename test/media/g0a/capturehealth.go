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
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	health "github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// captureHealth returns the health of the bridge capture cp of call c,
// whose datagrams are udps and whose RTP addresses are legs, and whether
// the capture is whole from the connect to the first BYE. The control
// traffic is the callee's RTP to the relay: the bridge carries what the
// receiving UA sends (8.3). Without the caller's INVITE there is no call
// to judge the capture by, and it returns nil. A call with markers has
// no control traffic: the markers stand in for it (8.1).
func captureHealth(cp runjson.Capture, udps []capture.UDP, t topology.Topology, c Call, legs Legs, markers []runjson.Marker) (*runjson.CaptureHealth, bool) {
	f := health.CaptureFacts{ListeningAt: cp.Start, CaptureStart: cp.Start, CaptureEnd: cp.End, Signal: string(cp.Stop.Signal),
		ExitCode: cp.Stop.ExitCode, ImmediateMode: cp.ImmediateMode, StatsPrinted: cp.StatsPrinted, TailComplete: cp.TailComplete,
		CarriesSIP: true, KernelDrops: cp.KernelDrops}
	if cp.Stop.At != nil {
		f.SignalAt = *cp.Stop.At
	}
	if cp.LastPacketAt != nil {
		f.LastPacketAt = *cp.LastPacketAt
	}
	f.CallStartAt, f.ConnectAt, f.IntervalEnd, f.InviteAndOK = CallTimes(udps, t, c)
	if f.CallStartAt.IsZero() {
		return nil, false
	}
	var fromCaller bool
	for _, u := range udps {
		switch {
		case u.Src == legs.Caller && u.Dst == legs.RelayForCaller:
			fromCaller = true
		case u.Src == legs.Callee && u.Dst == legs.RelayForCallee:
			f.Control = append(f.Control, utc(u.At))
		}
	}
	h := health.Assess(f)
	out := runjson.CaptureHealth{Capture: cp.ID,
		Ready: runjson.Ready{ListeningAt: &cp.Start, CallStartAt: f.CallStartAt, ConnectAt: optional(f.ConnectAt), CarriesSIP: true,
			InviteAndOK: f.InviteAndOK, RTPBothWays: fromCaller && len(f.Control) > 0, OK: h.ReadyOK},
		Continuity: runjson.Continuity{Control: c.Callee + " rtp"},
		Stop:       runjson.StopHealth{IntervalEnd: optional(f.IntervalEnd), OK: h.StopOK},
		Drops:      runjson.Drops{OK: h.DropsOK}}
	for _, g := range h.Gaps {
		out.Continuity.Gaps = append(out.Continuity.Gaps, runjson.Gap{From: g.From, To: g.To})
	}
	if tx := cp.TxDropped; tx != nil && tx.After > tx.Before {
		out.DeliveryNote = "may-not-be-delivered"
	}
	if len(markers) > 0 {
		out.Continuity = runjson.Continuity{Markers: seen(markers, udps, t)}
		return &out, h.ReadyOK && h.StopOK && h.DropsOK && around(out.Continuity.Markers, f.ConnectAt, f.IntervalEnd)
	}
	whole, _ := h.Complete(f.ConnectAt, f.IntervalEnd)
	return &out, whole
}

// seen returns one marker of each side with the time the capture saw it
// go to its discard port: the first it saw, else the first.
func seen(markers []runjson.Marker, udps []capture.UDP, t topology.Topology) []runjson.Marker {
	var out []runjson.Marker
	for _, m := range markers {
		to := netip.AddrPortFrom(t.Relays[0].IP, DiscardPort)
		if ua, err := t.UA(strings.TrimPrefix(m.ID, UAMarkID(m.Side, ""))); err == nil {
			to = netip.AddrPortFrom(ua.IP, DiscardPort)
		}
		for _, u := range udps {
			if u.Src.Addr() == t.Injector.IP && u.Dst == to && strings.HasSuffix(string(u.Payload), " "+string(m.Side)) {
				m.SeenAt = new(u.At)
				break
			}
		}
		switch i := slices.IndexFunc(out, func(o runjson.Marker) bool { return o.Side == m.Side }); {
		case i < 0:
			out = append(out, m)
		case out[i].SeenAt == nil && m.SeenAt != nil:
			out[i] = m
		}
	}
	return out
}

// UAMarkID is the ID of the marker for side sent to ua's discard port;
// one with the ID of ParseMark went to relay-1's.
func UAMarkID(side runjson.MarkerSide, ua string) string {
	return "mark-" + string(side) + "-" + ua
}

// around reports whether the capture saw a marker before from and one
// after to.
func around(markers []runjson.Marker, from, to time.Time) bool {
	var before, after bool
	for _, m := range markers {
		before = before || m.Side == "before" && m.SeenAt != nil && m.SeenAt.Before(from)
		after = after || m.Side == "after" && m.SeenAt != nil && m.SeenAt.After(to)
	}
	return before && after
}

// CallTimes returns the capture times of call c's first INVITE from the
// caller to Kamailio, of the ACK to the callee for it and of the call's
// first BYE, zero for one the capture lacks, and whether the caller got
// a 200 for that INVITE.
func CallTimes(udps []capture.UDP, t topology.Topology, c Call) (start, connect, end time.Time, inviteAndOK bool) {
	caller, callee, err := c.check(t)
	if err != nil {
		return
	}
	callerSIP, calleeSIP := netip.AddrPortFrom(caller.IP, t.SIPPort), netip.AddrPortFrom(callee.IP, t.SIPPort)
	kamSIP := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	var callID string
	var cseq uint32
	for _, u := range udps {
		m, err := sipmsg.Parse(u.Payload)
		switch {
		case err != nil:
		case callID == "" && m.IsRequest && m.Method == "INVITE" && u.Src == callerSIP && u.Dst == kamSIP:
			callID, cseq, start = m.CallID, m.CSeqNum, utc(u.At)
		case callID == "" || m.CallID != callID:
		case m.IsRequest && m.Method == "ACK" && m.CSeqNum == cseq && u.Dst == calleeSIP && connect.IsZero():
			connect = utc(u.At)
		case m.IsRequest && m.Method == "BYE" && end.IsZero():
			end = utc(u.At)
		case !m.IsRequest && m.CSeqMethod == "INVITE" && m.CSeqNum == cseq && m.Status == 200 && u.Dst == callerSIP:
			inviteAndOK = true
		}
	}
	return
}

// optional is t, or nil if t is zero.
func optional(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
