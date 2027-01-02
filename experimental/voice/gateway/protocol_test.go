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

package gateway

import (
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/sipua"
)

const callee = "<sip:9910@lab>"

// message is a request of the lab's caller as the proxy passes it on.
func message(method, to, body string, seq int) []byte {
	return sipua.Msg{Start: method + " sip:9910@lab SIP/2.0", Body: body, Hdrs: [][2]string{
		{"via", "SIP/2.0/UDP 127.0.0.1:5091;branch=z9hG4bKlab"}, {"from", "<sip:s@lab>;tag=t1"}, {"to", to},
		{"call-id", "case1"}, {"cseq", fmt.Sprintf("%d %s", seq, method)}}}.Bytes()
}

var plain = Endpoint{Extension: "9910", Relays: []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.3")}, Low: 4000, High: 4001}

func TestParseRequest(t *testing.T) {
	good := string(message("BYE", callee+";tag=e", "", 2))
	r, err := parseRequest([]byte(good))
	if err != nil || r.method != "BYE" || r.seq != 2 || r.callID != "case1" || r.fromTag != "t1" || r.toTag != "e" {
		t.Fatalf("parseRequest(%q) = %+v, %v", good, r, err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"response", "BYE sip:9910@lab SIP/2.0", "SIP/2.0 200 OK"},
		{"no end", "\r\n\r\n", "\r\n"},
		{"no Via", "Via: ", "X: "},
		{"no Call-ID", "Call-ID: ", "X: "},
		{"empty Call-ID", "case1", ""},
		{"two From", "From: ", "From: <sip:x@lab>;tag=x\r\nf: "},
		{"no From tag", ";tag=t1", ""},
		{"parameter after the tag", ";tag=t1", ";tag=t1;x=y"},
		{"other method in CSeq", "2 BYE", "2 ACK"},
		{"negative CSeq", "2 BYE", "-2 BYE"},
		{"large CSeq", "2 BYE", "4294967296 BYE"},
		{"longer body", "Content-Length: 0", "Content-Length: 1"},
		{"no Content-Length", "Content-Length: 0", "X: 0"},
		{"bare LF in a header", "<sip:s@lab>", "<sip:s@lab>\nContact: <sip:x@lab>"},
		{"bare CR in a header", "<sip:s@lab>", "<sip:s@lab>\rx"},
		{"NUL in a header", "case1", "case\x00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(good, tc.old, tc.new, 1)
			if r, err := parseRequest([]byte(in)); err == nil || in == good {
				t.Errorf("parseRequest(%q) = %+v, want an error", in, r)
			}
		})
	}
}

func TestOffer(t *testing.T) {
	sdp := sipua.SDP("127.0.0.1")
	invite := string(message("INVITE", callee, sdp, 1))
	for _, tc := range []struct {
		name, old, new string
		ok             bool
	}{
		{"plain", "", "", true},
		{"highest port", "audio 4000", "audio 4001", true},
		{"port above", "audio 4000", "audio 4002", false},
		{"port below", "audio 4000", "audio 3999", false},
		{"second relay", "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", true},
		{"other address", "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.2", false},
		{"address of the stream", "a=rtpmap", "c=IN IP4 127.0.0.2\r\na=rtpmap", false},
		{"on hold", "a=rtpmap", "a=inactive\r\na=rtpmap", false},
		{"second stream", "a=rtpmap", "m=video 5000 RTP/AVP 64\r\na=rtpmap", false},
		{"other codec", "PCMU", "PCMA", false},
		{"no payload type 0", "RTP/AVP 0", "RTP/AVP 8", false},
		{"SRTP", "RTP/AVP", "RTP/SAVP", false},
		{"not SDP", "application/sdp", "text/plain", false},
		{"other extension", "sip:9910@lab SIP", "sip:99100@lab SIP", false},
		{"To tag", callee, callee + ";tag=e", false},
		{"To tag after a space", callee, callee + "; tag=e", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(invite, tc.old, tc.new, 1)
			_, body, _ := strings.Cut(in, "\r\n\r\n")
			in = strings.Replace(in, fmt.Sprintf("Content-Length: %d", len(sdp)), fmt.Sprintf("Content-Length: %d", len(body)), 1)
			r, err := parseRequest([]byte(in))
			if err != nil {
				t.Fatal(err)
			}
			if to, err := plain.offer(r); (err == nil) != tc.ok {
				t.Errorf("offer of %q = %v, %v, want ok %v", in, to, err, tc.ok)
			}
		})
	}
}

// FuzzRequest checks that a reply to any request taken is a well-formed
// message with the headers of the request and no other, and that audio goes
// to a relay only.
func FuzzRequest(f *testing.F) {
	invite := message("INVITE", callee, sipua.SDP("127.0.0.1"), 1)
	f.Add(invite)
	f.Add(message("BYE", callee+";tag=e", "", 2))
	f.Add(bytes.Replace(invite, []byte("<sip:s@lab>"), []byte("<sip:s@lab>\nContact: <sip:x@lab>"), 1))
	f.Add(bytes.Replace(invite, []byte("Via:"), []byte("v:"), 1))
	f.Fuzz(func(t *testing.T, in []byte) {
		r, err := parseRequest(in)
		if err != nil {
			return
		}
		out := sipua.Reply(r.Msg, "200 OK", "e", "", "").Bytes()
		if n := strings.Count(strings.ReplaceAll(string(out), "\r\n", ""), "\n"); n != 0 {
			t.Errorf("reply %q has %d bare line feeds", out, n)
		}
		got, err := sipua.Parse(out)
		if err != nil {
			t.Fatalf("reply %q: %v", out, err)
		}
		for _, h := range []string{"via", "record-route", "from", "call-id", "cseq"} {
			if g, w := strings.Join(got.All(h), "|"), strings.Join(r.All(h), "|"); g != w {
				t.Errorf("%s of the reply is %q, want %q", h, g, w)
			}
		}
		if r.method != "INVITE" {
			return
		}
		if to, err := plain.offer(r); err == nil && (!slices.Contains(plain.Relays, to.Addr()) || to.Port() < plain.Low || to.Port() > plain.High) {
			t.Errorf("offer of %q wants the audio at %s", in, to)
		}
	})
}
