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

package oracle

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// batchEnvironments maps each batch name to the environments it serves.
// Each environment has one batch; lab's formal runs read G0b's.
var batchEnvironments = map[string][]string{
	"g0a-podman": {"g0a-podman"},
	"g0a-docker": {"g0a-docker"},
	"g0b":        {"g0b", "lab"},
}

// Batch is the thresholds calibrated in one environment. The pointer
// fields but InjectionWidthLimitMs and Pjmedia, and ClockAssumptions, are
// G0b's alone.
type Batch struct {
	Name         string    `json:"name"`
	Environments []string  `json:"environments"`
	HostState    HostState `json:"hostState"`
	DDirPriorMs  float64   `json:"dDirPriorMs"`
	// Derivation is the derived bound on the playout tail.
	Derivation Derivation `json:"derivation"`
	Detection  Detection  `json:"detection"`
	P          float64    `json:"p"`
	Q          float64    `json:"q"`
	// DDirMs is the network delay bound of each sender/relay/receiver.
	DDirMs            map[string]float64 `json:"dDirMs"`
	W0CausalMs        Interval           `json:"w0CausalMs"`
	RecordingLengthMs Interval           `json:"recordingLengthMs"`
	BracketWidthTolMs float64            `json:"bracketWidthTolMs"`
	AnchorGapMs       AnchorGaps         `json:"anchorGapMs"`
	PreCutTolMs       PerInjection       `json:"preCutTolMs"`
	SendErrorTolMs    float64            `json:"sendErrorTolMs"`
	InjectionWidthMs  Distribution       `json:"injectionWidthMs"`
	// InjectionWidthLimitMs, if set, replaces limits.injectionWidthMs here.
	InjectionWidthLimitMs *float64     `json:"injectionWidthLimitMs,omitempty"`
	FinishedAtMinusEMaxMs Distribution `json:"finishedAtMinusEMaxMs"`
	// FinishedAtSemantics is what the runtime's FinishedAt was found to mean.
	FinishedAtSemantics Note         `json:"finishedAtSemantics"`
	Load                HostLoad     `json:"load"`
	Runners             []Runner     `json:"runners"`
	Provenance          []Provenance `json:"provenance"`

	EpsilonRelMs     *float64 `json:"epsilonRelMs,omitempty"`
	R                *float64 `json:"r,omitempty"`
	Chrony           *Chrony  `json:"chrony,omitempty"`
	StealThreshold   *float64 `json:"stealThreshold,omitempty"`
	ClockAssumptions []string `json:"clockAssumptions,omitempty"`
	Kernel           *Kernel  `json:"kernel,omitempty"`
	// Pjmedia, if set, replaces the top-level pjmedia here.
	Pjmedia *Pjmedia `json:"pjmedia,omitempty"`
}

// HostState is whether the capture's netns has ct rules and a NAT chain.
type HostState struct {
	CTRules  bool `json:"ctRules"`
	NATChain bool `json:"natChain"`
}

// Derivation is the playout tail bound derived from pinned parameters.
// EpsilonRelMs is 0 in G0a.
type Derivation struct {
	JBMaxMs         float64 `json:"jbMaxMs"`
	WSOLADelayMs    float64 `json:"wsolaDelayMs"`
	FrameMs         float64 `json:"frameMs"`
	DDirPriorMs     float64 `json:"dDirPriorMs"`
	PLCMs           float64 `json:"plcMs"`
	BridgeMs        float64 `json:"bridgeMs"`
	W0CausalHiMs    float64 `json:"w0CausalHiMs"`
	EpsilonRelMs    float64 `json:"epsilonRelMs"`
	AlignErrorMaxMs float64 `json:"alignErrorMaxMs"`
	TotalMs         float64 `json:"totalMs"`
}

// Sum returns the sum of d's terms.
func (d Derivation) Sum() float64 {
	return d.JBMaxMs + d.WSOLADelayMs + d.FrameMs + d.DDirPriorMs + d.PLCMs + d.BridgeMs + d.W0CausalHiMs + d.EpsilonRelMs + d.AlignErrorMaxMs
}

// Detection is the detection threshold of the 100 ms cell and of the
// 40 ms subwindow.
type Detection struct {
	Cell      Threshold `json:"cell"`
	Subwindow Threshold `json:"subwindow"`
}

// Threshold splits the levels with the peer's tone from those of a tone
// that must be absent. The ends are power ratios to an ideal tone; the
// rest is in dB.
type Threshold struct {
	PresentMin   float64 `json:"presentMin"`
	AbsentMax    float64 `json:"absentMax"`
	MidpointDb   float64 `json:"midpointDb"`
	MarginLowDb  float64 `json:"marginLowDb"`
	MarginHighDb float64 `json:"marginHighDb"`
	GapDb        float64 `json:"gapDb"`
}

// Interval is an accepted range.
type Interval struct {
	Lo float64 `json:"lo"`
	Hi float64 `json:"hi"`
}

// AnchorGaps is the anchor gap threshold of clean calls and of each
// injection.
type AnchorGaps struct {
	Clean     AnchorGap `json:"clean"`
	PortBlock AnchorGap `json:"port-block"`
	StopRelay AnchorGap `json:"stop-relay"`
}

