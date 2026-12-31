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

import "testing"

const dialogInvite = "INVITE sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.10;branch=z9hG4bKp\r\n" +
	"Via: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bKa\r\nRecord-Route: <sip:p2;lr>, <sip:p1;lr>\r\nFrom: <sip:a@x>;tag=1\r\n" +
	"To: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 7 INVITE\r\nContact: <sip:a@10.77.0.21:5060>\r\n\r\n"

func TestDialogRoute(t *testing.T) {
	inv := request(t, dialogInvite)
	// The caller's own INVITE has only its Via; the 200 carries the Record-Route back.
	own := request(t, "INVITE sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;rport;branch=z9hG4bKa\r\n"+
		"From: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 7 INVITE\r\nContact: <sip:a@10.77.0.21:5060>\r\n\r\n")
	ok := request(t, "SIP/2.0 200 OK\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bKa\r\nRecord-Route: <sip:p2;lr>\r\n"+
		"Record-Route: <sip:p1;lr>\r\nTo: <sip:b@x>;tag=2\r\nCSeq: 7 INVITE\r\nContact: <sip:b@10.77.0.22:5060>;expires=60\r\n\r\n")
	for _, tc := range []struct {
		name string
		d    *dialog
		want string
	}{
		{"caller", uacDialog(own, ok), "BYE sip:b@10.77.0.22:5060 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;rport;branch=z9hG4bKn\r\n" +
			"Max-Forwards: 70\r\nRoute: <sip:p1;lr>\r\nRoute: <sip:p2;lr>\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>;tag=2\r\n" +
			"Call-ID: c1\r\nCSeq: 8 BYE\r\nContent-Length: 0\r\n\r\n"},
		{"callee", uasDialog(inv, "2", "<sip:b@10.77.0.22:5060>", "SIP/2.0/UDP 10.77.0.22:5060"),
			"BYE sip:a@10.77.0.21:5060 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.22:5060;rport;branch=z9hG4bKn\r\nMax-Forwards: 70\r\n" +
				"Route: <sip:p2;lr>\r\nRoute: <sip:p1;lr>\r\nFrom: <sip:b@x>;tag=2\r\nTo: <sip:a@x>;tag=1\r\n" +
				"Call-ID: c1\r\nCSeq: 1 BYE\r\nContent-Length: 0\r\n\r\n"},
	} {
		if got := string(tc.d.request("BYE", "z9hG4bKn").Bytes()); got != tc.want {
			t.Errorf("%s BYE =\n%q, want\n%q", tc.name, got, tc.want)
		}
	}
	d := uacDialog(own, ok)
	const via = "SIP/2.0/UDP 10.77.0.21:5060;rport;branch="
	if got := d.ack(7, "z9hG4bKk"); got.Get("cseq") != "7 ACK" || got.Start != "ACK sip:b@10.77.0.22:5060 SIP/2.0" || got.Get("via") != via+"z9hG4bKk" {
		t.Errorf("ACK of the 2xx = %+v", got)
	}
	if got := d.request("INVITE", "z9hG4bKr"); got.Get("cseq") != "8 INVITE" || got.Get("contact") != "<sip:a@10.77.0.21:5060>" || got.Get("via") != via+"z9hG4bKr" {
		t.Errorf("re-INVITE = %+v", got)
	}
}

func TestCancelOf(t *testing.T) {
	for _, tc := range []struct{ name, req, want string }{
		{"INVITE", "INVITE sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bKa\r\nMax-Forwards: 70\r\n" +
			"Route: <sip:10.77.0.10;lr>\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 1 INVITE\r\n" +
			"Contact: <sip:a@10.77.0.21:5060>\r\nSupported: replaces\r\n\r\nv=0\r\n",
			"CANCEL sip:b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bKa\r\nMax-Forwards: 70\r\n" +
				"Route: <sip:10.77.0.10;lr>\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nCall-ID: c1\r\nCSeq: 1 CANCEL\r\nContent-Length: 0\r\n\r\n"},
		{"re-INVITE", "INVITE sip:b@10.77.0.22:5060 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bKr\r\n" +
			"Route: <sip:p1;lr>\r\nRoute: <sip:p2;lr>\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>;tag=2\r\nCall-ID: c1\r\nCSeq: 8 INVITE\r\n\r\n",
			"CANCEL sip:b@10.77.0.22:5060 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bKr\r\nRoute: <sip:p1;lr>\r\n" +
				"Route: <sip:p2;lr>\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>;tag=2\r\nCall-ID: c1\r\nCSeq: 8 CANCEL\r\nContent-Length: 0\r\n\r\n"},
	} {
		if got := string(cancel(request(t, tc.req)).Bytes()); got != tc.want {
			t.Errorf("CANCEL of the %s =\n%q, want\n%q", tc.name, got, tc.want)
		}
	}
}
