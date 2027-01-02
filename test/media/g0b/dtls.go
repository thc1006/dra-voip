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

package g0b

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	fingerprintLine = regexp.MustCompile(`(?im)^a=fingerprint:(.*?)\r?$`)
	// dtlsKeys matches the keys of a channel and, after RTP's, the start of
	// SRTP. A "!" would mark that line as another thread's.
	dtlsKeys = regexp.MustCompile(`(?s)TX: (\S+) key=(\S+)\n.*?RX: (\S+) key=(\S+)\n([^!\n]*SRTP started, keying=DTLS-SRTP)?`)
)

// dtls checks that the relay ended DTLS-SRTP with each UA: every SDP of the
// call has one fingerprint and no SDES key, the relay sends on neither UA's
// fingerprint, and all RTP and RTCP of a leg is under the keys its UA
// negotiated.
func (s *srtpCheck) dtls() {
	// Where the capture lacks an SDP, the others are still judged.
	c, relay, sip, legs, _ := s.call()
	if relay.Name == "" {
		return
	}
	prints := fingerprints(sip)
	for _, at := range []netip.AddrPort{legs.Caller, legs.RelayForCaller, legs.Callee, legs.RelayForCallee} {
		if at.IsValid() && prints[at] == "" {
			s.fail("the SDP of %v is not of DTLS-SRTP with one fingerprint", at)
		}
	}
	for _, p := range [][2]netip.AddrPort{{legs.Caller, legs.RelayForCallee}, {legs.Callee, legs.RelayForCaller}} {
		if fp := prints[p[0]]; fp != "" && fp == prints[p[1]] {
			s.fail("%s gave the other side the fingerprint of %v", relay.Name, p[0])
		}
	}
	udps, whole := s.tap(relay.Name)
	// RFC 7983: a first byte of 128 to 191 is RTP or RTCP, not DTLS.
	udps = slices.DeleteFunc(udps, func(u capture.UDP) bool { return len(u.Payload) == 0 || u.Payload[0]>>6 != 2 })
	// A copy of a packet is not judged again.
	type packet struct {
		src, dst netip.AddrPort
		payload  string
	}
	seen := map[packet]bool{}
	udps = slices.DeleteFunc(udps, func(u capture.UDP) bool {
		p := packet{u.Src, u.Dst, string(u.Payload)}
		had := seen[p]
		seen[p] = true
		return had
	})
	ends, _ := judge.JudgeSDP(judge.Direction{}, legs.SDPs, relay)
	for _, l := range []struct {
		ua        string
		peer      bool // whether ua got an SDP: it makes no handshake without
		at, relay judge.Endpoint
	}{
		{c.Caller, legs.RelayForCaller.IsValid(), ends.Caller, ends.RelayForCaller},
		{c.Callee, legs.RelayForCallee.IsValid() || legs.Callee.IsValid(), ends.Callee, ends.RelayForCallee},
	} {
		if !l.peer {
			continue
		}
		s.use(runjson.ID(l.ua + "-log"))
		log, err := os.ReadFile(filepath.Join(s.dir, l.ua, "out", "pjsua.log"))
		s.void(err)
		s.channel(udps, l.ua, log, "RTP", l.at.RTP, l.relay.RTP, whole)
		s.channel(udps, l.ua, log, "RTCP", l.at.RTCP, l.relay.RTCP, false)
		s.otherPorts(udps, l.ua, l.at, l.relay)
	}
}

// otherPorts checks that all RTP and RTCP between the addresses of ua and the
// relay goes between the RTP ports or between the RTCP ports of their SDPs.
// Unless these give all four, it cannot tell.
func (s *srtpCheck) otherPorts(udps []capture.UDP, ua string, at, relay judge.Endpoint) {
	if !at.RTP.IsValid() || !at.RTCP.IsValid() || !relay.RTP.IsValid() || !relay.RTCP.IsValid() {
		return
	}
	for _, u := range udps {
		a, b := u.Src, u.Dst
		if a.Addr() == relay.RTP.Addr() {
			a, b = b, a
		}
		if a.Addr() != at.RTP.Addr() || b.Addr() != relay.RTP.Addr() {
			continue
		}
		if (a != at.RTP || b != relay.RTP) && (a != at.RTCP || b != relay.RTCP) {
			s.fail("RTP or RTCP from %v to %v, not between the RTP ports or the RTCP ports in the SDPs of %s's leg", u.Src, u.Dst, ua)
			return
		}
	}
}

