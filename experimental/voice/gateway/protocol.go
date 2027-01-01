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

// Package gateway is the endpoint of one synthetic call that a lab proxy
// passes on. It takes a small part of SIP, SDP and RTP and ignores the rest.
package gateway

import (
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// request is a SIP request with the fields a dialog is matched by.
type request struct {
	sipua.Msg
	method         string
	seq            int
	callID         string
	fromTag, toTag string
}

// tag returns the tag of a From or To header, or nothing if it has
// parameters behind it or writes ";tag=" another way.
func tag(header string) string {
	_, t, _ := strings.Cut(header, ";tag=")
	if strings.ContainsAny(t, "; \t,") {
		return ""
	}
	return t
}

// parseRequest reads a request with one of each header a dialog needs. It
// refuses control characters in the headers, since a reply repeats them.
func parseRequest(b []byte) (request, error) {
	head, _, ok := strings.Cut(string(b), "\r\n\r\n")
	if !ok {
		return request{}, errors.New("no end of the headers")
	}
	if strings.ContainsFunc(strings.ReplaceAll(head, "\r\n", ""), unicode.IsControl) {
		return request{}, errors.New("control character in the headers")
	}
	m, err := sipua.Parse(b)
	if err != nil {
		return request{}, err
	}
	for _, h := range []string{"from", "to", "call-id", "cseq", "content-length"} {
		if len(m.All(h)) != 1 {
			return request{}, errors.New("need one " + h)
		}
	}
	start, cseq := strings.Fields(m.Start), strings.Fields(m.Get("cseq"))
	if len(start) != 3 || start[2] != "SIP/2.0" || len(cseq) != 2 || cseq[1] != start[0] {
		return request{}, errors.New("bad request line or CSeq")
	}
	seq, err := strconv.ParseUint(cseq[0], 10, 31)
	if err != nil {
		return request{}, errors.New("bad CSeq number")
	}
	if m.Get("content-length") != strconv.Itoa(len(m.Body)) {
		return request{}, errors.New("body is not as long as Content-Length says")
	}
	r := request{Msg: m, method: start[0], seq: int(seq), callID: m.Get("call-id"), fromTag: tag(m.Get("from")), toTag: tag(m.Get("to"))}
	if r.callID == "" || r.fromTag == "" || m.Get("via") == "" {
		return request{}, errors.New("no Call-ID, From tag or Via")
	}
	return r, nil
}

// offer returns where the offer of a first INVITE wants the audio, which is
// one plain PCMU stream to an allowed port of a relay.
func (e *Endpoint) offer(r request) (netip.AddrPort, error) {
	if !strings.HasPrefix(strings.Fields(r.Start)[1], "sip:"+e.Extension+"@") {
		return netip.AddrPort{}, errors.New("another extension")
	}
	if strings.Contains(strings.ToLower(r.Get("to")), "tag=") {
		return netip.AddrPort{}, errors.New("INVITE inside a dialog")
	}
	if len(r.All("content-type")) != 1 || !strings.EqualFold(r.Get("content-type"), "application/sdp") {
		return netip.AddrPort{}, errors.New("the body is not SDP")
	}
	streams := 0
	for line := range strings.Lines(r.Body) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "m=") {
			streams++
		}
		if strings.HasPrefix(line, "a=rtpmap:0 ") && !strings.EqualFold(line, "a=rtpmap:0 PCMU/8000") {
			return netip.AddrPort{}, errors.New("payload type 0 is not PCMU")
		}
	}
	s, err := sipmsg.ParseSDP([]byte(r.Body))
	if err != nil {
		return netip.AddrPort{}, err
	}
	if streams != 1 || s.Audio == nil || s.Audio.Proto != "RTP/AVP" || s.Audio.Dir != "sendrecv" || !slices.Contains(s.Audio.PayloadTypes, 0) {
		return netip.AddrPort{}, errors.New("not one sendrecv RTP/AVP stream with payload type 0")
	}
	if !slices.Contains(e.Relays, s.ConnAddr) || s.Audio.Port < e.Low || s.Audio.Port > e.High {
		return netip.AddrPort{}, errors.New("audio does not go to an allowed port of a relay")
	}
	return netip.AddrPortFrom(s.ConnAddr, s.Audio.Port), nil
}
