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

// Package analysis writes and reads analysis.json, what the offline
// analysis of a G0 run measured and judged.
package analysis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
)

// File is the name of the analysis in a run directory.
const File = "analysis.json"

// Analysis is what the analysis of one run found. Times are on the main
// time line; durations are in ms.
type Analysis struct {
	RunID      string           `json:"runID"`
	Events     []Event          `json:"events"`
	Directions []Direction      `json:"directions"`
	Judgments  []judge.Judgment `json:"judgments"`
}

// Event is an injection with its bounds, E_min and E_max, and where they
// fall in each recording.
type Event struct {
	ID         string       `json:"id"`
	Kind       string       `json:"kind"`
	EMin       time.Time    `json:"eMin"`
	EMax       time.Time    `json:"eMax"`
	Recordings []EventFrame `json:"recordings"`
}

// EventFrame bounds an event in a recording, in frames, with the poll
// index of the anchor behind each bound, -1 if none.
type EventFrame struct {
	Recording string `json:"recording"`
	Lo        int64  `json:"lo"`
	Hi        int64  `json:"hi"`
	LoAnchor  int    `json:"loAnchor"`
	HiAnchor  int    `json:"hiAnchor"`
}

// Direction is what was measured of one direction: its transit, its
// recording's timing and length, the longest RTP gap at the receiving
// capture point, the network columns and the marker at the end.
type Direction struct {
	Direction               judge.Direction `json:"direction"`
	TransitMaxMs            float64         `json:"transitMaxMs"`
	SentOnly                int             `json:"sentOnly"`
	ReceivedOnly            int             `json:"receivedOnly"`
	W0MinusBoundMs          float64         `json:"w0MinusBoundMs"`
	FirstRTPOffsetMs        float64         `json:"firstRTPOffsetMs"`
	LengthMinusDisconnectMs float64         `json:"lengthMinusDisconnectMs"`
	RTPGapFrom              time.Time       `json:"rtpGapFrom"`
	RTPGapTo                time.Time       `json:"rtpGapTo"`
	Arrival                 Column          `json:"arrival"`
	Delivery                Column          `json:"delivery"`
	// ReceivingVM is "not covered" in G0a, which has no capture there.
	ReceivingVM string          `json:"receivingVM"`
	EndMarker   judge.EndStatus `json:"endMarker"`
}

// Column counts a network column's packets by verdict.
type Column struct {
	Clear     int `json:"clear"`
	Uncertain int `json:"uncertain"`
	Violation int `json:"violation"`
}

// Count returns how many of vs have each verdict.
func Count(vs []judge.PacketVerdict) Column {
	var c Column
	for _, v := range vs {
		switch v.Verdict {
		case judge.Clear:
			c.Clear++
		case judge.Uncertain:
			c.Uncertain++
		case judge.Violation:
			c.Violation++
		}
	}
	return c
}

// Write writes a to dir's File.
func Write(dir string, a Analysis) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, File), append(b, '\n'), 0o644)
}

// Read reads dir's File. It takes only what Write would write again byte
// for byte, so a key missing, added or edited by hand is an error.
func Read(dir string) (Analysis, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		return Analysis{}, err
	}
	var a Analysis
	if err := json.Unmarshal(b, &a); err != nil {
		return Analysis{}, fmt.Errorf("%s: %w", File, err)
	}
	if again, _ := json.MarshalIndent(a, "", "  "); !bytes.Equal(append(again, '\n'), b) {
		return Analysis{}, fmt.Errorf("%s: not as Write writes it", File)
	}
	return a, nil
}
