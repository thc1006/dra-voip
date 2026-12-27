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

// Package judge turns what was measured in a G0 run into judgments under
// the oracle. It does not know run.json; g0a converts its judgments.
package judge

import "time"

// Kind names what a judgment checks.
type Kind string

// The kinds of checks a G0 run is judged on.
const (
	Pass                   Kind = "pass"
	NegativeArrival        Kind = "negative-arrival"
	NegativeDelivery       Kind = "negative-delivery"
	NegativeAudio          Kind = "negative-audio"
	InjectionPreconditions Kind = "injection-preconditions"
	RecordingLength        Kind = "recording-length"
	LogAnchor              Kind = "log-anchor"
	WAVAnchors             Kind = "wav-anchors"
	Timing                 Kind = "timing"
	SDP                    Kind = "sdp"
	Packets                Kind = "packets"
	NoTranscoding          Kind = "no-transcoding"
	OwnFrequency           Kind = "own-frequency"
	Crosstalk              Kind = "crosstalk"
	SenderEvidence         Kind = "sender-evidence"
	CaptureCompleteness    Kind = "capture-completeness"
	Clock                  Kind = "clock"
	RTCP                   Kind = "rtcp"
	// Fork is X01's branch that only rang.
	Fork Kind = "fork"
	// Path is whether the relay sent a direction's RTP on to the NAT that
	// is to drop it.
	Path Kind = "path"
)

// Kinds returns every kind.
func Kinds() []Kind {
	return []Kind{
		Pass, NegativeArrival, NegativeDelivery, NegativeAudio,
		InjectionPreconditions, RecordingLength, LogAnchor, WAVAnchors,
		Timing, SDP, Packets, NoTranscoding, OwnFrequency, Crosstalk,
		SenderEvidence, CaptureCompleteness, Clock, RTCP, Fork, Path,
	}
}

// Result is what a judgment found.
type Result string

const (
	Holds            Result = "holds"
	Fail             Result = "fail"
	Void             Result = "void"
	InjectionInvalid Result = "injection-invalid"
)

// Results returns every result.
func Results() []Result {
	return []Result{Holds, Fail, Void, InjectionInvalid}
}

// Direction is one direction of media in a call, between two UAs.
type Direction struct {
	CallID string `json:"callID"`
	From   string `json:"from"`
	To     string `json:"to"`
}

// Judgment is one check of one run. Whether it is sensitive to
// maintenance, and the windows it overlaps, follow from these fields and
// the lab's records, so they are worked out when the judgment is written
// to run.json.
type Judgment struct {
	ID        string    `json:"id"`
	Direction Direction `json:"direction"`
	Kind      Kind      `json:"kind"`
	Result    Result    `json:"result"`
	// Reasons are "<category>/<item>: <text>".
	Reasons []string `json:"reasons"`
	// Evidence holds the IDs of the files, captures and injections used.
	Evidence []string `json:"evidence"`
	// EvidenceFrom and EvidenceTo bound the evidence on the main time line,
	// both ends included.
	EvidenceFrom time.Time `json:"evidenceFrom"`
	EvidenceTo   time.Time `json:"evidenceTo"`
	// InEventUncertainty is set when a frequency shows up between the
	// bounds of an event, in no cell for sure.
	InEventUncertainty bool `json:"inEventUncertainty"`
	// Notes say what the result rests on without being reasons.
	Notes []string `json:"notes"`
	// Parse counts what could not be read in the captures used.
	Parse []Parse `json:"parse"`
}

// Parse counts what the analyzer could not read in a capture: SIP
// datagrams that did not parse, pcapng sections it does not support and
// fragments of datagrams it could not put together.
type Parse struct {
	Path                string `json:"path"`
	UnparsedSIP         int    `json:"unparsedSIP"`
	UnsupportedSections int    `json:"unsupportedSections"`
	Unreassembled       int    `json:"unreassembled"`
}
