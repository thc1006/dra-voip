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
	"mime"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Legs are the RTP addresses from the call's SDP: each UA's own, and the
// relay address each UA was told to send to. SDPs are the four SDPs as
// sent, for the judge.
type Legs struct {
	Caller, Callee, RelayForCaller, RelayForCallee netip.AddrPort
	SDPs                                           judge.CallSDPs
}

// A SIPPacket is a SIP message of a capture.
type SIPPacket struct {
	src, dst netip.AddrPort
	at       time.Time
	m        sipmsg.Message
}

// At returns the time p was captured.
func (p SIPPacket) At() time.Time { return p.at }

// Message returns p's message.
func (p SIPPacket) Message() sipmsg.Message { return p.m }

var sipCheckNames = []string{"sip caller user", "sip offer from caller", "sip offer to callee", "sip answer from callee",
	"sip answer to caller", "sip bye answered", "sip no failure response", "sip no early body", "sip one invite transaction",
	"sip no stray message"}

// CheckSIP finds call c by the Call-ID of the caller's INVITE to
// Kamailio. It checks that each UA sent an audio SDP with its own address
// and RTP port, and that the SDP both UAs got points at the relay of the
// caller's set. Each message of the call must go between Kamailio and one
// of the two UAs. A datagram to or from the SIP port that does not parse,
// keep-alives aside, fails the checks that need a message to be absent.
// Only one INVITE transaction per call is in scope; CheckDialog judges a
// call with re-INVITEs.
func CheckSIP(udps []capture.UDP, t topology.Topology, c Call) (Legs, []Check) {
	var legs Legs
	caller, callee, err := c.check(t)
	var relay topology.Relay
	if err == nil {
		relay, err = t.Relay(t.Sets[c.Caller])
	}
	callerSIP := netip.AddrPortFrom(caller.IP, t.SIPPort)
	kamSIP := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	calleeSIP := netip.AddrPortFrom(callee.IP, t.SIPPort)
	var invite *SIPPacket
	if err == nil {
		invite = callerInvite(udps, callerSIP, kamSIP)
	}
	if err == nil && invite == nil {
		err = fmt.Errorf("no INVITE from %s to %s", callerSIP, kamSIP)
	}
	if err != nil {
		var checks []Check
		for _, n := range sipCheckNames {
			checks = append(checks, Check{Name: n, Err: err})
		}
		return legs, checks
	}
	call, unparsedErr := CallMessages(udps, t.SIPPort, func(id string) bool { return id == invite.m.CallID })

	var offer, calleeAnswer, answer, byeOK, failure, early *SIPPacket
	byes := map[uint32]bool{} // CSeq numbers of the caller's BYEs
	var byeRelayed, byeReplied bool
	// Both hops carry the INVITE's CSeq: a proxy does not change it (RFC
	// 3261 table 2), while the Via branch differs between hops.
	cseq := invite.m.CSeqNum
	// A message a check needs must be on its hop, with the SIP port at both
	// ends. A failure or early body to the caller counts from any source.
	for i := range call {
		p := &call[i]
		m, toCaller := p.m, p.dst == callerSIP
		switch {
		case m.IsRequest && m.Method == "BYE" && p.on(callerSIP, kamSIP):
			byes[m.CSeqNum] = true
		case m.IsRequest && m.Method == "BYE" && p.on(kamSIP, calleeSIP):
			byeRelayed = byeRelayed || byes[m.CSeqNum]
		case !m.IsRequest && m.CSeqMethod == "BYE" && p.on(calleeSIP, kamSIP):
			byeReplied = byeReplied || byes[m.CSeqNum]
		case m.IsRequest && m.Method == "INVITE" && m.CSeqNum == cseq && p.on(kamSIP, calleeSIP) && offer == nil:
			offer = p
		case !m.IsRequest && m.CSeqMethod == "INVITE" && m.CSeqNum == cseq && m.Status/100 == 2 &&
			p.on(calleeSIP, kamSIP) && calleeAnswer == nil:
			calleeAnswer = p
		case !toCaller || m.IsRequest:
		case m.CSeqMethod == "INVITE" && m.CSeqNum == cseq && m.Status == 200 && p.src == kamSIP && answer == nil:
			answer = p
		case m.CSeqMethod == "BYE" && m.Status == 200 && byes[m.CSeqNum] && p.src == kamSIP:
			byeOK = p
		case m.CSeqMethod == "INVITE" && m.Status >= 300 && failure == nil:
			failure = p
		case m.CSeqMethod == "INVITE" && m.Status < 200 && len(m.Body) > 0 && early == nil:
			early = p
		}
	}
	byeMsg := fmt.Sprintf("no 200 from %s to %s for the caller's BYE", kamSIP, callerSIP)
	switch {
	case len(byes) == 0:
		byeMsg = fmt.Sprintf("no BYE from %s to %s", callerSIP, kamSIP)
	case byeRelayed && !byeReplied:
		byeMsg = fmt.Sprintf("the callee did not answer the caller's BYE that %s relayed", kamSIP)
	}
	var userErr error
	if invite.m.FromUser != c.Caller {
		userErr = fmt.Errorf("the INVITE's From user is %q, want %q", invite.m.FromUser, c.Caller)
	}
	var callerErr, offerErr, calleeErr, answerErr error
	legs.Caller, callerErr = ownSDP(invite, caller, fmt.Sprintf("INVITE from %s to %s", callerSIP, kamSIP))
	legs.RelayForCallee, offerErr = viaRelay(offer, relay, fmt.Sprintf("INVITE from %s to %s", kamSIP, calleeSIP))
	legs.Callee, calleeErr = ownSDP(calleeAnswer, callee, fmt.Sprintf("200 from %s to %s", calleeSIP, kamSIP))
	legs.RelayForCaller, answerErr = viaRelay(answer, relay, fmt.Sprintf("200 from %s to %s", kamSIP, callerSIP))
	legs.SDPs = judge.CallSDPs{Offer: sdpMsg(invite), RelayOffer: sdpMsg(offer), RelayAnswer: sdpMsg(answer),
		Answer: sdpMsg(calleeAnswer), Evidence: "bridge"}
	return legs, []Check{
		{Name: sipCheckNames[0], Err: userErr},
		{Name: sipCheckNames[1], Err: callerErr},
		{Name: sipCheckNames[2], Err: offerErr},
		{Name: sipCheckNames[3], Err: calleeErr},
		{Name: sipCheckNames[4], Err: answerErr},
		{Name: sipCheckNames[5], Err: present(byeOK, byeMsg)},
		{Name: sipCheckNames[6], Err: errors.Join(absent(failure, "the caller got %d to its INVITE"), unparsedErr)},
		{Name: sipCheckNames[7], Err: errors.Join(absent(early, "the caller got a %d with a body"), unparsedErr)},
		{Name: sipCheckNames[8], Err: errors.Join(otherInvite(call, invite, callee.IP), unparsedErr)},
		{Name: sipCheckNames[9], Err: errors.Join(stray(call, kamSIP, callerSIP, calleeSIP), unparsedErr)},
	}
}

