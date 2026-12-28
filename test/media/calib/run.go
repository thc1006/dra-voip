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

package calib

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/oracle"
)

// RunFile is the name of a calibration run's measures in its run directory.
const RunFile = "calib.json"

// Run is what a calibration run measured, and whether its batch uses it.
// Times are in ms and levels are power ratios to an ideal tone; nothing
// in it rests on a threshold still to be calibrated.
type Run struct {
	Environment string `json:"environment"`
	// Variant is "clean" or the injection's kind, as run.json names it.
	Variant       string `json:"variant"`
	ToneAmplitude int    `json:"toneAmplitude"`
	TonePhases    int    `json:"tonePhases"`
	// TonePhase is which of the TonePhases its tone started at.
	TonePhase int `json:"tonePhase"`
	// HostState is the capture netns's before the run.
	HostState oracle.HostState `json:"hostState"`
	// Included is false when Reasons, from Exclusion, are not empty.
	Included   bool        `json:"included"`
	Reasons    []string    `json:"reasons"`
	Directions []Direction `json:"directions"`
	Injection  *Injection  `json:"injection,omitempty"`
	Load       Load        `json:"load"`
	// Runner is the host the run was captured on, if it recorded its CPU.
	Runner *oracle.Runner `json:"runner,omitempty"`
}

// VariantOf returns the Variant of a run of case caseID and variant:
// clean for M01, pause for T2, else variant.
func VariantOf(caseID, variant string) string {
	if v := map[string]string{"M01": "clean", "T2": "pause"}[caseID]; v != "" {
		return v
	}
	return variant
}

// Direction is one direction's transit, tone levels and what its
// receiver's recording measured.
type Direction struct {
	// Key is judge.DirKey's.
	Key          string  `json:"key"`
	TransitMaxMs float64 `json:"transitMaxMs"`
	// PeerCells is the peer's level in each participating cell of the
	// PASS window, NegativeCells in those of the negative window.
	PeerCells     []float64      `json:"peerCells"`
	Cell          Levels         `json:"cell"`
	Subwindow     Levels         `json:"subwindow"`
	NegativeCells []NegativeCell `json:"negativeCells"`
	// W0MinusBoundMs and LengthMinusDisconnectMs are null when not
	// measured, as in a direction with no RTP; the length is less its Extra.
	W0MinusBoundMs          *float64 `json:"w0MinusBoundMs"`
	LengthMinusDisconnectMs *float64 `json:"lengthMinusDisconnectMs"`
	BracketWidthMaxMs       float64  `json:"bracketWidthMaxMs"`
	AnchorGapMaxMs          float64  `json:"anchorGapMaxMs"`
	// DelayLeastMaxMs is the largest least jitter buffer delay.
	DelayLeastMaxMs float64 `json:"delayLeastMaxMs"`
	// SendErrorGapMaxMs is, with no RTP, the longest time between two of
	// the connect, the sender's Error sending RTP lines and the BYE.
	SendErrorGapMaxMs float64 `json:"sendErrorGapMaxMs"`
}

// NegativeCell is a participating cell of a negative window: its start in
// ms after the frame of the injection's E_max, and the peer's level.
type NegativeCell struct {
	FromMs float64 `json:"fromMs"`
	Level  float64 `json:"level"`
}

// Levels are the extremes of the peer's tone and of the absent tones.
type Levels struct {
	PresentMin float64 `json:"presentMin"`
	PresentMax float64 `json:"presentMax"`
	AbsentMin  float64 `json:"absentMin"`
	AbsentMax  float64 `json:"absentMax"`
}

// Injection is what an injection measured: E_max less the relay side's
// last packet before it, E_max less E_min, and for a relay stop the
// container's FinishedAt less E_max.
type Injection struct {
	PreCutMs              float64  `json:"preCutMs"`
	WidthMs               float64  `json:"widthMs"`
	FinishedAtMinusEMaxMs *float64 `json:"finishedAtMinusEMaxMs,omitempty"`
}

// Load is the host load the run started under.
type Load struct {
	CPUSomeAvg10 float64 `json:"cpuSomeAvg10"`
	LoadAvg1     float64 `json:"loadAvg1"`
	Containers   int     `json:"containers"`
}

// Ms returns d in ms.
func Ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// WriteRun writes r to dir's RunFile.
func WriteRun(dir string, r Run) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, RunFile), append(b, '\n'), 0o644)
}

// ReadRun reads dir's RunFile. It takes only what WriteRun would write
// again byte for byte, so a key missing, added or edited by hand is an
// error.
func ReadRun(dir string) (Run, error) {
	b, err := os.ReadFile(filepath.Join(dir, RunFile))
	if err != nil {
		return Run{}, err
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return Run{}, fmt.Errorf("%s: %w", RunFile, err)
	}
	if again, _ := json.MarshalIndent(r, "", "  "); !bytes.Equal(append(again, '\n'), b) {
		return Run{}, fmt.Errorf("%s: not as WriteRun writes it", RunFile)
	}
	if r.Included != (len(r.Reasons) == 0) {
		return Run{}, errors.New(RunFile + ": included does not match its reasons")
	}
	return r, nil
}
