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
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// logged is a SIP message as pjsua logs it, sent (TX) or got (RX), with
// an SDP body of audio at ip and port when ip is not empty.
func logged(dir, start, callID, cseq, ip string, port int) string {
	var body string
	if ip != "" {
		body = fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %[1]s\r\ns=-\r\nc=IN IP4 %[1]s\r\nt=0 0\r\nm=audio %[2]d RTP/AVP 0\r\n", ip, port)
	}
	return fmt.Sprintf("12:00:01.000 %22s  %s 400 bytes msg:\n", "pjsua_core.c", dir) +
		fmt.Sprintf("%s\r\nCall-ID: %s\r\nCSeq: %s\r\nFrom: <sip:ua-a@10.89.0.221>;tag=f\r\nTo: <sip:ua-b@10.89.0.222>\r\n"+
			"Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s\n--end msg--\n", start, callID, cseq, len(body), body)
}

func TestReadSides(t *testing.T) {
	invite := "INVITE sip:ua-b@10.89.0.222 SIP/2.0"
	caller := logged("RX", "OPTIONS sip:ua-a@10.89.0.221 SIP/2.0", "c0", "1 OPTIONS", "", 0) +
		logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000) +
		logged("RX", "SIP/2.0 200 OK", "c0", "1 OPTIONS", "10.89.0.9", 9) +
		logged("RX", "SIP/2.0 200 OK", "c9", "2 INVITE", "10.89.0.9", 9) +
		logged("RX", "SIP/2.0 200 OK", "c1", "3 PRACK", "", 0) +
		logged("RX", "SIP/2.0 200 OK", "c1", "2 INVITE", "10.89.0.3", 1100)
	callee := logged("RX", invite, "c9", "1 INVITE", "10.89.0.9", 9) +
		logged("RX", invite, "c1", "5 INVITE", "10.89.0.3", 1102)
	s, err := ReadSides(strings.NewReader(caller), strings.NewReader(callee))
	if err != nil {
		t.Fatal(err)
	}
	if s.CallID != "c1" || s.Caller.Audio == nil || s.Caller.Audio.Port != 1100 || s.Callee.Audio == nil || s.Callee.Audio.Port != 1102 {
		t.Errorf("sides %+v, want Call-ID c1, caller port 1100 and callee port 1102", s)
	}

	// One side's SDP is read without the other's.
	s, err = ReadSides(strings.NewReader(logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000)), strings.NewReader(callee))
	if err == nil || s.Callee.Audio == nil || s.Callee.Audio.Port != 1102 {
		t.Errorf("sides without the 200 %+v, %v, want an error and callee port 1102", s, err)
	}

	// Without the caller's INVITE the callee's names the call.
	s, err = ReadSides(strings.NewReader(""), strings.NewReader(logged("RX", invite, "c1", "5 INVITE", "10.89.0.3", 1102)))
	if err == nil || s.CallID != "c1" || s.Callee.Audio == nil || s.Callee.Audio.Port != 1102 {
		t.Errorf("sides without the caller's log %+v, %v, want an error, Call-ID c1 and callee port 1102", s, err)
	}

	// A log cut inside a line's prefix keeps the messages before it.
	s, err = ReadSides(strings.NewReader(caller+"12:00:09.000 "), strings.NewReader(callee+"12:00:09.000 "))
	if err == nil || s.Caller.Audio == nil || s.Caller.Audio.Port != 1100 || s.Callee.Audio == nil || s.Callee.Audio.Port != 1102 {
		t.Errorf("sides of cut logs %+v, %v, want an error and ports 1100 and 1102", s, err)
	}

	for _, tc := range []struct {
		name, caller, callee, want string
	}{
		{name: "no INVITE", caller: logged("RX", invite, "c1", "2 INVITE", "10.89.0.3", 1100), callee: callee, want: "caller sent no INVITE"},
		{name: "no 200", caller: logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000), callee: callee, want: "caller got no 200"},
		{name: "callee", caller: caller, callee: logged("RX", invite, "c9", "1 INVITE", "10.89.0.9", 9), want: "callee got no INVITE of the call"},
		{name: "bad log", caller: caller, callee: "no time\n", want: "callee: line 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadSides(strings.NewReader(tc.caller), strings.NewReader(tc.callee))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadSides() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSentAt(t *testing.T) {
	log := []byte(logged("RX", "INVITE sip:ua-a@10.89.0.221 SIP/2.0", "c0", "1 INVITE", "10.89.0.9", 9) +
		sipAt("12:00:02", logged("TX", "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "2 INVITE", "10.89.0.221", 4000)) +
		sipAt("12:00:03", logged("TX", "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "3 INVITE", "10.89.0.221", 4000)))
	// The day comes from the reference, also for a log read on another day.
	ref := time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC)
	if got, err := SentAt(log, ref, "INVITE"); err != nil || !got.Equal(time.Date(2026, 12, 17, 12, 0, 2, 0, time.UTC)) {
		t.Errorf("SentAt(INVITE) = %v, %v; want 2026-12-17 12:00:02", got, err)
	}
	if _, err := SentAt(log, ref, "BYE"); err == nil || err.Error() != "no BYE sent" {
		t.Errorf("SentAt(BYE) = %v, want no BYE sent", err)
	}
	if got, err := GotAt(log, ref, "INVITE"); err != nil || !got.Equal(time.Date(2026, 12, 17, 12, 0, 1, 0, time.UTC)) {
		t.Errorf("GotAt(INVITE) = %v, %v; want 2026-12-17 12:00:01", got, err)
	}
	if _, err := GotAt(log, ref, "BYE"); err == nil || err.Error() != "no BYE got" {
		t.Errorf("GotAt(BYE) = %v, want no BYE got", err)
	}
	if HasBYE(log, ref, "c1") {
		t.Error("HasBYE found one in a log without")
	}
	// sipAt's lines are at whole seconds.
	if got := UpUntil(log, ref, "c1"); !got.Equal(time.Date(2026, 12, 17, 12, 0, 2, 0, time.UTC)) {
		t.Errorf("UpUntil() = %v, want 1 s before the log's last line", got)
	}
	bye := sipAt("12:00:30", logged("RX", "BYE sip:ua-a@10.89.0.221 SIP/2.0", "c1", "4 BYE", "", 0))
	whole := append(slices.Clone(log), bye...)
	if got := Before(whole, ref, time.Date(2026, 12, 17, 12, 0, 30, 0, time.UTC)); string(got) != string(log) {
		t.Errorf("Before() the BYE = %q, want %q", got, log)
	}
	if got := Before(whole, ref, time.Date(2026, 12, 17, 12, 0, 31, 0, time.UTC)); string(got) != string(whole) {
		t.Errorf("Before() a time after the log's last line = %q, want all of it", got)
	}
	log = append(log, bye+sipAt("12:00:40", logged("TX", "BYE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "5 BYE", "", 0))...)
	if got := UpUntil(log, ref, "c1"); !got.Equal(time.Date(2026, 12, 17, 12, 0, 29, 0, time.UTC)) {
		t.Errorf("UpUntil() = %v, want 1 s before the first BYE", got)
	}
	log = []byte(logged("RX", "BYE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "4 BYE", "", 0))
	if !HasBYE(log, ref, "c1") || HasBYE(log, ref, "c2") {
		t.Error("HasBYE did not find c1's BYE alone")
	}
}

func TestDropped(t *testing.T) {
	bye := func(sec int, dir, callID string) string {
		return sipAt(fmt.Sprintf("12:00:%d", sec), logged(dir, "BYE sip:ua-a@10.89.0.221 SIP/2.0", callID, "3 BYE", "", 0))
	}
	line := fmt.Sprintf("12:00:50.000 %22s  call ended\n", "pjsua_core.c")
	const callerGot, calleeGot = "the caller got a BYE at 12:00:30.000 that neither UA had sent", "the callee got a BYE at 12:00:30.000 that neither UA had sent"
	for _, tc := range []struct{ name, caller, callee, want string }{
		{"both got one", bye(30, "RX", "c1") + line, bye(30, "RX", "c1") + line, callerGot},
		{"the caller got one", bye(30, "RX", "c1") + line, line, callerGot},
		{"the callee got one", line, bye(30, "RX", "c1") + line, calleeGot},
		{"the caller got one and sent one later", bye(30, "RX", "c1") + bye(40, "TX", "c1") + line, line, callerGot},
		{"the callee got one and the caller sent one later", bye(40, "TX", "c1") + line, bye(30, "RX", "c1") + line, calleeGot},
		{"the caller sent it, by a later clock", bye(31, "TX", "c1") + line, bye(30, "RX", "c1") + line, ""},
		{"the callee sent it, by a later clock", bye(30, "RX", "c1") + line, bye(31, "TX", "c1") + line, ""},
		{"the callee's log ends within the margin", bye(49, "RX", "c1") + line, line, ""},
		{"the caller sent it", bye(30, "TX", "c1") + line, bye(30, "RX", "c1") + line, ""},
		{"the callee sent it", bye(30, "RX", "c1") + line, bye(30, "TX", "c1") + line, ""},
		{"the caller sent one and got one", bye(30, "TX", "c1") + bye(31, "RX", "c1") + line, line, ""},
		{"the callee sent one of another call", bye(30, "RX", "c1") + line, bye(30, "TX", "c0") + line, callerGot},
		{"a BYE of another call", bye(30, "RX", "c0") + line, line, ""},
		{"the callee's log ends before it", bye(30, "RX", "c1") + line, "", ""},
		{"the caller's log ends before it", "", bye(30, "RX", "c1") + line, ""},
		{"no BYE", line, line, ""},
	} {
		caller := logged("TX", "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "2 INVITE", "10.89.0.221", 4000) + tc.caller
		callee := logged("RX", "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "c1", "2 INVITE", "10.89.0.3", 1100) + tc.callee
		err := Dropped([]byte(caller), []byte(callee), time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC))
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || err.Error() != tc.want) {
			t.Errorf("%s: Dropped() = %v, want %q", tc.name, err, tc.want)
		}
	}
	if err := Dropped(nil, nil, time.Now()); err != nil {
		t.Errorf("Dropped() of no logs = %v", err)
	}
}

func TestRefused(t *testing.T) {
	for _, tc := range []struct {
		name, log, want string
	}{
		{"refused", logged("RX", "SIP/2.0 100 Trying", "c1", "1 INVITE", "", 0) + logged("RX", "SIP/2.0 503 Service Unavailable", "c1", "1 INVITE", "", 0), "INVITE refused with 503"},
		{"refused by the callee", logged("TX", "SIP/2.0 300 Multiple Choices", "c1", "1 INVITE", "", 0), "INVITE refused with 300"},
		{"answered", logged("RX", "SIP/2.0 200 OK", "c1", "1 INVITE", "10.89.0.3", 1100), ""},
		{"another request refused", logged("RX", "SIP/2.0 481 Call Does Not Exist", "c1", "2 BYE", "", 0), ""},
		{"no log", "", ""},
		{"bad log", "no time\n", ""},
		{"refused before a bad line", logged("RX", "SIP/2.0 503 Service Unavailable", "c1", "1 INVITE", "", 0) + "12:00:09.000 ", "INVITE refused with 503"},
	} {
		err := Refused([]byte(tc.log))
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || err.Error() != tc.want) {
			t.Errorf("%s: Refused() = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// sipAt is message of logged at hh:mm:ss.
func sipAt(hms, message string) string {
	return strings.Replace(message, "12:00:01.000", hms+".000", 1)
}

func TestInBlock(t *testing.T) {
	b := v1alpha1.BlockEntry{Name: "b0", AdvertisedIP: "10.89.0.3", MediaFirst: 1024, MediaLast: 1279}
	sdp := func(ip string, port uint16) sipmsg.SDP {
		return sipmsg.SDP{ConnAddr: netip.MustParseAddr(ip), Audio: &sipmsg.Media{Port: port}}
	}
	for _, tc := range []struct {
		name string
		sdp  sipmsg.SDP
		want string // in the error; "" for none
	}{
		{name: "first port", sdp: sdp("10.89.0.3", 1024)},
		{name: "last port", sdp: sdp("10.89.0.3", 1279)},
		{name: "below", sdp: sdp("10.89.0.3", 1023), want: "ua-a got audio at 10.89.0.3 port 1023, not in block b0"},
		{name: "above", sdp: sdp("10.89.0.3", 1280), want: "port 1280, not in block b0"},
		{name: "other address", sdp: sdp("10.89.0.4", 1100), want: "at 10.89.0.4 port 1100"},
		{name: "no audio", sdp: sipmsg.SDP{ConnAddr: netip.MustParseAddr("10.89.0.3")}, want: "ua-a got no audio stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := InBlock("ua-a", tc.sdp, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("InBlock() = %v, want %q", err, tc.want)
			}
		})
	}
}
