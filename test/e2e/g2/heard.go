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

package g2

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// recordSlack is how much shorter than its call a recording may be.
const recordSlack = 2 * time.Second

// Heard returns an error unless each UA of call c in t recorded the
// other's tone and not its own, as G0a checks a recording, for the call's
// duration less recordSlack. The UAs' recordings are in dir, laid out by
// g0a.LayOutUAs. The error is a g0a.ErrFaintOwnTone only when nothing else
// is wrong with them.
func Heard(dir string, t topology.Topology, c g0a.Call) error {
	var errs, faint []error
	for _, p := range [][2]string{{c.Caller, c.Callee}, {c.Callee, c.Caller}} {
		if err := HeardBy(dir, t, p[0], p[1], c.Duration); errors.Is(err, g0a.ErrFaintOwnTone) {
			faint = append(faint, err)
		} else {
			errs = append(errs, err)
		}
	}
	return cmp.Or(errors.Join(errs...), errors.Join(faint...))
}

// ErrNoRecording marks a recording that is missing or cut.
var ErrNoRecording = errors.New("no recording")

// HeardBy is Heard for the recording of ua alone, in a call of duration d
// with peer.
func HeardBy(dir string, t topology.Topology, ua, peer string, d time.Duration) error {
	return HeardUntil(dir, t, ua, peer, d, time.Time{})
}

// HeardUntil is HeardBy for what ua recorded before end, when its peer hung
// up: ua records silence until the BYE reaches it. A zero end leaves out
// nothing.
func HeardUntil(dir string, t topology.Topology, ua, peer string, d time.Duration, end time.Time) error {
	own, err := t.UA(ua)
	other, perr := t.UA(peer)
	info, s, rerr := wav.Read(filepath.Join(dir, ua, "out", filepath.Base(g0a.RecFile)))
	if rerr == nil {
		rerr = wav.CheckPJMedia(info)
	}
	if rerr == nil && !end.IsZero() {
		var w0 time.Time
		if w0, _, rerr = playback(filepath.Join(dir, ua, "out"), end); rerr == nil {
			s = s[:min(len(s), max(0, samples(end.Sub(w0), int(info.SampleRate))))]
		}
	}
	if rerr != nil {
		rerr = fmt.Errorf("%w: %w", ErrNoRecording, rerr)
	}
	if err = errors.Join(err, perr, rerr); err == nil {
		err = g0a.CheckTone(s, tone.Frequencies[other.Tone], tone.Frequencies[own.Tone], g0a.ToneAmplitude)
	}
	if err == nil || errors.Is(err, g0a.ErrFaintOwnTone) {
		if n := time.Duration(len(s)) * time.Second / time.Duration(info.SampleRate); n < d-recordSlack {
			err = fmt.Errorf("recorded %v of a %v call", n, d)
		}
	}
	if err != nil {
		return fmt.Errorf("%s does not hear %s: %w", ua, peer, err)
	}
	return nil
}
