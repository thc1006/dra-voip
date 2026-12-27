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

package sipmsg

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const sdpBody = "v=0\r\n" +
	"o=- 1 1 IN IP4 10.77.10.11\r\n" +
	"s=-\r\n" +
	"c=IN IP4 10.77.10.11\r\n" +
	"t=0 0\r\n" +
	"m=audio 20000 RTP/AVP 0\r\n"

func msg(start string, headers []string, body string) []byte {
	var b strings.Builder
	b.WriteString(start + "\r\n")
	for _, h := range headers {
		b.WriteString(h + "\r\n")
	}
	b.WriteString("\r\n" + body)
	return []byte(b.String())
}

func inviteHeaders(cl int) []string {
	return []string{
		"Via: SIP/2.0/UDP 10.77.10.11:5060;branch=z9hG4bK1",
		"From: <sip:ua-a@10.77.10.21>;tag=abc",
		"To: <sip:ua-b@10.77.10.11>",
		"Call-ID: call-1@10.77.10.21",
		"CSeq: 1 INVITE",
		"Contact: <sip:ua-a@10.77.10.21:5060>",
		"Content-Type: application/sdp",
		fmt.Sprintf("Content-Length: %d", cl),
	}
}

func TestParseInvite(t *testing.T) {
	m, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", inviteHeaders(len(sdpBody)), sdpBody))
	if err != nil {
		t.Fatal(err)
	}
	want := Message{
		IsRequest: true, Method: "INVITE", RequestURI: "sip:ua-b@10.77.10.11",
		CallID: "call-1@10.77.10.21", FromUser: "ua-a", FromTag: "abc",
		CSeqNum: 1, CSeqMethod: "INVITE", Via: "SIP/2.0/UDP 10.77.10.11:5060;branch=z9hG4bK1",
		ContentType: "application/sdp", Body: []byte(sdpBody),
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("got  %+v\nwant %+v", m, want)
	}
	if _, err := ParseSDP(m.Body); err != nil {
		t.Errorf("body SDP: %v", err)
	}
}

func TestTopVia(t *testing.T) {
	top, below := "SIP/2.0/UDP 10.77.10.11:5060;branch=z9hG4bK2", "SIP/2.0/UDP 10.77.10.21:5060;branch=z9hG4bK1"
	for _, vias := range [][]string{{"Via: " + top, "Via: " + below}, {"v: " + top + ", " + below}} {
		h := append(vias, inviteHeaders(0)[1:]...)
		if m, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", h, "")); err != nil || m.Via != top {
			t.Errorf("%q: Via %q, %v; want %q", vias, m.Via, err, top)
		}
	}
}

func TestParse200(t *testing.T) {
	h := []string{
		"Via: SIP/2.0/UDP 10.77.10.11:5060;branch=z9hG4bK1",
		"From: <sip:ua-a@10.77.10.21>;tag=abc",
		"To: <sip:ua-b@10.77.10.11>;tag=xyz",
		"Call-ID: call-1@10.77.10.21",
		"CSeq: 1 INVITE",
		"Content-Type: application/sdp",
		fmt.Sprintf("Content-Length: %d", len(sdpBody)),
	}
	m, err := Parse(msg("SIP/2.0 200 OK", h, sdpBody))
	if err != nil {
		t.Fatal(err)
	}
	if m.IsRequest || m.Status != 200 || m.CSeqMethod != "INVITE" || m.CSeqNum != 1 || m.ToTag != "xyz" || m.FromTag != "abc" {
		t.Errorf("got %+v", m)
	}
	if m.Method != "" || m.RequestURI != "" {
		t.Errorf("response has Method %q URI %q", m.Method, m.RequestURI)
	}
}