// AnchorGap is a threshold, the largest gap behind it and how many of the
// calibration runs the clean threshold alone would have voided.
type AnchorGap struct {
	ThresholdMs    float64 `json:"thresholdMs"`
	MaxMs          float64 `json:"maxMs"`
	CleanOnlyVoids int     `json:"cleanOnlyVoids"`
}

// PerInjection is one value for each injection.
type PerInjection struct {
	PortBlock float64 `json:"port-block"`
	StopRelay float64 `json:"stop-relay"`
}

// Distribution summarizes calibration samples.
type Distribution struct {
	N        int     `json:"n"`
	MinMs    float64 `json:"minMs"`
	MedianMs float64 `json:"medianMs"`
	MaxMs    float64 `json:"maxMs"`
}

// Note is a finding and its source.
type Note struct {
	Result string `json:"result"`
	Source string `json:"source"`
}

// HostLoad is the host load the batch ran under.
type HostLoad struct {
	CPUSomeAvg10 Interval `json:"cpuSomeAvg10"`
	LoadAvg1     Interval `json:"loadAvg1"`
	Containers   Interval `json:"containers"`
}

// Runner is a machine a batch ran on.
type Runner struct {
	Kernel string `json:"kernel"`
	CPU    string `json:"cpu"`
}

// Provenance says where the value at Key, a JSON path, comes from: its
// class, the data, the statistic and the margin.
type Provenance struct {
	Key       string `json:"key"`
	Class     string `json:"class"`
	Data      string `json:"data"`
	Statistic string `json:"statistic"`
	Margin    string `json:"margin"`
}

// Chrony is when a VM's chrony counts as converged, and how long to wait.
type Chrony struct {
	RefID          string  `json:"refID"`
	Leap           string  `json:"leap"`
	MaxSkewPpm     float64 `json:"maxSkewPpm"`
	MaxSystemTimeS float64 `json:"maxSystemTimeS"`
	IntervalS      float64 `json:"intervalS"`
	MaxWaitS       float64 `json:"maxWaitS"`
}

// Kernel is the declared kernel state of the lab hosts.
type Kernel struct {
	ExpectedTainted int               `json:"expectedTainted"`
	ExpectedRelease map[string]string `json:"expectedRelease"`
}

// Batch returns the batch that serves env.
func (p Params) Batch(env string) (Batch, error) {
	for _, b := range p.Batches {
		if slices.Contains(b.Environments, env) {
			return b, nil
		}
	}
	return Batch{}, fmt.Errorf("oracle: no batch for environment %q", env)
}

// InjectionWidthLimit is the limit on injection width in env: its batch's
// own, or limits.injectionWidthMs.
func (p Params) InjectionWidthLimit(env string) (float64, error) {
	b, err := p.Batch(env)
	if err != nil {
		return 0, err
	}
	return b.widthLimit(p.Limits), nil
}

// BatchPjmedia returns the pjmedia settings in effect in batch b: its
// own, or p's top-level ones.
func (p Params) BatchPjmedia(b Batch) Pjmedia {
	if b.Pjmedia != nil {
		return *b.Pjmedia
	}
	return p.Pjmedia
}

// widthLimit is b's own injection width limit, or l's.
func (b Batch) widthLimit(l Limits) float64 {
	if b.InjectionWidthLimitMs != nil {
		return *b.InjectionWidthLimitMs
	}
	return l.InjectionWidthMs
}

// checkBatches reports batches that are unknown, repeated, serve other
// environments or carry another environment's keys.
func checkBatches(bs []Batch) error {
	var errs []error
	add := func(i int, format string, a ...any) {
		errs = append(errs, fmt.Errorf("batches[%d]: "+format, append([]any{i}, a...)...))
	}
	if len(bs) == 0 {
		errs = append(errs, errors.New("batches: empty"))
	}
	seen := map[string]bool{}
	for i, b := range bs {
		envs, ok := batchEnvironments[b.Name]
		switch {
		case !ok:
			add(i, "unknown batch %q", b.Name)
		case seen[b.Name]:
			add(i, "batch %q appears twice", b.Name)
		case !slices.Equal(b.Environments, envs):
			add(i, "%s serves %q, want %q", b.Name, b.Environments, envs)
		}
		seen[b.Name] = true
		g0b := map[string]bool{
			"epsilonRelMs":     b.EpsilonRelMs != nil,
			"r":                b.R != nil,
			"chrony":           b.Chrony != nil,
			"stealThreshold":   b.StealThreshold != nil,
			"clockAssumptions": len(b.ClockAssumptions) > 0,
			"kernel":           b.Kernel != nil,
		}
		for _, key := range slices.Sorted(maps.Keys(g0b)) {
			switch has := g0b[key]; {
			case has && b.Name != "g0b":
				add(i, "%s: only the g0b batch has it", key)
			case !has && b.Name == "g0b":
				add(i, "%s: missing in the g0b batch", key)
			}
		}
		if b.Name == "g0a-podman" && (b.HostState.CTRules || b.HostState.NATChain) {
			add(i, "g0a-podman needs a netns without ct rules or a NAT chain")
		}
	}
	return errors.Join(errs...)
}
