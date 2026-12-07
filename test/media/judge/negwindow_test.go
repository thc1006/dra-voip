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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// window runs from 9 s to 9.55 s and has 12 participating cells.
var window = judge.NegativeWindow{From: msAt(9000), To: msAt(9550), Cells: 12, WAV: "ua-b/out/rec.wav"}

func TestWindowCells(t *testing.T) {
	for _, tc := range []struct {
		k    int
		want judge.Result
	}{{11, judge.Holds}, {12, judge.Holds}, {13, judge.InjectionInvalid}} {
		j := judge.WindowCells(call, window, tc.k)
		if j.Kind != judge.InjectionPreconditions || j.Result != tc.want || j.Direction != call {
			t.Errorf("K %d: %+v, want %s", tc.k, j, tc.want)
		}
		if tc.want == judge.InjectionInvalid && (len(j.Reasons) != 1 || judge.KeyOf(j.Reasons[0]) != judge.ObservationNegativeWindowCells) {
			t.Errorf("K %d: reasons %q, want one %s", tc.k, j.Reasons, judge.ObservationNegativeWindowCells)
		}
		if j.Evidence[0] != "ua-b/out/rec.wav" || !j.EvidenceFrom.Equal(window.From) || !j.EvidenceTo.Equal(window.To) {
			t.Errorf("K %d: evidence %v from %v to %v, want %s from %v to %v", tc.k, j.Evidence, j.EvidenceFrom, j.EvidenceTo, window.WAV, window.From, window.To)
		}
	}
}

func msAt(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }

// sentAt returns packets captured at each time, in ms.
func sentAt(msecs ...int) []rtp.Packet {
	var out []rtp.Packet
	for _, m := range msecs {
		out = append(out, rtp.Packet{At: msAt(m)})
	}
	return out
}

// The window holds five whole 100 ms slices from 9 s; the last 50 ms is
// not a whole slice and is not checked.
func TestSenderCells(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sent    []rtp.Packet
		missing int // ms of the first empty slice, 0 if none
	}{
		{"one packet per slice", sentAt(9000, 9100, 9200, 9300, 9400), 0},
		{"none in the remainder", sentAt(9050, 9150, 9250, 9350, 9450), 0},
		{"none in the third slice", sentAt(9000, 9100, 9300, 9400), 9200},
		{"one at the third slice's end", sentAt(9000, 9100, 9300, 9300, 9400), 9200},
		{"one before the window", sentAt(8990, 9100, 9200, 9300, 9400), 9000},
		{"one in the remainder only", sentAt(9000, 9100, 9200, 9300, 9500), 9400},
		{"none", nil, 9000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := judge.SenderCells(call, window, tc.sent, "capture/bridge.pcap")
			if j.Kind != judge.SenderEvidence || j.Evidence[0] != "capture/bridge.pcap" {
				t.Fatalf("judgment %+v, want sender-evidence on capture/bridge.pcap", j)
			}
			if tc.missing == 0 {
				if j.Result != judge.Holds {
					t.Errorf("judgment %+v, want holds", j)
				}
				return
			}
			if j.Result != judge.InjectionInvalid || len(j.Reasons) != 1 || judge.KeyOf(j.Reasons[0]) != judge.ObservationSenderCells ||
				!strings.Contains(j.Reasons[0], "from "+msAt(tc.missing).Format("15:04:05.000")) {
				t.Errorf("reasons %q, want sender-cells from %d ms", j.Reasons, tc.missing)
			}
		})
	}
}
