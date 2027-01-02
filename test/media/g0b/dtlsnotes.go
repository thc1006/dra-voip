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
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// DTLSNotes returns what the relay's tap has of the DTLS-SRTP call of r in
// dir from its refused re-INVITE on: each DTLS datagram, by its time after
// the refusal, and the longest gap in the RTP each way of both legs, up to
// the BYE or else the end of the capture. It also counts the handshakes in
// the pjsua logs. None of it is judged.
func DTLSNotes(dir string, r runjson.Run) ([]string, error) {
	s := srtpCheck{dir: dir, r: r}
	c, relay, sip, legs, ok := s.call()
	if !ok {
		return nil, errors.Join(s.voids...)
	}
	sent, refused, err := s.refusal(c, sip)
	if err != nil {
		return nil, err
	}
	udps, _ := s.tap(relay.Name)
	var notes []string
	for _, why := range s.voids {
		notes = append(notes, g0a.MaskText(dir, why.Error()))
	}
	for _, u := range udps {
		if n := dtlsNote(u, refused); n != "" && !u.At.Before(sent) && (u.Src.Addr() == relay.IP || u.Dst.Addr() == relay.IP) {
			notes = append(notes, n)
		}
	}
	end := hangup(sip, refused)
	if end.IsZero() && len(udps) > 0 {
		end = udps[len(udps)-1].At
	}
	for _, way := range [][2]netip.AddrPort{{legs.Caller, legs.RelayForCaller}, {legs.RelayForCaller, legs.Caller}, {legs.Callee, legs.RelayForCallee}, {legs.RelayForCallee, legs.Callee}} {
		what := "no RTP from the re-INVITE on"
		if gap, ok := longestGap(udps, way, sent, end); ok {
			what = fmt.Sprintf("longest gap in the RTP %v", gap.Round(time.Millisecond))
		}
		notes = append(notes, fmt.Sprintf("%v to %v: %s", way[0], way[1], what))
	}
	for _, ua := range []string{c.Caller, c.Callee} {
		log, err := os.ReadFile(filepath.Join(dir, ua, "out", "pjsua.log"))
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s: handshakes not counted: %s", ua, g0a.MaskText(dir, err.Error())))
			continue
		}
		notes = append(notes, fmt.Sprintf("%s logged %d completed handshakes, 2 of them RTP's and RTCP's at the setup", ua, bytes.Count(log, []byte("channel completed!"))))
	}
	return notes, nil
}

// dtlsNote describes u by its time after refused, or is "" if u is no DTLS.
func dtlsNote(u capture.UDP, refused time.Time) string {
	p := u.Payload
	// RFC 7983: a first byte of 20 to 63 is DTLS. The digits of an NG cookie
	// are there too, but 254 is the major version of DTLS 1.0 and 1.2 alone.
	if len(p) <= 13 || p[0] < 20 || p[0] > 63 || p[1] != 254 {
		return ""
	}
	epoch, kind := binary.BigEndian.Uint16(p[3:]), ""
	if n, ok := handshakeType(p); ok {
		kind = fmt.Sprintf(", handshake type %d", n)
	}
	return fmt.Sprintf("%v after the refusal, %v to %v: DTLS content type %d, epoch %d%s", u.At.Sub(refused).Round(time.Millisecond), u.Src, u.Dst, p[0], epoch, kind)
}

// handshakeType is the type of the DTLS handshake message in p, or false if
// p has none in the clear.
func handshakeType(p []byte) (byte, bool) {
	if len(p) <= 13 || p[0] != 22 || binary.BigEndian.Uint16(p[3:]) != 0 {
		return 0, false
	}
	return p[13], true
}

// longestGap is the longest time from one RTP packet of way to the next, or
// to end after the last, that was not over at from. ok is false if way had
// no RTP from then to end.
func longestGap(udps []capture.UDP, way [2]netip.AddrPort, from, end time.Time) (gap time.Duration, ok bool) {
	last := from
	for _, u := range udps {
		// RFC 7983: a first byte of 128 to 191 is RTP.
		if u.Src != way[0] || u.Dst != way[1] || len(u.Payload) == 0 || u.Payload[0]>>6 != 2 || u.At.After(end) {
			continue
		}
		if !u.At.Before(from) {
			gap, ok = max(gap, u.At.Sub(last)), true
		}
		last = u.At
	}
	return max(gap, end.Sub(last)), ok
}

// hangup returns when the first BYE after from came, or zero.
func hangup(sip []capture.UDP, from time.Time) time.Time {
	for _, u := range sip {
		if m, err := sipmsg.Parse(u.Payload); err == nil && m.IsRequest && m.Method == "BYE" && u.At.After(from) {
			return u.At
		}
	}
	return time.Time{}
}

// refusal returns when the caller of c sent its last re-INVITE that was
// refused, and when the refusal came.
func (s *srtpCheck) refusal(c g0a.Call, sip []capture.UDP) (sent, refused time.Time, err error) {
	t, _, _ := runTopology(s.dir) // read by call
	ua, _ := t.UA(c.Caller)
	caller := netip.AddrPortFrom(ua.IP, t.SIPPort)
	invites := map[uint32]time.Time{}
	for _, u := range sip {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CSeqMethod != "INVITE" {
			continue
		}
		if m.IsRequest && m.Method == "INVITE" && u.Src == caller && invites[m.CSeqNum].IsZero() {
			invites[m.CSeqNum] = u.At
		}
		if at := invites[m.CSeqNum]; !m.IsRequest && m.Status >= 300 && u.Dst == caller && !at.IsZero() {
			sent, refused = at, u.At
		}
	}
	if refused.IsZero() {
		err = errors.New("the capture at Kamailio has no refused re-INVITE")
	}
	return sent, refused, err
}
