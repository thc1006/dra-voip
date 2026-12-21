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
	"strings"
	"testing"
	"time"
)

func TestCancelGets487(t *testing.T) {
	inv := request(t, dialogInvite)
	cancelMsg := request(t, "CANCEL sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.10;branch=z9hG4bKp\r\n"+
		"From: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 7 CANCEL\r\n\r\n")
	s := &serverTxn{req: inv, t1: t1}
	s.respond(Reply(inv, "180 Ringing", "2", "", ""), t0)
	other := request(t, strings.Replace(string(cancelMsg.Bytes()), "z9hG4bKp", "z9hG4bKq", 1))
	if ok, _, _ := s.cancel(other, "2", t0); ok {
		t.Error("a CANCEL on another branch was taken")
	}
	if ok, _, _ := s.cancel(inv, "2", t0); ok {
		t.Error("a copy of the INVITE was taken as its CANCEL")
	}
	ok, toCancel, toInvite := s.cancel(cancelMsg, "2", t0)
	if !ok || toCancel.Start != "SIP/2.0 200 OK" || toCancel.Get("cseq") != "7 CANCEL" || toCancel.Get("to") != "<sip:b@x>;tag=2" {
		t.Errorf("CANCEL taken %v, answered %+v; want 200 with CSeq 7 CANCEL and the To tag", ok, toCancel)
	}
	if toInvite.Start != "SIP/2.0 487 Request Terminated" || toInvite.Get("cseq") != "7 INVITE" || toInvite.Get("to") != "<sip:b@x>;tag=2" {
		t.Errorf("INVITE answered %+v, want 487 with CSeq 7 INVITE", toInvite)
	}
	if resend, _ := s.tick(t0.Add(t1)); !resend {
		t.Error("the 487 did not go again before its ACK")
	}
	s = &serverTxn{req: inv, t1: t1}
	s.respond(Reply(inv, "200 OK", "2", "", ""), t0)
	if ok, toCancel, toInvite := s.cancel(cancelMsg, "2", t0.Add(time.Second)); !ok || toCancel.Start != "SIP/2.0 200 OK" || toInvite.Start != "" {
		t.Errorf("CANCEL after the 200: taken %v, answered %q, INVITE answered %q; want only the 200 to the CANCEL", ok, toCancel.Start, toInvite.Start)
	}
	if ok, _, _ := s.cancel(cancelMsg, "2", t0.Add(64*t1)); ok {
		t.Error("a CANCEL 64*T1 after the 200 was taken")
	}
}

func TestRefuseReinvite(t *testing.T) {
	re := request(t, "INVITE sip:b@10.77.0.22:5060 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.10;branch=z9hG4bKr\r\n"+
		"Record-Route: <sip:10.77.0.10;lr>\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>;tag=2\r\nCall-ID: c1\r\nCSeq: 8 INVITE\r\n\r\nv=0\r\n")
	for code, want := range map[int]string{488: "SIP/2.0 488 Not Acceptable Here", 491: "SIP/2.0 491 Request Pending"} {
		m, err := refusal(re, code, "3")
		if err != nil || m.Start != want || m.Get("to") != "<sip:b@x>;tag=2" || m.Get("contact") != "" || m.Get("record-route") != "" || m.Body != "" {
			t.Errorf("refusal %d = %+v, %v; want %q with the dialog's To tag and nothing else", code, m, err, want)
		}
	}
	if _, err := refusal(re, 499, "3"); err == nil {
		t.Error("refusal 499 has a reason phrase")
	}
}

func TestHeldReply(t *testing.T) {
	inv := request(t, dialogInvite)
	ok200 := Reply(inv, "200 OK", "2", "<sip:b@10.77.0.22:5060>", "v=0\r\n")
	s := &serverTxn{req: inv, t1: t1}
	if got := s.release(t0); got.Start != "" {
		t.Errorf("release with nothing held = %q, want nothing", got.Start)
	}
	s.held = ok200
	if ok, resend := s.take(inv); !ok || resend {
		t.Errorf("a copy of the INVITE while the reply is held: taken %v, answered %v; want taken, nothing sent", ok, resend)
	}
	if got := s.release(t0.Add(time.Second)); got.Start != "SIP/2.0 200 OK" {
		t.Errorf("release = %q, want the held 200", got.Start)
	}
	if resend, _ := s.tick(t0.Add(time.Second + t1)); !resend {
		t.Error("the released 200 did not go again before its ACK")
	}
	s = &serverTxn{req: inv, t1: t1, held: ok200}
	cancelMsg := request(t, "CANCEL sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.10;branch=z9hG4bKp\r\n"+
		"From: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 7 CANCEL\r\n\r\n")
	if _, _, toInvite := s.cancel(cancelMsg, "2", t0); toInvite.Start != "SIP/2.0 487 Request Terminated" {
		t.Errorf("CANCEL of a held INVITE answered it with %q, want 487", toInvite.Start)
	}
	if got := s.release(t0.Add(time.Second)); got.Start != "" {
		t.Errorf("release after the 487 = %q, want nothing", got.Start)
	}
}