// channel checks that all packets of channel name, RTP or RTCP, between the
// address at of ua and the relay's are under the keys in ua's log and, with
// both, that there are some each way, which it can tell without the keys: a UA
// that refuses the relay's certificate logs a handshake but no keys.
func (s *srtpCheck) channel(udps []capture.UDP, ua string, log []byte, name string, at, relay netip.AddrPort, both bool) {
	tx, rx, err := loggedKeys(log, name)
	switch {
	case err != nil:
		s.void(fmt.Errorf("the pjsua.log of %s: %w", ua, err))
	case tx == nil && !bytes.HasSuffix(log, []byte(pjsuaEnd)):
		s.void(fmt.Errorf("the pjsua.log of %s is cut or missing", ua))
	case tx == nil:
		s.fail("%s negotiated no DTLS-SRTP for %s", ua, name)
		return
	}
	if !at.IsValid() || !relay.IsValid() {
		s.void(fmt.Errorf("the SDPs of %s's leg do not give both addresses of its %s", ua, name))
		return
	}
	keys := srtp.Keys{at: tx, relay: rx}
	for _, d := range [][2]netip.AddrPort{{at, relay}, {relay, at}} {
		got := s.leg(udps, keys, d[0], d[1])
		if got.badTag > 0 {
			s.fail("%d %s packets from %v to %v are not under the key of %s", got.badTag, name, d[0], d[1], ua)
		}
		// The relay must not send another packet under a used SRTP index.
		if d[0] == relay && got.replays > 0 {
			s.fail("%d %s packets from %v to %v reuse an SRTP index", got.replays, name, d[0], d[1])
		}
		if both && got.good == 0 {
			s.fail("no SRTP from %v to %v", d[0], d[1])
		}
	}
}

// fingerprints returns, by their audio address, the fingerprint of the SDPs
// in udps for DTLS-SRTP, and "" where one of an address has not just one,
// has an SDES key or differs from the one before.
func fingerprints(udps []capture.UDP) map[netip.AddrPort]string {
	out := map[netip.AddrPort]string{}
	for _, u := range udps {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil {
			continue
		}
		sdp, err := sipmsg.ParseSDP(m.Body)
		if err != nil || sdp.Audio == nil {
			continue
		}
		fp := ""
		if l := fingerprintLine.FindAllSubmatch(m.Body, -1); len(l) == 1 && sdp.Audio.Proto == "UDP/TLS/RTP/SAVP" && !bytes.Contains(m.Body, []byte("a=crypto:")) {
			fp = string(bytes.ToLower(l[0][1]))
		}
		at := netip.AddrPortFrom(sdp.ConnAddr, sdp.Audio.Port)
		if had, ok := out[at]; ok && had != fp {
			fp = ""
		}
		out[at] = fp
	}
	return out
}

// dtlsMediaKeys returns, for the analysis of the run of call c in dir, the
// keys that its UAs logged, nil where a log has none: path-srtp judges that.
func dtlsMediaKeys(dir string, t topology.Topology, c g0a.Call) func([]capture.UDP) (srtp.Keys, error) {
	return func(sip []capture.UDP) (srtp.Keys, error) {
		keys := srtp.Keys{}
		_, legs, ok := g0a.SIPCall(sip, t, c)
		if !ok {
			return keys, nil
		}
		l, _ := judge.JudgeSDP(judge.Direction{From: c.Caller, To: c.Callee}, legs.SDPs, topology.Relay{})
		for ua, at := range map[string][2]judge.Endpoint{c.Caller: {l.Caller, l.RelayForCaller}, c.Callee: {l.Callee, l.RelayForCallee}} {
			log, err := os.ReadFile(filepath.Join(dir, ua, "out", "pjsua.log"))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			keys[at[0].RTP], keys[at[1].RTP], _ = loggedKeys(log, "RTP")
			keys[at[0].RTCP], keys[at[1].RTCP], _ = loggedKeys(log, "RTCP")
		}
		return keys, nil
	}
}