func TestCompactHeaders(t *testing.T) {
	// To carries a tag in both sets, so a lost "t" mapping shows as an empty ToTag.
	fullHdrs := inviteHeaders(len(sdpBody))
	fullHdrs[2] = "To: <sip:ua-b@10.77.10.11>;tag=xyz"
	full, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", fullHdrs, sdpBody))
	if err != nil {
		t.Fatal(err)
	}
	if full.ToTag != "xyz" || full.FromTag != "abc" {
		t.Fatalf("full headers: ToTag %q FromTag %q", full.ToTag, full.FromTag)
	}
	shortHdrs := []string{
		"v: SIP/2.0/UDP 10.77.10.11:5060;branch=z9hG4bK1",
		"f: <sip:ua-a@10.77.10.21>;tag=abc",
		"t: <sip:ua-b@10.77.10.11>;tag=xyz",
		"i: call-1@10.77.10.21",
		"CSeq: 1 INVITE",
		"m: <sip:ua-a@10.77.10.21:5060>",
		"c: application/sdp",
		fmt.Sprintf("l: %d", len(sdpBody)),
	}
	got, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", shortHdrs, sdpBody))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, full) {
		t.Errorf("compact %+v\nfull    %+v", got, full)
	}
}

func TestHeaderCaseAndFolding(t *testing.T) {
	h := []string{
		"CALL-ID: call-1@10.77.10.21",
		"fRoM: \"Ann <x>\" <sip:ua-a:pw@10.77.10.21;transport=udp>",
		" ;tag=abc",
		"TO: sip:ua-b@10.77.10.11;tag=xyz",
		"cseq: 7   BYE",
		"CONTENT-LENGTH: 0",
	}
	m, err := Parse(msg("BYE sip:ua-b@10.77.10.11 SIP/2.0", h, ""))
	if err != nil {
		t.Fatal(err)
	}
	if m.CallID != "call-1@10.77.10.21" || m.FromUser != "ua-a" || m.FromTag != "abc" || m.ToTag != "xyz" ||
		m.CSeqNum != 7 || m.CSeqMethod != "BYE" || len(m.Body) != 0 {
		t.Errorf("got %+v", m)
	}
}

func TestFoldedLines(t *testing.T) {
	h := []string{
		"Via: SIP/2.0/UDP a;branch=1",
		"Via: SIP/2.0/UDP b",
		" ;branch=2",
		"Call-ID: call-1",
		"CSeq: 1 BYE",
		"From: <sip:ua-a@10.77.10.21>",
		" ;tag=abc",
	}
	m, err := Parse(msg("BYE sip:ua-b@10.77.10.11 SIP/2.0", h, ""))
	if err != nil {
		t.Fatalf("folded line after a repeated header: %v", err)
	}
	// The folded first occurrence is joined with one space.
	if m.FromUser != "ua-a" || m.FromTag != "abc" {
		t.Errorf("From = %q tag %q", m.FromUser, m.FromTag)
	}
	if _, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{" stray", "Call-ID: x", "CSeq: 1 BYE"}, "")); err == nil {
		t.Error("fold before any header: want error")
	}
}

func TestFoldedValueJoined(t *testing.T) {
	h := []string{"Call-ID: call-1", " @host", "CSeq: 1 BYE"}
	m, err := Parse(msg("BYE sip:a@b SIP/2.0", h, ""))
	if err != nil {
		t.Fatal(err)
	}
	if m.CallID != "call-1 @host" {
		t.Errorf("CallID = %q", m.CallID)
	}
}

func TestBadStatus(t *testing.T) {
	for _, l := range []string{"SIP/2.0 +20 OK", "SIP/2.0 -20 OK", "SIP/2.0 099 X", "SIP/2.0 700 X", "SIP/2.0 20 OK", "SIP/2.0 2000 OK"} {
		if _, err := Parse(msg(l, []string{"Call-ID: x", "CSeq: 1 BYE"}, "")); err == nil {
			t.Errorf("%q: want error", l)
		}
	}
	if m, err := Parse(msg("SIP/2.0 699 X", []string{"Call-ID: x", "CSeq: 1 BYE"}, "")); err != nil || m.Status != 699 {
		t.Errorf("699: %+v %v", m, err)
	}
}

func TestContentLengthMismatch(t *testing.T) {
	_, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", inviteHeaders(len(sdpBody)+10), sdpBody))
	if err == nil {
		t.Fatal("want error when Content-Length exceeds the body")
	}
}

