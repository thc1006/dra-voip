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

package receiver

import (
	"crypto/sha256"
	"fmt"
	"os"

	"github.com/thc1006/dra-voip/test/media/wav"
)

// A Report is what Grade found.
type Report struct {
	Verdict string         `json:"verdict"`
	Plan    string         `json:"plan_sha256"`
	WAV     string         `json:"wav_sha256"`
	Frames  map[string]int `json:"frames"` // by what was heard
	Spans   []span         `json:"spans"`
	Turns   []result       `json:"turns"`
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Grade grades the recording at wavPath by the plan at planPath, which has to
// cover all of it.
func Grade(planPath, wavPath string) (Report, error) {
	b, err := os.ReadFile(planPath)
	if err != nil {
		return Report{}, err
	}
	p, err := parsePlan(b)
	if err != nil {
		return Report{}, fmt.Errorf("%s: %w", planPath, err)
	}
	info, samples, err := wav.Read(wavPath)
	if err != nil {
		return Report{}, err
	}
	if end := p.Turns[len(p.Turns)-1].End; info.SampleRate != rate || len(samples) != end {
		return Report{}, fmt.Errorf("%s has %d samples at %d Hz, the plan %d at %d Hz", wavPath, len(samples), info.SampleRate, end, rate)
	}
	recording, err := os.ReadFile(wavPath)
	if err != nil {
		return Report{}, err
	}
	r := Report{Plan: digest(b), WAV: digest(recording), Frames: map[string]int{}}
	frames, spans := listen(samples)
	for _, h := range frames {
		r.Frames[h.name]++
	}
	r.Spans = spans
	r.Verdict, r.Turns = grade(p, frames)
	return r, nil
}