// stray reports the first message of the call that does not go between kam
// and one of uas.
func stray(call []SIPPacket, kam netip.AddrPort, uas ...netip.AddrPort) error {
	for _, p := range call {
		if !slices.ContainsFunc(uas, func(ua netip.AddrPort) bool { return p.on(kam, ua) || p.on(ua, kam) }) {
			return fmt.Errorf("CSeq %d %s from %s to %s is on no hop of the call", p.m.CSeqNum, p.m.CSeqMethod, p.src, p.dst)
		}
	}
	return nil
}

// otherInvite reports a message of an INVITE transaction other than the
// caller's INVITE and its copy to the callee. The direction matters: the
// callee numbers its own requests (RFC 3261 section 12.2.1.1).
func otherInvite(call []SIPPacket, invite *SIPPacket, callee netip.Addr) error {
	for _, p := range call {
		m := p.m
		ours := m.IsRequest && (p.src == invite.src || p.dst.Addr() == callee) ||
			!m.IsRequest && (p.dst == invite.src || p.src.Addr() == callee)
		if m.CSeqMethod != "INVITE" || ours && m.CSeqNum == invite.m.CSeqNum {
			continue
		}
		return fmt.Errorf("out of scope: another INVITE transaction, CSeq %d, from %s to %s", m.CSeqNum, p.src, p.dst)
	}
	return nil
}

// CallMessages returns the messages whose Call-ID match accepts among the
// datagrams to or from port, and an error that counts those that did not
// parse, keep-alives aside: any of them may be a message that must be
// absent.
func CallMessages(udps []capture.UDP, port uint16, match func(callID string) bool) ([]SIPPacket, error) {
	var call []SIPPacket
	unparsed := 0
	for _, u := range udps {
		if u.Src.Port() != port && u.Dst.Port() != port {
			continue
		}
		m, err := sipmsg.Parse(u.Payload)
		if err != nil {
			if !errors.Is(err, sipmsg.ErrKeepAlive) {
				unparsed++
			}
			continue
		}
		if match(m.CallID) {
			call = append(call, SIPPacket{u.Src, u.Dst, u.At, m})
		}
	}
	if unparsed > 0 {
		return call, fmt.Errorf("SIP datagrams that did not parse: %d", unparsed)
	}
	return call, nil
}

// callerInvite returns the first INVITE to Kamailio of the caller's call,
// whose Call-ID names the call, or nil: of its first call that was
// answered, or else of its last, as a caller may give up others before it.
func callerInvite(udps []capture.UDP, callerSIP, kamSIP netip.AddrPort) *SIPPacket {
	calls := callerInvites(udps, callerSIP, kamSIP)
	for i, inv := range calls {
		if i == len(calls)-1 || answered(udps, inv) {
			return &calls[i]
		}
	}
	return nil
}