// RFC 3261 section 18.3: over UDP, bytes past the Content-Length are
// discarded.
func TestContentLengthShortOfDatagram(t *testing.T) {
	for _, extra := range []string{"\r\n", "junk", sdpBody} {
		m, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", inviteHeaders(len(sdpBody)), sdpBody+extra))
		if err != nil || string(m.Body) != sdpBody {
			t.Errorf("%q after the body: Body %q, %v", extra, m.Body, err)
		}
	}
	m, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: 1 BYE", "l: 0"}, "trailing"))
	if err != nil || len(m.Body) != 0 {
		t.Errorf("Content-Length 0: Body %q, %v", m.Body, err)
	}
}

func TestNoContentLengthTakesRest(t *testing.T) {
	h := inviteHeaders(0)
	h = h[:len(h)-1]
	m, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", h, sdpBody))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.Body, []byte(sdpBody)) {
		t.Errorf("Body = %q", m.Body)
	}
}

func TestParseMalformed(t *testing.T) {
	good := inviteHeaders(0)
	cases := map[string][]byte{
		"empty":           nil,
		"no blank line":   []byte("INVITE sip:a@b SIP/2.0\r\nCall-ID: x\r\n"),
		"bad start line":  msg("HELLO", good, ""),
		"bad status":      msg("SIP/2.0 2x0 OK", good, ""),
		"no call-id":      msg("OPTIONS sip:a@b SIP/2.0", []string{"CSeq: 1 OPTIONS", "Content-Length: 0"}, ""),
		"bad cseq":        msg("OPTIONS sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: one OPTIONS"}, ""),
		"bad length":      msg("OPTIONS sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: 1 OPTIONS", "l: ten"}, ""),
		"header no colon": msg("OPTIONS sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: 1 OPTIONS", "oops"}, ""),
	}
	for name, b := range cases {
		if _, err := Parse(b); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// RFC 3261 section 25.1: CSeq is 1*DIGIT LWS Method, and LWS is spaces and
// tabs once folding is undone.
func TestCSeqWhitespace(t *testing.T) {
	for _, v := range []string{"17 BYE", "17\tBYE", "17 \t BYE", "17\t\tBYE", "17\r\n BYE", "17\r\n\tBYE"} {
		m, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: " + v}, ""))
		if err != nil || m.CSeqNum != 17 || m.CSeqMethod != "BYE" {
			t.Errorf("CSeq %q: got %d %q, %v; want 17 BYE", v, m.CSeqNum, m.CSeqMethod, err)
		}
	}
	// Method is a token: alphanumerics and -.!%*_+`'~.
	if m, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: 17 X-Ext.1!%*_+`'~"}, "")); err != nil || m.CSeqMethod != "X-Ext.1!%*_+`'~" {
		t.Errorf("extension method: got %q, %v", m.CSeqMethod, err)
	}
	for _, v := range []string{"17", "17 ", "17\t", "BYE", "17 BYE x", "17\tBYE\tx", "17 BYE BYE", "17BYE", "+17 BYE",
		"17 BYE;x", "17 BYE,", "17 B\"YE", "17 \u00c4BYE", "17 BYE/"} {
		if m, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: " + v}, "")); err == nil {
			t.Errorf("CSeq %q: got %d %q, want error", v, m.CSeqNum, m.CSeqMethod)
		}
	}
}

func TestSpaceBeforeColon(t *testing.T) {
	h := inviteHeaders(len(sdpBody))
	h[1] = "From : <sip:ua-a@10.77.10.21>;tag=abc"
	h[3] = "Call-ID : call-1@10.77.10.21"
	m, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", h, sdpBody))
	if err != nil {
		t.Fatal(err)
	}
	if m.FromUser != "ua-a" || m.FromTag != "abc" || m.CallID != "call-1@10.77.10.21" {
		t.Errorf("got %+v", m)
	}
}

