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

package sipua

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

func TestAnswerCall(t *testing.T) {
	sip, rtpB := listen(t), listen(t)
	callee := Call{User: "ua-b", Play: playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 60}}
	out := t.TempDir()
	done := make(chan error, 1)
	go func() { done <- callee.run(t.Context(), sip, rtpB, out) }()

	a, media := UA{listen(t), io.Discard}, listen(t)
	b := sip.LocalAddr().(*net.UDPAddr)
	ip := "127.0.0.1"
	sdp := sdpSession{ip: ip, id: "1"}
	offer := func(dir string) string {
		s, _ := sdp.next(sdpMedia{"audio", media.LocalAddr().(*net.UDPAddr).Port, []int{0}, dir})
		return s
	}
	inv := firstInvite{user: "ua-a", addr: a.Conn.LocalAddr().(*net.UDPAddr).AddrPort(), to: "sip:ua-b@" + ip, proxy: b.AddrPort(),
		callID: "c1", tag: "1", branch: "z9hG4bKi", cseq: 1, sdp: offer("sendrecv")}.msg()
	// exchange sends req and returns its responses up to the final one.
	exchange := func(req Msg) []Msg {
		t.Helper()
		if err := a.Send(req, b); err != nil {
			t.Fatal(err)
		}
		var got []Msg
		for len(got) == 0 || strings.HasPrefix(got[len(got)-1].Start, "SIP/2.0 1") {
			m, _, err := a.Recv(30*time.Second, func(m Msg) bool { return strings.HasPrefix(m.Start, "SIP/2.0 ") && cseqMethod(m) == cseqMethod(req) })
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, m)
		}
		return got
	}
	buf := make([]byte, 2048)
	packet := func() rtp.Header {
		t.Helper()
		_ = media.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := media.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		h, _, _ := rtp.Parse(buf[:n])
		return h
	}

	got := exchange(inv)
	contact := "<sip:ua-b@" + b.String() + ">"
	if len(got) != 2 || got[0].Start != "SIP/2.0 180 Ringing" || got[1].Start != "SIP/2.0 200 OK" || got[1].Get("to") != got[0].Get("to") ||
		!strings.Contains(got[1].Get("to"), ";tag=") || got[1].Get("contact") != contact {
		t.Fatalf("INVITE answered %+v, want 180 and 200 with one To tag and Contact %s", got, contact)
	}
	if s, err := sipmsg.ParseSDP([]byte(got[1].Body)); err != nil || s.Audio == nil || s.Audio.Dir != "sendrecv" || int(s.Audio.Port) != rtpB.LocalAddr().(*net.UDPAddr).Port {
		t.Errorf("answer %+v, %v; want sendrecv at the callee's RTP port", s, err)
	}
	d := uacDialog(inv, got[1])
	if err := a.Send(d.ack(1, "z9hG4bKa"), b); err != nil {
		t.Fatal(err)
	}
	// After the ACK the 200 goes again only for a copy of the INVITE.
	if again := exchange(inv); string(again[len(again)-1].Bytes()) != string(got[1].Bytes()) {
		t.Errorf("a copy of the INVITE answered %q, want the same 200", again[len(again)-1].Bytes())
	}
	packet() // the callee's media
	// Another call's INVITE and BYE, which the callee leaves unanswered.
	for _, m := range []string{"INVITE", "BYE"} {
		other := d.request(m, "z9hG4bKo"+m)
		other.Hdrs = append(slices.DeleteFunc(other.Hdrs, func(h [2]string) bool { return h[0] == "call-id" || h[0] == "cseq" }),
			[2]string{"call-id", "c2"}, [2]string{"cseq", "7 " + m})
		if err := a.Send(other, b); err != nil {
			t.Fatal(err)
		}
	}

	if got := exchange(d.request("BYE", "z9hG4bKe")); got[0].Start != "SIP/2.0 200 OK" {
		t.Errorf("BYE answered %q, want 200", got[0].Start)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the callee still runs 30 s after the BYE")
	}
	if _, err := os.Stat(filepath.Join(out, "recv.wav")); err != nil {
		t.Error(err)
	}
	if log, err := os.ReadFile(filepath.Join(out, "sip.log")); err != nil || strings.Contains(string(log), "send SIP/2.0 200 OK (7 ") {
		t.Errorf("sip.log, %v:\n%s\nwant no answer to call c2", err, log)
	}
}
