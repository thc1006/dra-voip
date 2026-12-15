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
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// Sides is what the pjsua logs of a call show: the Call-ID of the
// caller's first INVITE, and the SDP that each side got for it, in the
// INVITE for the callee and in the 200 for the caller.
type Sides struct {
	CallID         string
	Caller, Callee sipmsg.SDP
}

// ReadSides reads Sides from the pjsua.log of the caller and the callee.
func ReadSides(caller, callee io.Reader) (Sides, error) {
	var s Sides
	er, err := messages(caller)
	if err != nil {
		return s, fmt.Errorf("caller: %w", err)
	}
	ee, err := messages(callee)
	if err != nil {
		return s, fmt.Errorf("callee: %w", err)
	}
	invite, err := first(er, "caller sent no INVITE", func(m message) bool { return m.sent && m.IsRequest && m.Method == "INVITE" })
	if err != nil {
		return s, err
	}
	s.CallID = invite.CallID
	ok, err := first(er, "caller got no 200 to its INVITE", func(m message) bool {
		return !m.sent && m.CallID == s.CallID && m.Status == 200 && m.CSeqMethod == "INVITE"
	})
	if err == nil {
		s.Caller, err = sipmsg.ParseSDP(ok.Body)
	}
	if err != nil {
		return s, fmt.Errorf("caller: %w", err)
	}
	got, err := first(ee, "callee got no INVITE of the call", func(m message) bool {
		return !m.sent && m.CallID == s.CallID && m.IsRequest && m.Method == "INVITE"
	})
	if err == nil {
		s.Callee, err = sipmsg.ParseSDP(got.Body)
	}
	if err != nil {
		return s, fmt.Errorf("callee: %w", err)
	}
	return s, nil
}

// message is a SIP message in a pjsua log, which pjsua sent or got.
type message struct {
	sipmsg.Message
	sent bool
}

// messages returns the SIP messages of a pjsua log that parse.
func messages(log io.Reader) ([]message, error) {
	// The log has no date, and none is needed here.
	lines, err := pjlog.Parse(log, time.Now())
	if err != nil {
		return nil, err
	}
	var out []message
	for _, l := range pjlog.SIPMessages(lines) {
		// pjsua logs the CRLF of a datagram as a newline.
		if m, err := sipmsg.Parse([]byte(strings.ReplaceAll(l.Text, "\n", "\r\n"))); err == nil {
			out = append(out, message{m, l.Sent})
		}
	}
	return out, nil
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
