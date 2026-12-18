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
	"testing"
	"time"
)

const t1 = 500 * time.Millisecond

var t0 = time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

func request(t *testing.T, s string) Msg {
	t.Helper()
	m, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// copies ticks c every 10 ms for 40 s and returns when the request went out
// again and when it timed out.
func copies(c *clientTxn) (at []time.Duration, end time.Duration) {
	for d := time.Duration(0); d < 40*time.Second; d += 10 * time.Millisecond {
		resend, timedOut := c.tick(t0.Add(d))
		if resend {
			at = append(at, d)
		}
		if timedOut {
			return at, d
		}
	}
	return at, 0
}

func seconds(s ...float64) []time.Duration {
	var d []time.Duration
	for _, x := range s {
		d = append(d, time.Duration(x*float64(time.Second)))
	}
	return d
}

func TestInviteTimerA(t *testing.T) {
	inv := request(t, "INVITE sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKa\r\n"+
		"Route: <sip:10.77.0.10;lr>\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\nContact: <sip:a@10.77.0.21>\r\n\r\n")
	at, end := copies(newClientTxn(inv, t1, t0))
	if want := seconds(0.5, 1.5, 3.5, 7.5, 15.5, 31.5); !slices.Equal(at, want) || end != 32*time.Second {
		t.Errorf("INVITE copies at %v, timeout at %v; want %v and 32s", at, end, want)
	}
	c := newClientTxn(inv, t1, t0)
	for _, other := range []string{"SIP/2.0 180 Ringing\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKb\r\nCSeq: 1 INVITE\r\n\r\n",
		"SIP/2.0 200 OK\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKa\r\nCSeq: 1 CANCEL\r\n\r\n"} {
		if ok, _ := c.take(request(t, other)); ok {
			t.Errorf("take(%q) = true, want false", other)
		}
	}
	ok, _ := c.take(request(t, "SIP/2.0 180 Ringing\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKa\r\nCSeq: 1 INVITE\r\n\r\n"))
	if at, end := copies(c); !ok || at != nil || end != 0 {
		t.Errorf("after a 180: taken %v, copies at %v, timeout at %v; want neither", ok, at, end)
	}
	ok, ack := c.take(request(t, "SIP/2.0 486 Busy Here\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKa\r\n"+
		"From: <sip:a@x>;tag=1\r\nTo: <sip:b@x>;tag=2\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\n\r\n"))
	want := "ACK sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKa\r\nRoute: <sip:10.77.0.10;lr>\r\n" +
		"From: <sip:a@x>;tag=1\r\nTo: <sip:b@x>;tag=2\r\nCall-ID: c1\r\nCSeq: 1 ACK\r\nContent-Length: 0\r\n\r\n"
	if !ok || string(ack.Bytes()) != want || c.final.Start != "SIP/2.0 486 Busy Here" {
		t.Errorf("486: taken %v, final %q, ACK\n%q, want\n%q", ok, c.final.Start, ack.Bytes(), want)
	}
}

func TestNonInviteTimerE(t *testing.T) {
	bye := request(t, "BYE sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKc\r\nCSeq: 2 BYE\r\n\r\n")
	at, end := copies(newClientTxn(bye, t1, t0))
	if want := seconds(0.5, 1.5, 3.5, 7.5, 11.5, 15.5, 19.5, 23.5, 27.5, 31.5); !slices.Equal(at, want) || end != 32*time.Second {
		t.Errorf("BYE copies at %v, timeout at %v; want %v and 32s", at, end, want)
	}
	c := newClientTxn(bye, t1, t0)
	c.take(request(t, "SIP/2.0 100 Trying\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKc\r\nCSeq: 2 BYE\r\n\r\n"))
	if at, _ := copies(c); !slices.Equal(at[:3], seconds(0.5, 4.5, 8.5)) {
		t.Errorf("BYE copies after a 100 at %v, want every T2 from 0.5s", at)
	}
}

func TestInviteFinal(t *testing.T) {
	inv := request(t, "INVITE sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKa\r\nFrom: <sip:a@x>;tag=1\r\n"+
		"To: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\n\r\n")
	final := func(status string) Msg {
		return request(t, "SIP/2.0 "+status+"\r\nVia: SIP/2.0/UDP 10.77.0.21;branch=z9hG4bKa\r\nTo: <sip:b@x>;tag=2\r\nCSeq: 1 INVITE\r\n\r\n")
	}
	// A final response with no 1xx before it stops Timers A and B.
	c := newClientTxn(inv, t1, t0)
	if ok, ack := c.take(final("486 Busy Here")); !ok || ack.Start == "" {
		t.Fatalf("486: taken %v, ACK %q", ok, ack.Start)
	}
	if at, end := copies(c); at != nil || end != 0 {
		t.Errorf("after a 486 with no 1xx: copies at %v, timeout at %v; want neither", at, end)
	}
	c = newClientTxn(inv, t1, t0)
	if ok, ack := c.take(final("200 OK")); !ok || ack.Start != "" {
		t.Errorf("200: taken %v, ACK %q; want no ACK of the transaction, as the dialog sends it", ok, ack.Start)
	}
	if _, ack := c.take(final("500 Server Internal Error")); c.final.Start != "SIP/2.0 200 OK" || ack.Start == "" {
		t.Errorf("a 500 after the 200: final %q, ACK %q; want the 200 kept and the 500 acknowledged", c.final.Start, ack.Start)
	}
}
