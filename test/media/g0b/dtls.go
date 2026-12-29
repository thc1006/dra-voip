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

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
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
