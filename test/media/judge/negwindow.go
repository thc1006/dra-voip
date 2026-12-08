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

package judge

import (
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// NegativeWindow is a direction's negative window after an injection. From
// and To place it on the main time line: from E_max plus the playback
// tail delay to half a second before the first BYE. Cells counts its
// participating cells in the recording, whose ID is WAV.
type NegativeWindow struct {
	From, To time.Time
	Cells    int
	WAV      string
}

// WindowCells judges whether w has the k participating cells an injection
// needs.
func WindowCells(d Direction, w NegativeWindow, k int) Judgment {
	j := Judgment{Direction: d, Kind: InjectionPreconditions, Result: Holds,
		Evidence: []string{w.WAV}, EvidenceFrom: w.From, EvidenceTo: w.To}
	if w.Cells < k {
		j.Result = InjectionInvalid
		j.Reasons = []string{ObservationNegativeWindowCells.Reason(fmt.Sprintf("%d participating cells, want %d", w.Cells, k))}
	}
	return j
}

// SenderCells judges whether the sender kept sending through w: each
// whole 100 ms of it on the main time line must hold a packet of sent, as
// the sender's capture point saw it. A last piece shorter than that is
// not checked, as a short cell does not take part.
func SenderCells(d Direction, w NegativeWindow, sent []rtp.Packet, capture string) Judgment {
	j := Judgment{Direction: d, Kind: SenderEvidence, Result: Holds,
		Evidence: []string{capture}, EvidenceFrom: w.From, EvidenceTo: w.To}
	if from, ok := silentSlice(w.From, w.To, sent); ok {
		j.Result = InjectionInvalid
		j.Reasons = []string{ObservationSenderCells.Reason("no packet from the sender in the 100 ms from " + from.Format("15:04:05.000"))}
	}
	return j
}

// silentSlice returns the start of the first whole 100 ms from from to to
// that holds no packet of sent.
func silentSlice(from, to time.Time, sent []rtp.Packet) (time.Time, bool) {
	cell := oracle.CellMs * time.Millisecond
	n := int(to.Sub(from) / cell)
	sending := make([]bool, max(n, 0))
	for _, p := range sent {
		if p.At.Before(from) {
			continue
		}
		if i := int(p.At.Sub(from) / cell); i < len(sending) {
			sending[i] = true
		}
	}
	for i, ok := range sending {
		if !ok {
			return from.Add(time.Duration(i) * cell), true
		}
	}
	return time.Time{}, false
}