// loggedKeys returns the keys under which the UA of the pjsua.log log sent
// and got channel, RTP or RTCP, or nil if log has no handshake for it. Until
// the handshake for RTCP is done pjsua sends RTCP under its key for RTP, so
// tx of RTCP is both keys.
func loggedKeys(log []byte, channel string) (tx, rx []byte, err error) {
	if !bytes.Contains(log, []byte("DTLS-SRTP negotiation for "+channel+" channel completed!")) {
		return nil, nil, nil
	}
	// pjsua 2.18 does not name the channel, and RTP's keys may come last: it
	// logs them as it starts SRTP, and maybe again. Any others are RTCP's.
	all := dtlsKeys.FindAllSubmatch(log, -1)
	i := slices.IndexFunc(all, func(m [][]byte) bool { return m[5] != nil })
	if i >= 0 && channel == "RTCP" {
		rtp := all[i]
		i = slices.IndexFunc(all, func(m [][]byte) bool { return !bytes.Equal(m[2], rtp[2]) })
	}
	if i < 0 {
		return nil, nil, fmt.Errorf("no keys after the handshake for %s", channel)
	}
	m := all[i]
	var keys [2][]byte
	for i := range keys {
		suite := string(m[1+2*i])
		keys[i], err = base64.StdEncoding.DecodeString(string(m[2+2*i]))
		if suite != "AES_CM_128_HMAC_SHA1_80" || err != nil || len(keys[i]) != srtp.KeyLen {
			return nil, nil, fmt.Errorf("a key of %s that this judge cannot use", suite)
		}
	}
	var early []byte
	if channel == "RTCP" {
		if early, _, err = loggedKeys(log, "RTP"); err != nil {
			return nil, nil, err
		}
	}
	return slices.Concat(keys[0], early), keys[1], nil
}

// handshakeSlack is what a datagram may take beyond netem's longest delay.
const handshakeSlack = 5 * time.Millisecond

// excuseHandshakes drops from the health of r's captures, of call c on t in
// dir, each pause that is not over the limit once the time its UA waited
// for a handshake, up to hold for a datagram, is taken out. A pause at the
// relay's tap is one of both UAs, so each must have waited.
func excuseHandshakes(r *runjson.Run, dir string, l lab.Lab, t topology.Topology, c g0a.Call, hold time.Duration) {
	read := func(iface string) []capture.UDP {
		pcap, _, _, _ := captureFiles(dir, iface)
		udps, _, _ := capture.ReadUDP(pcap)
		return udps
	}
	tap := func(host string) (runjson.ID, []capture.UDP) {
		vm, _ := l.HostOf(host)
		return runjson.ID(tapID(vm.Name)), read(lab.MediaTap(vm.Name))
	}
	_, sip := tap("kamailio")
	_, legs, ok := g0a.SIPCall(sip, t, c)
	relay, err := t.Relay(t.Sets[c.Caller])
	if !ok || err != nil {
		return
	}
	relayTap, atRelay := tap(relay.Name)
	callerTap, atCaller := tap(c.Caller)
	calleeTap, atCallee := tap(c.Callee)
	caller := handshakeWaits(atRelay, atCaller, legs.RelayForCaller, legs.Caller, hold)
	// The bridge's control traffic is the callee's.
	callee := handshakeWaits(atRelay, atCallee, legs.RelayForCallee, legs.Callee, hold, read(lab.MediaBridge))
	waits := map[runjson.ID][][]runjson.Interval{"bridge": {callee}, relayTap: {caller, callee}, callerTap: {caller}, calleeTap: {callee}}
	for i := range r.Directions {
		loss := &r.Directions[i].Loss
		loss.SenderToRelay.CaptureIncomplete, loss.RelayToReceiver.CaptureIncomplete, loss.EndToEnd.CaptureIncomplete = nil, nil, nil
	}
	for i := range r.CaptureHealth {
		h := &r.CaptureHealth[i]
		if uas, ok := waits[h.Capture]; ok {
			h.Continuity.Gaps = slices.DeleteFunc(h.Continuity.Gaps, func(g runjson.Gap) bool {
				return !slices.ContainsFunc(uas, func(ua []runjson.Interval) bool {
					return evidence.ControlGaps(nil, g.From, g.From.Add(outsideWaits(g, ua))) != nil
				})
			})
		}
		if !h.Whole() {
			g0a.AddIncomplete(r, h.Capture)
		}
	}
}

