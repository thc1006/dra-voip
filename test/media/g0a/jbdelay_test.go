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

package g0a

import (
	"net/netip"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/pjlog"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, "2026-12-09T03:39:"+s+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

func TestLogClock(t *testing.T) {
	b, k := netip.MustParseAddrPort("10.77.10.22:5060"), netip.MustParseAddrPort("10.77.10.5:5060")
	other := netip.MustParseAddrPort("10.77.10.23:5060")
	msgs := []pjlog.SIP{
		{At: at("57.526"), Sent: true, Text: "SIP/2.0 200 OK\nCSeq: 1 INVITE\n\n"},
		{At: at("57.531"), Text: "ACK sip:ua-b SIP/2.0\nCSeq: 1 ACK\n\n"},
		// Captured twice: it does not count.
		{At: at("57.600"), Sent: true, Text: "SIP/2.0 200 OK\nCSeq: 2 BYE\n\n"},
		// Captured only to another UA.
		{At: at("57.700"), Text: "BYE sip:ua-b SIP/2.0\nCSeq: 2 BYE\n\n"},
	}
	udps := []capture.UDP{
		{At: at("57.526293"), Src: b, Dst: k, Payload: []byte("SIP/2.0 200 OK\r\nCSeq: 1 INVITE\r\n\r\n")},
		{At: at("57.531558"), Src: k, Dst: b, Payload: []byte("ACK sip:ua-b SIP/2.0\r\nCSeq: 1 ACK\r\n\r\n")},
		{At: at("57.500000"), Src: b, Dst: k, Payload: []byte("SIP/2.0 200 OK\r\nCSeq: 2 BYE\r\n\r\n")},
		{At: at("57.700000"), Src: b, Dst: k, Payload: []byte("SIP/2.0 200 OK\r\nCSeq: 2 BYE\r\n\r\n")},
		{At: at("57.650000"), Src: k, Dst: other, Payload: []byte("BYE sip:ua-b SIP/2.0\r\nCSeq: 2 BYE\r\n\r\n")},
	}
	lo, hi, err := logClock(msgs, udps, b)
	if err != nil || lo != -293*time.Microsecond || hi != 442*time.Microsecond {
		t.Errorf("logClock = %v, %v, %v, want -293us, 442us", lo, hi, err)
	}
	if _, _, err := logClock(msgs[:1], udps, b); err == nil {
		t.Error("logClock with no received message: no error")
	}
}
