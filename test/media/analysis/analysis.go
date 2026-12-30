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

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// File is the name of the analysis in a run directory.
const File = "analysis.json"

// Analysis is what the analysis of one run found. Times are on the main
// time line; durations are in ms.
type Analysis struct {
	RunID      string      `json:"runID"`
	Events     []Event     `json:"events"`
	Directions []Direction `json:"directions"`
	SDPs       []SDP       `json:"sdps"`
	RTCP       []RTCPLeg   `json:"rtcp"`
	// Parse counts what the captures read held that could not be read.
	Parse     []judge.Parse    `json:"parse"`
	Judgments []judge.Judgment `json:"judgments"`
	// RelayErrors has no entry for a call without both counts, or whose
	// relay is not known.
	RelayErrors []RelayErrors `json:"relayErrors,omitempty"`
}

// RelayErrors is how many errors Relay had counted on a call's RTP and
// RTCP when the run queried it. Packets that fail SRTP authentication are
// among them: RTPengine has no separate count of those.
type RelayErrors struct {
	CallID string `json:"callID"`
	Relay  string `json:"relay"`
	RTP    int64  `json:"rtp"`
	RTCP   int64  `json:"rtcp"`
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
	ReceivingVM string `json:"receivingVM"`
	// EndMarker, nil where the recording may end in silence or cannot be
	// placed, or the BYE is not known, is the marker at the end;
	// FirstSample is T1's first real sample and Mix self-test 4a's
	// assertions, each nil where the run has none.
	EndMarker   *EndMarker   `json:"endMarker,omitempty"`
	FirstSample *FirstSample `json:"firstSample,omitempty"`
	Mix         *Mix         `json:"mix,omitempty"`
	// Tail is nil without an injection, Coverage where PASS is not judged.
	Tail     *Tail     `json:"tail,omitempty"`
	Coverage *Coverage `json:"coverage,omitempty"`
	Frames   []Frame   `json:"frames"`
}

// Frame is where a frame of a received packet is in the recording, and
// how it was placed there. Seq and Timestamp name the packet: Seq alone
// repeats after 65536 packets, about 22 minutes.
type Frame struct {
	Seq       uint16 `json:"seq"`
	Timestamp uint32 `json:"timestamp"`
	// Half is 0 or 1, the packet's first or second 80 samples.
	Half   int    `json:"half"`
	Method string `json:"method"`
	// Pos is -1 if unplaced; Lo and Hi bound it.
	Pos int64 `json:"pos"`
	Lo  int64 `json:"lo"`
	Hi  int64 `json:"hi"`
}

var methods = [...]string{align.Unplaced: "unplaced", align.Exact: "exact", align.Correlated: "correlated", align.Bracketed: "bracketed"}

// Frames returns placed, align.Place's frames of recv, by sequence number.
func Frames(recv align.Stream, placed []align.Placed) []Frame {
	var out []Frame
	for _, p := range placed {
		pkt := recv.Pkts[p.Pkt]
		out = append(out, Frame{pkt.Seq, pkt.TS, p.Frame, methods[p.Method], p.Pos, p.Lo, p.Hi})
	}
	return out
}

// Coverage is what PASS observed: its participating and nominal cells,
// the frames checked only in subwindows, and the total and longest run
// of frames that no check covers.
type Coverage struct {
	Participating    int   `json:"participating"`
	Nominal          int   `json:"nominal"`
	SubOnly          int64 `json:"subOnlyFrames"`
	Unchecked        int64 `json:"uncheckedFrames"`
	LongestUnchecked int64 `json:"longestUncheckedFrames"`
}

// CoverageOf returns the coverage of r.
func CoverageOf(r grid.PassResult) *Coverage {
	return &Coverage{r.Participating, r.Nominal, r.SubOnly, r.Unchecked, r.LongestUnchecked}
}