func TestStatusWithoutReason(t *testing.T) {
	m, err := Parse(msg("SIP/2.0 200", []string{"Call-ID: x", "CSeq: 1 BYE"}, ""))
	if err != nil || m.IsRequest || m.Status != 200 {
		t.Errorf("got %+v, %v", m, err)
	}
}

func TestKeepAlive(t *testing.T) {
	for _, d := range []string{"\r\n\r\n", "\r\n"} {
		if _, err := Parse([]byte(d)); !errors.Is(err, ErrKeepAlive) {
			t.Errorf("%q: got %v, want ErrKeepAlive", d, err)
		}
	}
	// Anything else, empty or whitespace-only included, is an ordinary error.
	for _, d := range []string{"", "\r\n\r\nx", "\r\n\r\n\r\n", "\r\n\r\n\r\n\r\n", "\n", "\r\n ", " \r\n", "\r\n\r\n\x00", "  "} {
		if _, err := Parse([]byte(d)); err == nil || errors.Is(err, ErrKeepAlive) {
			t.Errorf("%q: got %v, want an ordinary error", d, err)
		}
	}
}

// RFC 3261 section 7.3.1: a header may repeat only if its value is a
// comma-separated list. Those Parse reads are not, so a second one, in
// either form and even with the same value, is an error.
func TestRepeatedHeaders(t *testing.T) {
	cl := fmt.Sprintf("%d", len(sdpBody))
	for _, c := range []struct{ line, name string }{
		{"Call-ID: call-2@10.77.10.21", "Call-ID"},
		{"i: call-1@10.77.10.21", "Call-ID"},
		{"CSeq: 1 INVITE", "CSeq"},
		{"From: <sip:ua-c@10.77.10.21>;tag=def", "From"},
		{"f: <sip:ua-a@10.77.10.21>;tag=abc", "From"},
		{"To: <sip:ua-c@10.77.10.11>", "To"},
		{"t: <sip:ua-b@10.77.10.11>", "To"},
		{"Content-Type: application/sdp", "Content-Type"},
		{"c: text/plain", "Content-Type"},
		{"Content-Length: " + cl, "Content-Length"},
		{"l: 0", "Content-Length"},
	} {
		_, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", append(inviteHeaders(len(sdpBody)), c.line), sdpBody))
		if want := "sip: repeated " + c.name + " header"; err == nil || err.Error() != want {
			t.Errorf("%q again: got %v, want %q", c.line, err, want)
		}
	}
	if _, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"i: x", "CSeq: 1 BYE", "Call-ID: x"}, "")); err == nil {
		t.Error("i then Call-ID: want error")
	}
	// Via and Contact are lists.
	h := append(inviteHeaders(len(sdpBody)), "Via: SIP/2.0/UDP 10.77.10.12:5060;branch=z9hG4bK2", "m: <sip:ua-a@10.77.10.12:5060>")
	if _, err := Parse(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", h, sdpBody)); err != nil {
		t.Errorf("Via and Contact again: %v", err)
	}
}

// RFC 3261 section 25.1: EQUAL and SEMI are SWS "=" SWS and SWS ";" SWS.
func TestTagWhitespace(t *testing.T) {
	for _, v := range []string{"tag=abc", "tag =abc", "tag= abc", "tag = abc", "tag\t=\tabc", "TAG = abc", "tag=abc ;x=y", "tag=abc\t;x=y"} {
		for _, from := range []string{"<sip:ua-a@10.77.10.21> ;" + v, "<sip:ua-a@10.77.10.21>; " + v, "sip:ua-a@10.77.10.21 ; " + v} {
			m, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: 1 BYE", "From: " + from, "To: " + from}, ""))
			if err != nil || m.FromTag != "abc" || m.ToTag != "abc" || m.FromUser != "ua-a" {
				t.Errorf("%q: FromTag %q, ToTag %q, FromUser %q, %v", from, m.FromTag, m.ToTag, m.FromUser, err)
			}
		}
	}
}

