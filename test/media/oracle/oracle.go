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

// Package oracle reads oracle-v1.json, the frozen settings and thresholds
// of the G0 media oracle. The top-level keys are shared by every batch; a
// change to them reruns the baselines of every frozen batch.
package oracle

// Version is the only version Decode accepts.
const Version = 1

// Params is one oracle-v1.json.
type Params struct {
	Version  int `json:"version"`
	Revision int `json:"revision"`
	// PreviousSHA256 is the sha256 of the approved file this revision
	// replaces, empty in revision 1. Changed names what the revision
	// changed: top-level, for the keys every batch shares, and batches by
	// name. Its baselines are rerun.
	PreviousSHA256 string   `json:"previousSHA256"`
	Changed        []string `json:"changed"`
	Tone           Tone     `json:"tone"`
	Marker         Marker   `json:"marker"`
	Grid           Grid     `json:"grid"`
	Counts         Counts   `json:"counts"`
	Coverage       Coverage `json:"coverage"`
	Limits         Limits   `json:"limits"`
	Pjmedia        Pjmedia  `json:"pjmedia"`
	// Assumptions are the environment assumptions every batch shares, such
	// as the recorder taking at most one more callback between a packet's
	// capture and its jitter buffer.
	Assumptions []string `json:"assumptions"`
	Method2     Method2  `json:"method2"`
	Batches     []Batch  `json:"batches"`
	// Provenance covers the top-level keys; each batch has its own.
	Provenance []Provenance `json:"provenance"`
}

// Tone is the test tones: one frequency per UA, played at Amplitude and at
// one of Phases equally spaced phases.
type Tone struct {
	Frequencies [4]float64 `json:"frequencies"`
	Amplitude   int        `json:"amplitude"`
	Phases      int        `json:"phases"`
}

// Marker is the time marker over the start of every second.
type Marker struct {
	Generator     string `json:"generator"`
	Samples       int    `json:"samples"`
	PeriodSamples int    `json:"periodSamples"`
	// Offset is the first marker sample's index within its second.
	Offset    int    `json:"offset"`
	Amplitude int    `json:"amplitude"`
	SeedRule  string `json:"seedRule"`
}

// Grid is the cells the recording is judged in.
type Grid struct {
	Window        string `json:"window"`
	CellMs        int    `json:"cellMs"`
	SubMs         int    `json:"subMs"`
	Normalization string `json:"normalization"`
	// SpillMs is how long WSOLA may carry a marker on past its end.
	SpillMs int `json:"spillMs"`
}

// Counts are N, the participating cells before an injection, K, the
// cells a negative window needs, and the cells a PASS needs.
type Counts struct {
	N        int `json:"n"`
	K        int `json:"k"`
	MinCells int `json:"minCells"`
}

// Coverage is the least a PASS must observe. CMin is a fraction;
// PreInjectionSpanCells is N over CMin, rounded up.
type Coverage struct {
	CMin                  float64 `json:"cMin"`
	GMaxMs                float64 `json:"gMaxMs"`
	PreInjectionSpanCells int     `json:"preInjectionSpanCells"`
}

// Limits are declared upper bounds.
type Limits struct {
	InjectionWidthMs float64 `json:"injectionWidthMs"`
	AnchorPriorMs    float64 `json:"anchorPriorMs"`
}

// Sourced is a value and the source line it comes from.
type Sourced struct {
	Value  int    `json:"value"`
	Source string `json:"source"`
}

// SourcedName is a named setting and the source line it comes from.
type SourcedName struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

// Pjmedia is the pjmedia settings in effect in the pjsua image.
type Pjmedia struct {
	Commit           string      `json:"commit"`
	ConfBackend      string      `json:"confBackend"`
	JBMaxMs          Sourced     `json:"jbMaxMs"`
	JBInitFrames     Sourced     `json:"jbInitFrames"`
	JBMinPreFrames   Sourced     `json:"jbMinPreFrames"`
	JBMaxPreFrames   Sourced     `json:"jbMaxPreFrames"`
	JBDiscard        SourcedName `json:"jbDiscard"`
	FrameMs          Sourced     `json:"frameMs"`
	PLCMaxMs         Sourced     `json:"plcMaxMs"`
	WSOLADelayMs     Sourced     `json:"wsolaDelayMs"`
	WSOLAMaxExpandMs Sourced     `json:"wsolaMaxExpandMs"`
	BridgePtimeMs    Sourced     `json:"bridgePtimeMs"`
}

// Method2 is marker location by correlation, and the synthetic labels its
// thresholds come from.
type Method2 struct {
	Enabled       bool      `json:"enabled"`
	Correlation   float64   `json:"correlation"`
	SecondPeakGap float64   `json:"secondPeakGap"`
	ResidualTol   float64   `json:"residualTol"`
	Generator     Generator `json:"generator"`
}

// Generator is the synthetic label generator of method 2.
type Generator struct {
	Version string `json:"version"`
	// Path is the pjmedia stages the samples went through.
	Path         []string `json:"path"`
	Distribution string   `json:"distribution"`
	Seed         uint64   `json:"seed"`
	Labels       int      `json:"labels"`
}
