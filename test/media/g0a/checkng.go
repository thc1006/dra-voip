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
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// kamailioLogCheck is the one CheckNG check that does not read the capture.
const kamailioLogCheck = "kamailio log"

// ngMaxDepth bounds the nesting parseNG follows; RTPengine's replies nest
// a few levels.
const ngMaxDepth = 32

var errBencode = errors.New("ng: bad bencode")

// ngMessage is an NG datagram: a cookie, a space and a bencoded dictionary,
// of which only the top-level string values are kept.
type ngMessage struct {
	cookie string
	dict   map[string]string
}

// parseNG reads an NG message. Nested values are checked and skipped; a
// repeated key in any dictionary and bytes after the top-level one are
// errors.
func parseNG(b []byte) (ngMessage, error) {
	cookie, rest, ok := bytes.Cut(b, []byte(" "))
	if !ok || len(cookie) == 0 || len(rest) == 0 || rest[0] != 'd' {
		return ngMessage{}, errors.New("ng: no cookie and dictionary")
	}
	m := ngMessage{cookie: string(cookie), dict: map[string]string{}}
	d := bdecoder{b: rest, i: 1}
	seen := map[string]bool{}
	for d.i < len(rest) && rest[d.i] != 'e' {
		k, err := d.str()
		if err != nil {
			return ngMessage{}, err
		}
		// Keys are unique; with a repeat, readers could disagree on the value.
		if seen[string(k)] {
			return ngMessage{}, fmt.Errorf("ng: key %q repeated", k)
		}
		seen[string(k)] = true
		if d.i < len(rest) && isDigit(rest[d.i]) {
			v, err := d.str()
			if err != nil {
				return ngMessage{}, err
			}
			m.dict[string(k)] = string(v)
		} else if err := d.skip(1); err != nil {
			return ngMessage{}, err
		}
	}
	if d.i != len(rest)-1 {
		return ngMessage{}, errBencode
	}
	return m, nil
}

