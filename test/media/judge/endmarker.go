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
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
)

// EndStatus is what the end of a recording showed of its last marker.
type EndStatus string

const (
	EndLocated    EndStatus = "located"
	EndNotLocated EndStatus = "not-located"
	// EndNoMarker: no marker came whole before the BYE to check.
	EndNoMarker EndStatus = "no-marker"
)

// EndMarker is the last marker received whole before the BYE and where
// the recording has it, -1 if nowhere.
type EndMarker struct {
	Status EndStatus
	Second int
	Pos    int64
}

// LastMarker checks that the recording holds the last marker of hits, in
// the order LocateMarkers gives them, whose packet arrived before bye.
// Located, it shows the recording kept what arrived up to then; the batch
// the close flushes is checked by the recording length against the
// recorder's disconnect. Whether a variant may be silent at the end is the
// caller's to say.
func LastMarker(hits []align.MarkerHit, bye time.Time) EndMarker {
	last := -1
	for i, h := range hits {
		if h.Arrival.Before(bye) {
			last = i
		}
	}
	if last < 0 {
		return EndMarker{Status: EndNoMarker, Pos: -1}
	}
	h := hits[last]
	if h.Pos < 0 {
		return EndMarker{Status: EndNotLocated, Second: h.Second, Pos: -1}
	}
	return EndMarker{Status: EndLocated, Second: h.Second, Pos: h.Pos}
}