// CallerInvites returns the first INVITE to Kamailio of each call that c's
// caller placed.
func CallerInvites(udps []capture.UDP, t topology.Topology, c Call) ([]SIPPacket, error) {
	caller, err := t.UA(c.Caller)
	if err != nil {
		return nil, err
	}
	return callerInvites(udps, netip.AddrPortFrom(caller.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)), nil
}

func callerInvites(udps []capture.UDP, callerSIP, kamSIP netip.AddrPort) []SIPPacket {
	var calls []SIPPacket
	for _, u := range udps {
		if u.Src != callerSIP || u.Dst != kamSIP {
			continue
		}
		m, err := sipmsg.Parse(u.Payload)
		if err == nil && m.IsRequest && m.Method == "INVITE" && !slices.ContainsFunc(calls, func(p SIPPacket) bool { return p.m.CallID == m.CallID }) {
			calls = append(calls, SIPPacket{u.Src, u.Dst, u.At, m})
		}
	}
	return calls
}

// answered reports whether inv's sender got a 2xx for it.
func answered(udps []capture.UDP, inv SIPPacket) bool {
	m, ok := FinalResponse(udps, inv)
	return ok && m.Status/100 == 2
}

// FinalResponse returns the first final response that inv's sender got for
// it, if any.
func FinalResponse(udps []capture.UDP, inv SIPPacket) (sipmsg.Message, bool) {
	for _, u := range udps {
		if u.Src != inv.dst || u.Dst != inv.src {
			continue
		}
		m, err := sipmsg.Parse(u.Payload)
		if err == nil && !m.IsRequest && m.CallID == inv.m.CallID && m.CSeqMethod == "INVITE" && m.CSeqNum == inv.m.CSeqNum && m.Status >= 200 {
			return m, true
		}
	}
	return sipmsg.Message{}, false
}

// on reports whether p went from src to dst.
func (p *SIPPacket) on(src, dst netip.AddrPort) bool {
	return p.src == src && p.dst == dst
}

func present(p *SIPPacket, msg string) error {
	if p == nil {
		return errors.New(msg)
	}
	return nil
}

func absent(p *SIPPacket, format string) error {
	if p != nil {
		return fmt.Errorf(format, p.m.Status)
	}
	return nil
}

// AudioSDP returns m's SDP, and an error unless it has an audio stream.
// Only a body declared application/sdp is read as SDP.
func AudioSDP(m sipmsg.Message) (sipmsg.SDP, error) {
	if mt, _, err := mime.ParseMediaType(m.ContentType); err != nil || mt != "application/sdp" {
		return sipmsg.SDP{}, fmt.Errorf("no SDP: Content-Type is %q", m.ContentType)
	}
	s, err := sipmsg.ParseSDP(m.Body)
	if err == nil && s.Audio == nil {
		err = errors.New("no audio stream in the SDP")
	}
	return s, err
}

// sdpAddr returns the audio RTP address of m's SDP body.
func sdpAddr(m sipmsg.Message) (netip.AddrPort, error) {
	s, err := AudioSDP(m)
	if err != nil {
		return netip.AddrPort{}, err
	}
	return netip.AddrPortFrom(s.ConnAddr, s.Audio.Port), nil
}

// sdpMsg returns p's SDP and when it was captured; the SDP is empty
// without p or a body that sdpAddr reads.
func sdpMsg(p *SIPPacket) judge.SDPMsg {
	if p == nil {
		return judge.SDPMsg{}
	}
	m := judge.SDPMsg{At: p.at}
	if _, err := sdpAddr(p.m); err == nil {
		m.SDP, _ = sipmsg.ParseSDP(p.m.Body)
	}
	return m
}

// sdpOf returns the RTP address in the SDP of p, the message what.
func sdpOf(p *SIPPacket, what string) (netip.AddrPort, error) {
	if p == nil {
		return netip.AddrPort{}, fmt.Errorf("no %s", what)
	}
	a, err := sdpAddr(p.m)
	if err != nil {
		return a, fmt.Errorf("%s: %w", what, err)
	}
	return a, nil
}

// ownSDP checks that p's SDP names ua's own address and RTP port.
func ownSDP(p *SIPPacket, ua topology.UA, what string) (netip.AddrPort, error) {
	a, err := sdpOf(p, what)
	if want := netip.AddrPortFrom(ua.IP, ua.RTPPort); err == nil && a != want {
		err = fmt.Errorf("%s names %s, want %s's %s", what, a, ua.Name, want)
	}
	return a, err
}

// viaRelay checks that p's SDP sends the media to the relay.
func viaRelay(p *SIPPacket, relay topology.Relay, what string) (netip.AddrPort, error) {
	a, err := sdpOf(p, what)
	switch {
	case err != nil:
		return a, err
	case a.Addr() != relay.IP:
		return a, fmt.Errorf("%s has c=%s, want %s's %s", what, a.Addr(), relay.Name, relay.IP)
	case !relay.InMedia(a):
		return a, fmt.Errorf("%s has port %d, outside %d to %d", what, a.Port(), relay.MediaMin, relay.MediaMax)
	}
	return a, nil
}