type bdecoder struct {
	b []byte
	i int
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// str reads a byte string, <length>:<bytes>.
func (d *bdecoder) str() ([]byte, error) {
	j := d.i
	for j < len(d.b) && isDigit(d.b[j]) {
		j++
	}
	if j == d.i || j-d.i > 6 || j >= len(d.b) || d.b[j] != ':' {
		return nil, errBencode
	}
	n, _ := strconv.Atoi(string(d.b[d.i:j])) // at most six digits
	if n > len(d.b)-j-1 {
		return nil, errBencode
	}
	d.i = j + 1 + n
	return d.b[j+1 : d.i], nil
}

// skip reads one value of any kind.
func (d *bdecoder) skip(depth int) error {
	if depth > ngMaxDepth || d.i >= len(d.b) {
		return errBencode
	}
	switch c := d.b[d.i]; {
	case isDigit(c):
		_, err := d.str()
		return err
	case c == 'i':
		j := bytes.IndexByte(d.b[d.i:], 'e')
		if j < 0 {
			return errBencode
		}
		if _, err := strconv.ParseInt(string(d.b[d.i+1:d.i+j]), 10, 64); err != nil {
			return errBencode
		}
		d.i += j + 1
	case c == 'l' || c == 'd':
		d.i++
		keys := map[string]bool{}
		for d.i < len(d.b) && d.b[d.i] != 'e' {
			if c == 'd' {
				k, err := d.str()
				if err != nil || keys[string(k)] {
					return errBencode
				}
				keys[string(k)] = true
			}
			if err := d.skip(depth + 1); err != nil {
				return err
			}
		}
		if d.i >= len(d.b) {
			return errBencode
		}
		d.i++
	default:
		return errBencode
	}
	return nil
}

// ngDatagram is a parsed NG message and where it was in the capture.
type ngDatagram struct {
	at       int // index in the capture
	src, dst netip.AddrPort
	m        ngMessage
}

// CheckNG checks the NG traffic of call c, by the Call-ID of the caller's
// INVITE: the caller's relay must get one offer cookie (a
// retransmission reuses it) and at least one answer and delete, no new
// answer after a delete, each delete answered ok; other relays none of its
// commands. A reply answers a request with its cookie, from the request's
// destination to its source, after it. NG datagrams between Kamailio and an
// NG port that do not parse fail all four NG checks, since one could be a
// second offer, a late answer, a delete with no ok reply or a command to
// another relay; others are skipped. Kamailio's log must have G0-READY and
// no G0-FAIL of the call or of no call.
func CheckNG(udps []capture.UDP, t topology.Topology, c Call, kamailioLog []byte) []Check {
	names := []string{"ng offer", "ng answer", "ng delete", "ng other relays"}
	caller, _, err := c.check(t)
	var relay topology.Relay
	if err == nil {
		relay, err = t.Relay(t.Sets[c.Caller])
	}
	var invite *SIPPacket
	if err == nil {
		callerSIP, kamSIP := netip.AddrPortFrom(caller.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
		if invite = callerInvite(udps, callerSIP, kamSIP); invite == nil {
			err = fmt.Errorf("no INVITE from %s to %s", callerSIP, kamSIP)
		}
	}
	callID := ""
	if invite != nil {
		callID = invite.m.CallID
	}
	logCheck := Check{Name: kamailioLogCheck, Err: checkKamailioLog(kamailioLog, callID, t.G2)}
	if err != nil {
		var checks []Check
		for _, n := range names {
			checks = append(checks, Check{Name: n, Err: err})
		}
		return append(checks, logCheck)
	}

	ngAddr := netip.AddrPortFrom(relay.IP, relay.NGPort)
	isNG := func(a netip.AddrPort) bool {
		return slices.ContainsFunc(t.Relays, func(r topology.Relay) bool { return a == netip.AddrPortFrom(r.IP, r.NGPort) })
	}
	cookies := map[string][]string{}
	deleted := false
	var late []string // cookies of answers first sent after a delete
	var requests, replies []ngDatagram
	var others []string
	unparsed := 0
	for i, u := range udps {
		toNG, fromNG := isNG(u.Dst), isNG(u.Src)
		if !toNG && !fromNG {
			continue
		}
		m, err := parseNG(u.Payload)
		switch {
		case err != nil:
			if (toNG && u.Src.Addr() == t.Kamailio.IP) || (fromNG && u.Dst.Addr() == t.Kamailio.IP) {
				unparsed++
			}
		case fromNG:
			replies = append(replies, ngDatagram{i, u.Src, u.Dst, m})
		case u.Src.Addr() != t.Kamailio.IP || m.dict["call-id"] != invite.m.CallID || m.dict["command"] == "ping":
		case u.Dst != ngAddr:
			others = append(others, fmt.Sprintf("%s to %s", m.dict["command"], u.Dst))
		default:
			cmd := m.dict["command"]
			deleted = deleted || cmd == "delete"
			if cmd == "answer" && deleted && !slices.Contains(cookies[cmd], m.cookie) {
				late = append(late, m.cookie)
			}
			if !slices.Contains(cookies[cmd], m.cookie) {
				cookies[cmd] = append(cookies[cmd], m.cookie)
			}
			requests = append(requests, ngDatagram{i, u.Src, u.Dst, m})
		}
	}
	// replied finds the first reply to req.
	replied := func(req ngDatagram) (ngMessage, bool) {
		i := slices.IndexFunc(replies, func(r ngDatagram) bool {
			return r.at > req.at && r.m.cookie == req.m.cookie && r.src == req.dst && r.dst == req.src
		})
		if i < 0 {
			return ngMessage{}, false
		}
		return replies[i].m, true
	}

	// Any of them may be the command that must be absent.
	var unparsedErr error
	if unparsed > 0 {
		unparsedErr = fmt.Errorf("NG datagrams that did not parse: %d", unparsed)
	}
	var offerErr, answerErr, deleteErr, otherErr error
	if n := len(cookies["offer"]); n != 1 {
		offerErr = fmt.Errorf("%d offers to %s, want 1", n, relay.Name)
	}
	if len(cookies["answer"]) == 0 {
		answerErr = fmt.Errorf("no answer to %s", relay.Name)
	}
	if len(late) > 0 {
		answerErr = fmt.Errorf("answers after the delete: %s", strings.Join(late, ", "))
	}
	if len(cookies["delete"]) == 0 {
		deleteErr = fmt.Errorf("no delete to %s", relay.Name)
	}
	for _, cookie := range cookies["delete"] {
		ok := slices.ContainsFunc(requests, func(req ngDatagram) bool {
			r, found := replied(req)
			return req.m.cookie == cookie && found && r.dict["result"] == "ok"
		})
		if !ok {
			deleteErr = errors.Join(deleteErr, fmt.Errorf("delete %s: no ok reply from %s", cookie, relay.Name))
		}
	}
	if len(others) > 0 {
		otherErr = fmt.Errorf("commands to other relays: %s", strings.Join(others, ", "))
	}
	return []Check{
		{Name: names[0], Err: errors.Join(offerErr, unparsedErr)}, {Name: names[1], Err: errors.Join(answerErr, unparsedErr)},
		{Name: names[2], Err: errors.Join(deleteErr, unparsedErr)}, {Name: names[3], Err: errors.Join(otherErr, unparsedErr)}, logCheck,
	}
}

// checkKamailioLog checks Kamailio's log for G0-READY and against the
// G0-FAIL lines of call callID or of no call; of any call when callID is "".
// With g2 the log is g2.cfg's: G2-READY, and its G2- lines of the levels
// WARNING, ERROR and ALERT.
func checkKamailioLog(kamailioLog []byte, callID string, g2 bool) error {
	var logErr error
	readyMark := "G0-READY"
	if g2 {
		readyMark = "G2-READY"
	}
	// The ready line is logged at startup, so an empty log, or one cut
	// before Kamailio was ready, cannot pass.
	ready := false
	var fails []string
	for l := range strings.Lines(string(kamailioLog)) {
		ready = ready || strings.HasSuffix(strings.TrimSpace(l), "<script>: "+readyMark)
		i := strings.Index(l, "G0-FAIL")
		if g2 {
			i = strings.Index(l, "<script>: G2")
			if i < 0 {
				continue
			}
			// g2.cfg's lines start G2- but for "G2 pending delete not recorded".
			rest := l[i+len("<script>: G2"):]
			if !strings.HasPrefix(rest, "-") && !strings.HasPrefix(rest, " ") ||
				!strings.Contains(l[:i], " WARNING: ") && !strings.Contains(l[:i], " ERROR: ") && !strings.Contains(l[:i], " ALERT: ") {
				continue
			}
			i += len("<script>: ")
		}
		if i < 0 {
			continue
		}
		fail := strings.TrimSpace(l[i:])
		// g0.cfg ends each G0-FAIL line with ci=$ci.
		ci := ""
		if j := strings.LastIndex(fail, " ci="); j >= 0 && fail[j+4:] != "<null>" {
			ci = fail[j+4:]
		}
		if callID == "" || ci == "" || ci == callID {
			fails = append(fails, fail)
		}
	}
	switch {
	case len(kamailioLog) == 0:
		logErr = errors.New("the kamailio log is empty")
	case !ready:
		logErr = fmt.Errorf("the kamailio log has no %s", readyMark)
	}
	if len(fails) > 0 {
		logErr = errors.Join(logErr, fmt.Errorf("kamailio logged %s", strings.Join(fails, "; ")))
	}
	return logErr
}

// ChosenRelay returns the relay of t that took the first offer of call c
// Kamailio sent, for a route that picks the relay itself, as g2.cfg does:
// one that refused the offer, for which Kamailio tries another, is not it.
// It also returns the string keys of that offer, such as the dra-* keys of
// the relay's gate.
func ChosenRelay(udps []capture.UDP, t topology.Topology, c Call) (topology.Relay, map[string]string, error) {
	return firstOffer(udps, t, c, func(u capture.UDP, m ngMessage) bool {
		return slices.ContainsFunc(udps, func(r capture.UDP) bool {
			reply, err := parseNG(r.Payload)
			return r.Src == u.Dst && r.Dst == u.Src && err == nil && reply.cookie == m.cookie && reply.dict["result"] == "ok"
		})
	})
}

// OfferedRelay is ChosenRelay for a call whose first relay does not answer
// its offer: the relay that Kamailio sent the first offer, whatever came of
// it.
func OfferedRelay(udps []capture.UDP, t topology.Topology, c Call) (topology.Relay, map[string]string, error) {
	return firstOffer(udps, t, c, func(capture.UDP, ngMessage) bool { return true })
}

// firstOffer returns the relay and the keys of the first offer of call c
// that Kamailio sent and took accepts.
func firstOffer(udps []capture.UDP, t topology.Topology, c Call, took func(capture.UDP, ngMessage) bool) (topology.Relay, map[string]string, error) {
	caller, err := t.UA(c.Caller)
	if err != nil {
		return topology.Relay{}, nil, err
	}
	callerSIP, kamSIP := netip.AddrPortFrom(caller.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	invite := callerInvite(udps, callerSIP, kamSIP)
	if invite == nil {
		return topology.Relay{}, nil, fmt.Errorf("no INVITE from %s to %s", callerSIP, kamSIP)
	}
	for _, u := range udps {
		i := slices.IndexFunc(t.Relays, func(r topology.Relay) bool { return u.Dst == netip.AddrPortFrom(r.IP, r.NGPort) })
		if i < 0 || u.Src.Addr() != t.Kamailio.IP {
			continue
		}
		m, err := parseNG(u.Payload)
		if err != nil || m.dict["command"] != "offer" || m.dict["call-id"] != invite.m.CallID {
			continue
		}
		if took(u, m) {
			return t.Relays[i], m.dict, nil
		}
	}
	return topology.Relay{}, nil, fmt.Errorf("no relay of %s took an offer of call %s", t.Network, invite.m.CallID)
}
