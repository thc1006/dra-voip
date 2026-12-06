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

package g0a

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

const sampleRate = 8000

// RunIDFile holds the ID of the run that claimed a run directory.
const RunIDFile = "run-id"

// Prepare claims a run directory for run runID and lays it out: the
// Kamailio config, each UA's play file at the phase seed picks and the
// empty output directories. The directory must be missing or empty; of
// runs that find it so at once, only one claims it.
func Prepare(dir, runID string, t topology.Topology, c Call, seed uint64) error {
	var specs []playfile.Spec
	for _, ua := range []string{c.Caller, c.Callee} {
		s, err := PlaySpec(t, ua, c, seed, ToneAmplitude)
		if err != nil {
			return err
		}
		specs = append(specs, s)
	}
	switch entries, err := os.ReadDir(dir); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case len(entries) > 0:
		return fmt.Errorf("run directory %s is not empty", dir)
	}
	if err := claim(dir, runID); err != nil {
		return err
	}
	for _, d := range []string{"kamailio", "capture", "logs", c.Caller + "/in", c.Caller + "/out", c.Callee + "/in", c.Callee + "/out"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return err
		}
	}
	var sets bytes.Buffer
	if err := kamailiocfg.WriteSets(&sets, t); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "kamailio/g0.cfg"), kamailio.G0, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "kamailio/g0-sets.cfg"), sets.Bytes(), 0o644); err != nil {
		return err
	}
	for _, s := range specs {
		if err := wav.Write(filepath.Join(dir, s.UA, "in/tone.wav"), sampleRate, playfile.Build(s)); err != nil {
			return err
		}
	}
	return nil
}

// tonePhases is how many equally spaced tone phases a seed picks from,
// until a settings file gives the count.
const tonePhases = 32

// PlaySpec returns the play file of ua, the caller or callee of c: ua's
// tone at amplitude amp and phase 2*pi*(seed mod 32)/32.
func PlaySpec(t topology.Topology, ua string, c Call, seed uint64, amp int) (playfile.Spec, error) {
	caller, callee, err := c.check(t)
	if err != nil {
		return playfile.Spec{}, err
	}
	u := caller
	switch ua {
	case c.Caller:
	case c.Callee:
		u = callee
	default:
		return playfile.Spec{}, fmt.Errorf("%s is not in the call from %s to %s", ua, c.Caller, c.Callee)
	}
	if amp < 1 || amp > math.MaxInt16 {
		return playfile.Spec{}, fmt.Errorf("tone amplitude %d is not from 1 to 32767", amp)
	}
	return playfile.Spec{
		UA:        ua,
		Freq:      tone.Frequencies[u.Tone],
		Amplitude: amp,
		Phase:     2 * math.Pi * float64(seed%tonePhases) / tonePhases,
		// Longer than either side of the call, so pjsua never loops it.
		Seconds: int((c.Duration + calleeExtra + 10*time.Second).Seconds()),
	}, nil
}

// Claimed reports whether run runID claimed dir.
func Claimed(dir, runID string) bool {
	b, err := os.ReadFile(filepath.Join(dir, RunIDFile))
	return err == nil && strings.TrimSpace(string(b)) == runID
}

// claim creates dir's run ID file, which only one run can.
func claim(dir, runID string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, RunIDFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("run directory %s is claimed by another run", dir)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, runID)
	return errors.Join(err, f.Close())
}
