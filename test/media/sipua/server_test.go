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
	"slices"
	"strings"
	"testing"
	"time"
)

// finalCopies ticks s every 10 ms for 40 s from t0 and returns when the
// final response went out again and when Timer H fired.
func finalCopies(s *serverTxn, ackAt time.Duration, ack Msg) (at []time.Duration, end time.Duration) {
	for d := time.Duration(0); d < 40*time.Second; d += 10 * time.Millisecond {
		if d == ackAt {
			s.take(ack)
		}
		resend, timedOut := s.tick(t0.Add(d))
		if resend {
			at = append(at, d)
		}
		if timedOut {
			return at, d
		}
	}
	return at, 0
}

func TestServer2xxUntilAck(t *testing.T) {
	inv := request(t, dialogInvite)
	ack := request(t, "ACK sip:b@10.77.0.22:5060 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.10;branch=z9hG4bKother\r\n"+
		"Call-ID: c1\r\nCSeq: 7 ACK\r\n\r\n")
	s := &serverTxn{req: inv, t1: t1}
	s.respond(Reply(inv, "180 Ringing", "2", "", ""), t0)
	if ok, resend := s.take(inv); !ok || !resend {
		t.Errorf("a copy of the INVITE after the 180: taken %v, answered again %v; want both", ok, resend)
	}
	if at, end := finalCopies(s, -1, ack); at != nil || end != 0 {
		t.Errorf("a 180 went again at %v, Timer H at %v; want neither", at, end)
	}
	if ok, _ := s.take(ack); ok {
		t.Error("an ACK before the final response was taken")
	}
	s.respond(Reply(inv, "200 OK", "2", "<sip:b@10.77.0.22:5060>", "v=0\r\n"), t0)
	for _, other := range []string{strings.Replace(string(ack.Bytes()), "CSeq: 7 ACK", "CSeq: 8 ACK", 1),
		strings.Replace(string(ack.Bytes()), "Call-ID: c1", "Call-ID: c2", 1)} {
		if ok, _ := s.take(request(t, other)); ok || s.acked {
			t.Errorf("an ACK of another transaction was taken:\n%s", other)
		}
	}
	if at, end := finalCopies(s, 5*time.Second, ack); !slices.Equal(at, seconds(0.5, 1.5, 3.5)) || end != 0 || !s.acked {
		t.Errorf("200 copies at %v, Timer H at %v, acked %v; want 0.5s, 1.5s and 3.5s, then the ACK at 5s", at, end, s.acked)
	}
	s = &serverTxn{req: inv, t1: t1}
	s.respond(Reply(inv, "200 OK", "2", "", ""), t0)
	if at, end := finalCopies(s, -1, ack); !slices.Equal(at, seconds(0.5, 1.5, 3.5, 7.5, 11.5, 15.5, 19.5, 23.5, 27.5, 31.5)) || end != 32*time.Second {
		t.Errorf("200 without an ACK: copies at %v, Timer H at %v", at, end)
	}
}
