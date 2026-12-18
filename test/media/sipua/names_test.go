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

func TestBytesHeaderNames(t *testing.T) {
	m, err := Parse([]byte("INVITE sip:b@10.77.0.22 SIP/2.0\r\ni: c1\r\nk: timer\r\nx: 1800;refresher=uac\r\ne: gzip\r\ns: hi\r\n" +
		"Min-SE: 90\r\nAllow: INVITE, ACK\r\nWWW-Authenticate: Digest realm=x\r\nCSeq: 1 INVITE\r\nMax-Forwards: 70\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Get("supported") != "timer" || m.Get("session-expires") != "1800;refresher=uac" || m.Get("content-encoding") != "gzip" || m.Get("subject") != "hi" {
		t.Errorf("Parse read k, x, e and s as %+v", m.Hdrs)
	}
	got := string(m.Bytes())
	want := "INVITE sip:b@10.77.0.22 SIP/2.0\r\nCall-ID: c1\r\nSupported: timer\r\nSession-Expires: 1800;refresher=uac\r\nContent-Encoding: gzip\r\nSubject: hi\r\n" +
		"Min-SE: 90\r\nAllow: INVITE, ACK\r\nWWW-Authenticate: Digest realm=x\r\nCSeq: 1 INVITE\r\nMax-Forwards: 70\r\nContent-Length: 0\r\n\r\n"
	if got != want {
		t.Errorf("Bytes =\n%q, want\n%q", got, want)
	}
}