// RFC 3261 section 25.1: a generic-param value may be a quoted-string, in
// which ';' and an escaped '"' do not end it. The first tag is the tag.
func TestTagQuotedParams(t *testing.T) {
	for _, c := range []struct{ from, tag string }{
		{`<sip:ua-a@10.77.10.21>;tag=good;x="y; tag = evil"`, "good"},
		{`<sip:ua-a@10.77.10.21>;tag=good;x="y;tag=evil"`, "good"},
		{`sip:ua-a@10.77.10.21;tag=good;x="y;tag=evil"`, "good"},
		{`<sip:ua-a@10.77.10.21>;x="y; tag = evil";tag=good`, "good"},
		{`<sip:ua-a@10.77.10.21>;x="a\";tag=evil";tag=good`, "good"},
		{`"tag=x;tag=y" <sip:ua-a@10.77.10.21>;tag=good`, "good"},
		{`<sip:ua-a@10.77.10.21;tag=u;tag=v>;tag=good`, "good"},
		{`<sip:ua-a@10.77.10.21>;x="y;tag=u";y="tag=v";tag=good`, "good"},
	} {
		m, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: 1 BYE", "From: " + c.from}, ""))
		if err != nil || m.FromTag != c.tag || m.FromUser != "ua-a" {
			t.Errorf("%s: FromTag %q, FromUser %q, %v; want %q", c.from, m.FromTag, m.FromUser, err, c.tag)
		}
	}
}

// RFC 3261 section 7.3.1: a parameter name MUST NOT appear more than once in
// a header field value, and parameter names are case-insensitive.
func TestTagRepeated(t *testing.T) {
	for _, v := range []string{
		"<sip:ua-a@10.77.10.21>;tag=first;tag=second",
		"<sip:ua-a@10.77.10.21>;tag=first;TAG=second",
		"<sip:ua-a@10.77.10.21>;Tag=same;tag=same",
		"<sip:ua-a@10.77.10.21>;tag=first;x=y;tag = second",
		"sip:ua-a@10.77.10.21;tag=first;tag=second",
	} {
		for _, h := range []string{"From", "To"} {
			lines := []string{"Call-ID: x", "CSeq: 1 BYE", h + ": " + v}
			if _, err := Parse(msg("BYE sip:a@b SIP/2.0", lines, "")); err == nil {
				t.Errorf("%s: %s: want error", h, v)
			}
		}
	}
}

// RFC 3261 section 8.1.1.5: the CSeq number is below 2**31.
func TestCSeqRange(t *testing.T) {
	for _, c := range []struct {
		v  string
		ok bool
	}{
		{"0 BYE", true},
		{"2147483647 BYE", true},
		{"2147483647\tBYE", true},
		{"2147483648 BYE", false},
		{"4294967295 BYE", false},
		{"4294967296 BYE", false},
	} {
		m, err := Parse(msg("BYE sip:a@b SIP/2.0", []string{"Call-ID: x", "CSeq: " + c.v}, ""))
		if (err == nil) != c.ok {
			t.Errorf("CSeq %q: got %d, %v; want ok %v", c.v, m.CSeqNum, err, c.ok)
		}
	}
}

// FuzzParse checks that a message Parse accepts has a Call-ID, a CSeq
// number below 2**31 and a body taken from the datagram.
func FuzzParse(f *testing.F) {
	f.Add(msg("INVITE sip:ua-b@10.77.10.11 SIP/2.0", inviteHeaders(len(sdpBody)), sdpBody))
	f.Add(msg("SIP/2.0 180 Ringing", []string{"v: SIP/2.0/UDP 10.77.10.11;branch=z9hG4bK1",
		"f: <sip:ua-a@10.77.10.21>;tag=abc", "t: <sip:ua-b@10.77.10.11>;tag=xyz", "i: call-1", "CSeq: 1\tINVITE", "l: 0"}, ""))
	f.Add([]byte("\r\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Parse(b)
		if err != nil {
			return
		}
		if m.CallID == "" || m.CSeqNum >= 1<<31 || !bytes.Contains(b, m.Body) {
			t.Errorf("%q: parsed as %+v", b, m)
		}
	})
}
