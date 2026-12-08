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

package judge_test

import (
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// every returns times every step ms from first ms up to last ms.
func every(first, last, step int) []time.Time {
	var out []time.Time
	for m := first; m <= last; m += step {
		out = append(out, msAt(m))
	}
	return out
}

// TestNoRTPSentPackets wants a packet to the SDP's address in every
// 100 ms from the connect at 1 s to the BYE at 20 s.
func TestNoRTPSentPackets(t *testing.T) {
	var all, holed []rtp.Packet
	for _, at := range every(1000, 19990, 20) {
		all = append(all, rtp.Packet{At: at})
		if at.Before(msAt(5000)) || !at.Before(msAt(5200)) {
			holed = append(holed, rtp.Packet{At: at})
		}
	}
	if j := judge.NoRTPSender(dir, callSpan, all, "capture/bridge.pcap", nil, "ua-a/out/stdout.log", 10*time.Millisecond); j.Result != judge.Holds {
		t.Errorf("every 20 ms: %s %q, want holds", j.Result, j.Reasons)
	}
	j := judge.NoRTPSender(dir, callSpan, holed, "capture/bridge.pcap", nil, "ua-a/out/stdout.log", 10*time.Millisecond)
	want := []string{judge.ObservationSenderEvidence.Reason("no packet from the sender in the 100 ms from 12:00:05.000")}
	if j.Kind != judge.SenderEvidence || j.Result != judge.InjectionInvalid || !slices.Equal(j.Reasons, want) {
		t.Errorf("a 200 ms hole: %s %s %q, want sender-evidence injection-invalid %q", j.Kind, j.Result, j.Reasons, want)
	}
}

// TestNoRTPSendErrors reads the sender's "Error sending RTP" lines when
// it sent nothing: they come every 1020 ms, here with 10 ms of tolerance.
func TestNoRTPSendErrors(t *testing.T) {
	steady := every(2030, 20000, 1020)
	late := slices.Clone(steady)
	late[5] = late[5].Add(11 * time.Millisecond)
	for _, tc := range []struct {
		name string
		errs []time.Time
		ok   bool
	}{
		{"1030 ms after the connect, then every 1020 ms", steady, true},
		{"1031 ms after the connect", every(2031, 20000, 1020), false},
		{"1031 ms between two", late, false},
		{"1030 ms before the BYE", every(1970, 18970, 1000), true},
		{"1031 ms before the BYE", every(1969, 18969, 1000), false},
		{"one line", []time.Time{msAt(1500)}, false},
		{"none", nil, false},
	} {
		j := judge.NoRTPSender(dir, callSpan, nil, "capture/bridge.pcap", tc.errs, "ua-a/out/stdout.log", 10*time.Millisecond)
		if got := j.Result == judge.Holds; got != tc.ok || !tc.ok && judge.KeyOf(j.Reasons[0]) != judge.ToleranceSendErrorInterval {
			t.Errorf("%s: %s %q, want ok %v", tc.name, j.Result, j.Reasons, tc.ok)
		}
		if j.Evidence[0] != "ua-a/out/stdout.log" {
			t.Errorf("%s: evidence %q, want the stdout", tc.name, j.Evidence)
		}
	}
}

// TestNoRTPOneLine makes one "Error sending RTP" line invalid on its own,
// in a call short enough that no gap is over 1020 ms.
func TestNoRTPOneLine(t *testing.T) {
	short := judge.CallInterval(msAt(1000), msAt(2500))
	j := judge.NoRTPSender(dir, short, nil, "capture/bridge.pcap", []time.Time{msAt(1700)}, "ua-a/out/stdout.log", 10*time.Millisecond)
	want := []string{judge.ToleranceSendErrorInterval.Reason("1 lines of Error sending RTP")}
	if j.Result != judge.InjectionInvalid || !slices.Equal(j.Reasons, want) {
		t.Errorf("one line: %s %q, want injection-invalid %q", j.Result, j.Reasons, want)
	}
}
