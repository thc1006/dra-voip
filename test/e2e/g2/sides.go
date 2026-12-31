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

package g2

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// Sides is what the pjsua logs of a call show: the Call-ID of the
// caller's first INVITE, or that of all of the callee's when the caller's
// log has none, and the SDP that each side got for it, in the INVITE for
// the callee and in the 200 for the caller.
type Sides struct {
	CallID         string
	Caller, Callee sipmsg.SDP
	// gotCaller and gotCallee are whether the logs show Caller and Callee,
	// which may be empty.
	gotCaller, gotCallee bool
}

// ReadSides reads Sides from the pjsua.log of the caller and the callee.
// With an error, Sides has what could be read.
func ReadSides(caller, callee io.Reader) (Sides, error) {
	s, rerr, eerr := readSides(caller, callee)
	return s, errors.Join(rerr, eerr)
}

// readSides is ReadSides with why the caller's log and the callee's do not
// show their part: an unseenError, unless an SDP there does not parse. A log
// with a bad line is unseen even when Sides has an SDP from before it, unless
// that SDP does not parse. Without an INVITE in the caller's, the callee's
// shows the call if it parses and has INVITEs of one Call-ID alone.
func readSides(caller, callee io.Reader) (s Sides, rerr, eerr error) {
	// No date is needed here.
	er, rbad := messages(caller, time.Now())
	ee, ebad := messages(callee, time.Now())
	invite, rerr := first(er, "caller sent no INVITE", func(m message) bool { return m.sent && m.IsRequest && m.Method == "INVITE" })
	if rerr != nil {
		rerr = unseenError{rerr}
	} else {
		s.CallID = invite.CallID
		s.Caller, rerr = sdpOf(er, "caller got no 200 to its INVITE", func(m message) bool {
			return !m.sent && m.CallID == s.CallID && m.Status == 200 && m.CSeqMethod == "INVITE"
		})
	}
	got := func(m message) bool { return !m.sent && m.IsRequest && m.Method == "INVITE" }
	if s.CallID == "" && ebad == nil {
		s.CallID = onlyCall(ee, got)
	}
	s.Callee, eerr = sdpOf(ee, "callee got no INVITE of the call", func(m message) bool { return got(m) && m.CallID == s.CallID })
	s.gotCaller, s.gotCallee = rerr == nil, eerr == nil
	rerr, eerr = orBad(rerr, rbad), orBad(eerr, ebad)
	if rerr != nil {
		rerr = fmt.Errorf("caller: %w", rerr)
	}
	if eerr != nil {
		eerr = fmt.Errorf("callee: %w", eerr)
	}
	return s, rerr, eerr
}

// orBad is err when it is an SDP that does not parse, or else bad, why a log
// has a bad line, as an unseenError, if it has one.
func orBad(err, bad error) error {
	if _, unseen := errors.AsType[unseenError](err); bad != nil && (err == nil || unseen) {
		return unseenError{bad}
	}
	return err
}

// sdpOf is the SDP of the first of ms that is one, or an unseenError of why.
func sdpOf(ms []message, why string, is func(message) bool) (sipmsg.SDP, error) {
	m, err := first(ms, why, is)
	if err != nil {
		return sipmsg.SDP{}, unseenError{err}
	}
	return sipmsg.ParseSDP(m.Body)
}

// onlyCall is the Call-ID of those of ms that are, or "" unless it is one.
func onlyCall(ms []message, are func(message) bool) string {
	var id string
	for _, m := range ms {
		if !are(m) {
			continue
		}
		if id != "" && m.CallID != id {
			return ""
		}
		id = m.CallID
	}
	return id
}

// message is a SIP message in a pjsua log, which pjsua sent or got at at.
type message struct {
	sipmsg.Message
	sent bool
	at   time.Time
}

// messages returns the SIP messages that parse of a pjsua log written
// around ref, which gives them their date. At a line of the log that does
// not parse it returns the messages before it with the error.
func messages(log io.Reader, ref time.Time) ([]message, error) {
	lines, perr := pjlog.Parse(log, ref)
	var out []message
	for _, l := range pjlog.SIPMessages(lines) {
		// pjsua logs the CRLF of a datagram as a newline.
		if m, err := sipmsg.Parse([]byte(strings.ReplaceAll(l.Text, "\n", "\r\n"))); err == nil {
			out = append(out, message{m, l.Sent, l.At})
		}
	}
	return out, perr
}

// SentAt returns when the pjsua log, written around ref, shows its first
// request of method sent.
func SentAt(log []byte, ref time.Time, method string) (time.Time, error) {
	return requestAt(log, ref, method, true)
}

// GotAt is SentAt for the first request of method that the UA got.
func GotAt(log []byte, ref time.Time, method string) (time.Time, error) {
	return requestAt(log, ref, method, false)
}

// AnsweredAt returns when the pjsua log, written around ref, shows its first
// 200 to an INVITE, sent or got.
func AnsweredAt(log []byte, ref time.Time) (time.Time, error) {
	ms, err := messages(bytes.NewReader(log), ref)
	if err != nil {
		return time.Time{}, err
	}
	m, err := first(ms, "no 200 to an INVITE", func(m message) bool { return m.Status == 200 && m.CSeqMethod == "INVITE" })
	return m.at, err
}