// handshakeWaits returns when netem held a handshake datagram from relay to
// ua, up to hold: from its time at the relay's tap to that at the UA's. A
// UA waits for none once it sent RTP. There are none if one of the taps and
// others lacks a datagram between the two hosts that another has until then.
func handshakeWaits(atRelay, atUA []capture.UDP, relay, ua netip.AddrPort, hold time.Duration, others ...[]capture.UDP) []runjson.Interval {
	i := slices.IndexFunc(atUA, func(u capture.UDP) bool {
		return u.Src == ua && u.Dst == relay && len(u.Payload) > 0 && u.Payload[0]>>6 == 2
	})
	if i < 0 {
		return nil
	}
	end := atUA[i].At
	passed, same := pairs(atRelay, atUA, relay.Addr(), ua.Addr(), end)
	_, back := pairs(atUA, atRelay, ua.Addr(), relay.Addr(), end)
	same = same && back
	for _, o := range others {
		_, there := pairs(atRelay, o, relay.Addr(), ua.Addr(), end)
		_, back := pairs(atUA, o, ua.Addr(), relay.Addr(), end)
		same = same && there && back
	}
	if !same {
		return nil
	}
	var out []runjson.Interval
	for _, p := range passed {
		from, to := p[0].At, p[1].At
		// A flight starts with a handshake record or a change of cipher.
		handshake := bytes.HasPrefix(p[0].Payload, []byte{22}) || bytes.HasPrefix(p[0].Payload, []byte{20})
		if handshake && p[0].Src == relay && p[0].Dst == ua && !to.After(end) && to.Sub(from) <= hold {
			out = append(out, runjson.Interval{From: from, To: to})
		}
	}
	return out
}

// pairs returns each datagram from src to dst, whatever the ports, that sent
// has until end with the same one in got, which may be later, and whether
// neither capture lacks one that the other has until end.
func pairs(sent, got []capture.UDP, src, dst netip.Addr, end time.Time) ([][2]capture.UDP, bool) {
	other := func(u capture.UDP) bool { return u.Src.Addr() != src || u.Dst.Addr() != dst }
	left := slices.DeleteFunc(slices.Clone(got), other)
	var out [][2]capture.UDP
	for _, s := range sent {
		if other(s) || s.At.After(end) {
			continue
		}
		i := slices.IndexFunc(left, func(u capture.UDP) bool {
			return u.Src == s.Src && u.Dst == s.Dst && !u.At.Before(s.At) && bytes.Equal(u.Payload, s.Payload)
		})
		if i < 0 {
			return nil, false
		}
		out = append(out, [2]capture.UDP{s, left[i]})
		left = slices.Delete(left, i, i+1)
	}
	return out, !slices.ContainsFunc(left, func(u capture.UDP) bool { return !u.At.After(end) })
}

// outsideWaits returns how much of g is outside waits, which may overlap.
func outsideWaits(g runjson.Gap, waits []runjson.Interval) time.Duration {
	left, at := g.To.Sub(g.From), g.From
	for _, w := range waits {
		if w.From.After(at) {
			at = w.From
		}
		to := w.To
		if to.After(g.To) {
			to = g.To
		}
		if to.After(at) {
			left -= to.Sub(at)
			at = to
		}
	}
	return left
}
