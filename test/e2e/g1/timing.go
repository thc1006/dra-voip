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

package g1

import "time"

// Timing is the seconds a variant took in each phase: the cluster's setup,
// the case's run, the judge with the logs it reads and the run.json, and
// the cleanup. A phase that a failure cut short has the seconds until it,
// and the phases between it and the cleanup have none.
type Timing struct {
	Variant        string  `json:"variant"`
	SetupSeconds   float64 `json:"setupSeconds"`
	RunSeconds     float64 `json:"runSeconds"`
	JudgeSeconds   float64 `json:"judgeSeconds"`
	CleanupSeconds float64 `json:"cleanupSeconds"`
}

// stopwatch times the phases of a Timing in order; each lap ends one.
type stopwatch struct {
	t     *Timing
	last  time.Time
	phase int
}

func startStopwatch(t *Timing) *stopwatch {
	return &stopwatch{t: t, last: time.Now()}
}

func (w *stopwatch) lap() {
	now := time.Now()
	phases := []*float64{&w.t.SetupSeconds, &w.t.RunSeconds, &w.t.JudgeSeconds, &w.t.CleanupSeconds}
	*phases[w.phase] = now.Sub(w.last).Seconds()
	w.phase, w.last = w.phase+1, now
}

// stopRun ends the phase a failure cut short, if any, and skips to the
// cleanup.
func (w *stopwatch) stopRun() {
	if w.phase < 3 {
		w.lap()
		w.phase = 3
	}
}
