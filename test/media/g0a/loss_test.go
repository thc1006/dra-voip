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
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// relayed is n packets of SSRC ssrc from src to the relay, and the same
// packets, but for the sequence numbers in lost, from the relay to dst.
func relayed(src, toRelay, fromRelay, dst netip.AddrPort, ssrc uint32, n int, lost ...uint16) []capture.UDP {
	var up, down []capture.UDP
	for seq := range uint16(n) {
		up = append(up, rtpUDP(src, toRelay, 0, ssrc, seq))
		if !slices.Contains(lost, seq) {
			down = append(down, rtpUDP(fromRelay, dst, 0, ssrc, seq))
		}
	}
	return append(up, down...)
}

func atoB(n int, lost ...uint16) []capture.UDP {
	return relayed(rtpLegs.Caller, rtpLegs.RelayForCaller, rtpLegs.RelayForCallee, rtpLegs.Callee, 7, n, lost...)
}

func btoA(n int, lost ...uint16) []capture.UDP {
	return relayed(rtpLegs.Callee, rtpLegs.RelayForCallee, rtpLegs.RelayForCaller, rtpLegs.Caller, 8, n, lost...)
}

func loss(t *testing.T, udps []capture.UDP) []runjson.Direction {
	t.Helper()
	d, err := directionLoss(udps, ethernet, rtpLegs, "c1", m01)
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 2 || d[0].CallID != "c1" || d[0].From != "ua-a" || d[0].To != "ua-b" || d[1].From != "ua-b" || d[1].To != "ua-a" ||
		d[0].FirstRTPOffsetMs != nil {
		t.Fatalf("directions %+v", d)
	}
	return d
}

var onePoint = runjson.LossResult{Unestimable: "one capture point"}

func TestLossFromLegs(t *testing.T) {
	d := loss(t, slices.Concat(atoB(60, 10, 11, 12), btoA(60)))
	if l := d[0].Loss; !reflect.DeepEqual(l.SenderToRelay, onePoint) || !reflect.DeepEqual(l.RelayToReceiver, onePoint) {
		t.Errorf("hops %+v, %+v; want %+v", l.SenderToRelay, l.RelayToReceiver, onePoint)
	}
	e := d[0].Loss.EndToEnd
	if e.Lost != 3 || e.Denominator != 60 || e.Extra != 0 || e.Sender == nil || e.Receiver == nil || e.Receiver.Packets != 57 || e.Sender.Packets != 60 {
		t.Errorf("end to end %+v, sender %+v, receiver %+v", e, e.Sender, e.Receiver)
	}
	if e := d[1].Loss.EndToEnd; e.Lost != 0 || e.Denominator != 60 {
		t.Errorf("ua-b to ua-a end to end %+v", e)
	}
}

func TestLossEmptyDirection(t *testing.T) {
	d := loss(t, atoB(60))
	l := d[1].Loss
	if !reflect.DeepEqual(l.SenderToRelay, onePoint) || !reflect.DeepEqual(l.RelayToReceiver, onePoint) {
		t.Errorf("hops %+v, %+v; want %+v", l.SenderToRelay, l.RelayToReceiver, onePoint)
	}
	e := l.EndToEnd
	if e.Unestimable != "" || e.Lost != 0 || e.Denominator != 0 || e.Extra != 0 || e.Sender == nil || e.Receiver == nil ||
		*e.Sender != (runjson.Side{}) || *e.Receiver != (runjson.Side{}) {
		t.Errorf("end to end %+v", e)
	}
}

func TestLossSenderConflicts(t *testing.T) {
	udps := atoB(60)
	// ua-a sent sequence number 5 twice with different payloads.
	c := rtpUDP(rtpLegs.Caller, rtpLegs.RelayForCaller, 0, 7, 5)
	c.Payload[20] = 1
	d := loss(t, slices.Concat(udps[:30], []capture.UDP{c}, udps[30:], btoA(60)))
	e := d[0].Loss.EndToEnd
	if !strings.Contains(e.Unestimable, "1") || e.Lost != 0 || e.Denominator != 0 || e.Sender != nil || e.Receiver != nil {
		t.Errorf("end to end %+v, want unestimable with the conflict count and nothing else", e)
	}
}

func TestEvidenceDirections(t *testing.T) {
	r := evidence(t, evidenceRunDir(t), testSession())
	// rtpFlow gives each leg an SSRC of its own.
	if len(r.Directions) != 2 || r.Directions[0].CallID != "c1" || r.Directions[0].Loss.EndToEnd.Unestimable != "SSRC changes at the relay" {
		t.Errorf("directions %+v", r.Directions)
	}
}

func TestLossOtherSSRC(t *testing.T) {
	// Another source sends to ua-a's 5-tuple towards the relay after ua-a
	// started, and to ua-b's from the relay.
	var other []capture.UDP
	for seq := range uint16(5) {
		other = append(other, rtpUDP(rtpLegs.Caller, rtpLegs.RelayForCaller, 0, 9, 100+seq))
	}
	other = append(other, rtpUDP(rtpLegs.RelayForCallee, rtpLegs.Callee, 0, 9, 200), rtpUDP(rtpLegs.RelayForCallee, rtpLegs.Callee, 0, 10, 1))
	d := loss(t, slices.Concat(atoB(60), other, btoA(60)))
	if e := d[0].Loss.EndToEnd; e.Lost != 0 || e.Denominator != 60 || e.Sender.Packets != 60 || e.Receiver.Packets != 60 {
		t.Errorf("end to end %+v, sender %+v, receiver %+v; want SSRC 7 alone", e, e.Sender, e.Receiver)
	}
	want := []runjson.OtherSSRC{{SSRC: 9, Packets: 6, Legs: []runjson.Leg{"senderToRelay", "relayToReceiver"}},
		{SSRC: 10, Packets: 1, Legs: []runjson.Leg{"relayToReceiver"}}}
	if !reflect.DeepEqual(d[0].OtherSSRCs, want) || len(d[1].OtherSSRCs) > 0 {
		t.Errorf("other SSRCs %+v and %+v, want %+v and none", d[0].OtherSSRCs, d[1].OtherSSRCs, want)
	}
}

func TestLossRejectSLL1(t *testing.T) {
	if _, err := directionLoss(atoB(60), capture.Stats{LinkType: "Linux SLL"}, rtpLegs, "c1", m01); err == nil || !strings.Contains(err.Error(), "Linux SLL") {
		t.Errorf("directionLoss on a cooked v1 capture: %v", err)
	}
}
