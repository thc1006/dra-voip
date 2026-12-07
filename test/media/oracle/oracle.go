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
	Version  int    `json:"version"`
	Revision int    `json:"revision"`
	Tone     Tone   `json:"tone"`
	Marker   Marker `json:"marker"`
	Grid     Grid   `json:"grid"`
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