func requestAt(log []byte, ref time.Time, method string, sent bool) (time.Time, error) {
	ms, err := messages(bytes.NewReader(log), ref)
	if err != nil {
		return time.Time{}, err
	}
	how := "got"
	if sent {
		how = "sent"
	}
	m, err := first(ms, "no "+method+" "+how, func(m message) bool { return m.sent == sent && m.IsRequest && m.Method == method })
	return m.at, err
}

// HasBYE reports whether the pjsua log, written around ref, shows a BYE of
// the call callID, sent or got.
func HasBYE(log []byte, ref time.Time, callID string) bool {
	ms, _ := messages(bytes.NewReader(log), ref)
	return slices.ContainsFunc(ms, func(m message) bool { return m.IsRequest && m.Method == "BYE" && m.CallID == callID })
}

// UpUntil returns until when the pjsua log, written around ref, shows the
// call callID up by the clock of any host: HostsApart before its first BYE,
// sent or got, or before the log's end.
func UpUntil(log []byte, ref time.Time, callID string) time.Time {
	ms, _ := messages(bytes.NewReader(log), ref)
	m, err := first(ms, "none", func(m message) bool { return m.IsRequest && m.Method == "BYE" && m.CallID == callID })
	if err != nil {
		m.at = ends(log, ref)
	}
	return m.at.Add(-HostsApart)
}

// Before returns what the pjsua log, written around ref, has up to its
// first line at t or later.
func Before(log []byte, ref, t time.Time) []byte {
	lines, err := pjlog.Parse(bytes.NewReader(log), ref)
	i := slices.IndexFunc(lines, func(l pjlog.Line) bool { return !l.At.Before(t) })
	if err != nil || i < 0 {
		return log
	}
	n := 0
	for _, l := range lines[:i] {
		for range 1 + strings.Count(l.Text, "\n") {
			n += bytes.IndexByte(log[n:], '\n') + 1
		}
	}
	return log[:n]
}

// HostsApart is far more than the clocks of two hosts of a run are apart and
// far less than a UA waits before it hangs up.
const HostsApart = time.Second

// Dropped returns an error when a UA's pjsua log shows a BYE of the
// caller's call that neither UA had sent. Both logs were written around
// ref, maybe by the clocks of two hosts, so the UAs' times are compared with
// a margin of HostsApart. The other UA's log must go on past that BYE, or it
// does not show whether that UA sent it.
func Dropped(caller, callee []byte, ref time.Time) error {
	er, rerr := messages(bytes.NewReader(caller), ref)
	ee, eerr := messages(bytes.NewReader(callee), ref)
	invite, err := first(er, "caller sent no INVITE", func(m message) bool { return m.sent && m.IsRequest && m.Method == "INVITE" })
	if errors.Join(rerr, eerr, err) != nil {
		return nil
	}
	bye := func(ms []message, sent bool) (time.Time, bool) {
		m, err := first(ms, "none", func(m message) bool {
			return m.sent == sent && m.IsRequest && m.Method == "BYE" && m.CallID == invite.CallID
		})
		return m.at, err == nil
	}
	for _, p := range []struct {
		ua          string
		own, others []message
		other       []byte
	}{{"caller", er, ee, callee}, {"callee", ee, er, caller}} {
		at, got := bye(p.own, false)
		if !got || !ends(p.other, ref).After(at.Add(HostsApart)) {
			continue
		}
		ownAt, own := bye(p.own, true)
		otherAt, other := bye(p.others, true)
		if (!own || ownAt.After(at)) && (!other || otherAt.After(at.Add(HostsApart))) {
			return fmt.Errorf("the %s got a BYE at %s that neither UA had sent", p.ua, at.UTC().Format("15:04:05.000"))
		}
	}
	return nil
}

// ends returns the time of the last line of a pjsua log, or a zero time.
func ends(log []byte, ref time.Time) time.Time {
	lines, err := pjlog.Parse(bytes.NewReader(log), ref)
	if err != nil || len(lines) == 0 {
		return time.Time{}
	}
	return lines[len(lines)-1].At
}

// Refused returns an error when the pjsua log of a call's caller or
// callee shows a final response of 300 or more to an INVITE, before its
// first line that does not parse.
func Refused(log []byte) error {
	ms, _ := messages(bytes.NewReader(log), time.Now())
	m, err := first(ms, "", func(m message) bool { return m.CSeqMethod == "INVITE" && m.Status >= 300 })
	if err != nil {
		return nil
	}
	return fmt.Errorf("INVITE refused with %d", m.Status)
}

// first returns the first of ms that match takes, or the error none.
func first(ms []message, none string, match func(message) bool) (message, error) {
	for _, m := range ms {
		if match(m) {
			return m, nil
		}
	}
	return message{}, errors.New(none)
}

// InBlock returns an error unless the audio of sdp, which side got, is at
// block b's advertised IP on a port of its media range.
func InBlock(side string, sdp sipmsg.SDP, b v1alpha1.BlockEntry) error {
	if sdp.Audio == nil {
		return fmt.Errorf("%s got no audio stream", side)
	}
	if p := int64(sdp.Audio.Port); sdp.ConnAddr.String() != b.AdvertisedIP || p < b.MediaFirst || p > b.MediaLast {
		return fmt.Errorf("%s got audio at %v port %d, not in block %s at %s ports %d to %d",
			side, sdp.ConnAddr, p, b.Name, b.AdvertisedIP, b.MediaFirst, b.MediaLast)
	}
	return nil
}