// Tail is judge.Tail's start of the negative window and its anchor, with
// the jitter buffer delay of the last packet before the injection and the bounds of
// the widest anchor gap from the injection to the window.
type Tail struct {
	Frame   int64 `json:"frame"`
	Derived bool  `json:"derived"`
	// Anchor is the poll index of the anchor that bounds a derived tail,
	// -1 if none.
	Anchor int `json:"anchor"`
	// Lag is a derived tail's lag in callbacks.
	Lag int64 `json:"lag"`
	// Delay is nil when that packet was not placed.
	Delay            *Delay  `json:"delay"`
	AnchorGapLowerMs float64 `json:"anchorGapLowerMs"`
	AnchorGapUpperMs float64 `json:"anchorGapUpperMs"`
}

// Delay is a judge.Delay: the least and most jitter buffer delay and the
// derived one, in frames, and whether the least and the most are over it.
type Delay struct {
	Least   int64 `json:"leastFrames"`
	Most    int64 `json:"mostFrames"`
	Derived int64 `json:"derivedFrames"`
	Exceeds bool  `json:"overDerived"`
	Maybe   bool  `json:"possiblyOver"`
}

// EndMarker is a judge.EndMarker: the last marker received whole before
// the BYE, its second, and its frame in the recording, -1 if none.
type EndMarker struct {
	Status judge.EndStatus `json:"status"`
	Second int             `json:"second"`
	Pos    int64           `json:"pos"`
}

// FirstSample is the first sample from the peer placed in the recording:
// its frame, and r and X in ms.
type FirstSample struct {
	Pos int64   `json:"pos"`
	RMs float64 `json:"rMs"`
	XMs float64 `json:"xMs"`
}

// Mix is where the third tone came in and what was heard around it.
type Mix struct {
	Lo         int64 `json:"lo"`
	Hi         int64 `json:"hi"`
	NoneBefore bool  `json:"noneBefore"`
	After      bool  `json:"after"`
	PeerBefore bool  `json:"peerBefore"`
	PeerAfter  bool  `json:"peerAfter"`
	Holds      bool  `json:"holds"`
}

// MixOf returns m with whether it holds.
func MixOf(m judge.Mix) *Mix {
	return &Mix{m.Lo, m.Hi, m.NoneBefore, m.After, m.PeerBefore, m.PeerAfter, m.Holds()}
}

// SDP is one of a call's four SDPs: its address, RTP port, a=rtcp port
// (0 without one) and payload types, none without an audio line.
type SDP struct {
	Role         string    `json:"role"`
	At           time.Time `json:"at"`
	Addr         string    `json:"addr"`
	Port         uint16    `json:"port"`
	RTCPPort     uint16    `json:"rtcpPort"`
	PayloadTypes []uint8   `json:"payloadTypes"`
}

// SDPs returns the four SDPs of c in the order they were sent.
func SDPs(c judge.CallSDPs) []SDP {
	var out []SDP
	for _, m := range []struct {
		role string
		msg  judge.SDPMsg
	}{{"offer", c.Offer}, {"relay-offer", c.RelayOffer}, {"relay-answer", c.RelayAnswer}, {"answer", c.Answer}} {
		s := SDP{Role: m.role, At: m.msg.At, Addr: m.msg.ConnAddr.String()}
		if a := m.msg.Audio; a != nil {
			s.Port, s.RTCPPort, s.PayloadTypes = a.Port, a.RTCPPort, a.PayloadTypes
		}
		out = append(out, s)
	}
	return out
}

// RTCPLeg is what a capture point saw of RTCP from Src to Dst.
type RTCPLeg struct {
	Point             string   `json:"point"`
	Src               string   `json:"src"`
	Dst               string   `json:"dst"`
	Count             int      `json:"count"`
	CNAMEs            []string `json:"cnames"`
	LongestIntervalMs float64  `json:"longestIntervalMs"`
}

// RTCPLegs returns the legs judge.RTCPRecord found at capture point.
func RTCPLegs(point string, legs []judge.RTCPLeg) []RTCPLeg {
	var out []RTCPLeg
	for _, l := range legs {
		out = append(out, RTCPLeg{point, l.Src.String(), l.Dst.String(), l.Count, l.CNAMEs,
			float64(l.LongestInterval) / float64(time.Millisecond)})
	}
	return out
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
