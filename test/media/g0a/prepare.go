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
	"encoding/json"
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
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

const sampleRate = 8000

// RunIDFile holds the ID of the run that claimed a run directory.
const RunIDFile = "run-id"

// CallFile holds the call of a run directory, for an analysis of the
// directory alone.
const CallFile = "call.json"

// callJSON is a Call in CallFile.
type callJSON struct {
	Caller   string `json:"caller"`
	Callee   string `json:"callee"`
	Duration string `json:"duration"`
}

// ReadCall returns the call of run directory dir.
func ReadCall(dir string) (Call, error) {
	b, err := os.ReadFile(filepath.Join(dir, CallFile))
	if err != nil {
		return Call{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var j callJSON
	if err := dec.Decode(&j); err != nil {
		return Call{}, fmt.Errorf("%s: %w", CallFile, err)
	}
	d, err := time.ParseDuration(j.Duration)
	if err != nil || j.Caller == "" || j.Callee == "" {
		return Call{}, fmt.Errorf("%s: no caller, callee or duration in %s", CallFile, b)
	}
	return Call{j.Caller, j.Callee, d}, nil
}

// Tone is the test tone of a run: its amplitude and how many equally
// spaced phases a seed picks from.
type Tone struct{ Amplitude, Phases int }

// DefaultTone is the tone of smoke runs and the starting point of a
// calibration.
var DefaultTone = Tone{Amplitude: ToneAmplitude, Phases: 32}

// OracleTone returns the tone of p, which baselines play.
func OracleTone(p oracle.Params) Tone {
	return Tone{Amplitude: p.Tone.Amplitude, Phases: p.Tone.Phases}
}

// Prepare is PrepareTone with DefaultTone.
func Prepare(dir, runID string, t topology.Topology, c Call, seed uint64, runtime string) error {
	return PrepareTone(dir, runID, t, c, seed, DefaultTone, runtime)
}

// PrepareTone claims a run directory for run runID and lays it out: the
// Kamailio config, each UA's play file of tone tn at the phase seed picks
// and the empty output directories, which anyone may write to when the
// runtime is docker. The directory must be missing or empty; of runs that
// find it so at once, only one claims it.
func PrepareTone(dir, runID string, t topology.Topology, c Call, seed uint64, tn Tone, runtime string) error {
	if _, err := PlaySpec(t, c.Caller, c, seed, tn); err != nil {
		return err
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
	for _, d := range []string{"kamailio", "capture", "logs"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return err
		}
	}
	if err := LayOutUAs(dir, t, c, seed, tn, runtime); err != nil {
		return err
	}
	b, err := json.Marshal(callJSON{c.Caller, c.Callee, c.Duration.String()})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, CallFile), append(b, '\n'), 0o644); err != nil {
		return err
	}
	// The chart's Kamailio of a G2 run has its own config.
	if t.G2 {
		return nil
	}
	var sets bytes.Buffer
	if err := kamailiocfg.WriteSets(&sets, t); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, G0Cfg), kamailio.G0, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "kamailio/g0-sets.cfg"), sets.Bytes(), 0o644); err != nil {
		return err
	}
	if err := WriteVariant(dir, kamailiocfg.Variant{}); err != nil {
		return err
	}
	return nil
}

// LayOutUAs makes the in and out directories of c's UAs in run directory
// dir and writes their play files.
func LayOutUAs(dir string, t topology.Topology, c Call, seed uint64, tn Tone, runtime string) error {
	for _, ua := range []string{c.Caller, c.Callee} {
		s, err := PlaySpec(t, ua, c, seed, tn)
		if err != nil {
			return err
		}
		for _, d := range []string{"in", "out"} {
			if err := os.MkdirAll(filepath.Join(dir, ua, d), 0o755); err != nil {
				return err
			}
		}
		// Rootful docker has no keep-id: the UAs write as uid 10001. The
		// sticky bit keeps other users from replacing what they wrote.
		if runtime == "docker" {
			if err := os.Chmod(filepath.Join(dir, ua, "out"), 0o777|os.ModeSticky); err != nil {
				return err
			}
		}
		if err := wav.Write(filepath.Join(dir, ua, "in/tone.wav"), sampleRate, playfile.Build(s)); err != nil {
			return err
		}
	}
	return nil
}

// WriteVariant writes the Kamailio config of variant v to run directory dir.
func WriteVariant(dir string, v kamailiocfg.Variant) error {
	var b bytes.Buffer
	if err := kamailiocfg.WriteVariant(&b, v); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "kamailio/g0-variant.cfg"), b.Bytes(), 0o644)
}

// WriteMix rewrites the play file of c's callee in run directory dir with
// m mixed in, of tone tn at the phase seed picks.
func WriteMix(dir string, t topology.Topology, c Call, m playfile.Mix, seed uint64, tn Tone) error {
	s, err := MixedSpec(t, c, m, seed, tn)
	if err != nil {
		return err
	}
	return wav.Write(filepath.Join(dir, c.Callee, "in/tone.wav"), sampleRate, playfile.Build(s))
}

// MixedSpec returns the play file of c's callee with m mixed in, as
// WriteMix writes it.
func MixedSpec(t topology.Topology, c Call, m playfile.Mix, seed uint64, tn Tone) (playfile.Spec, error) {
	s, err := PlaySpec(t, c.Callee, c, seed, tn)
	s.Mix = &m
	return s, err
}

// PlaySpec returns the play file of ua, the caller or callee of c: ua's
// tone at tn's amplitude and phase 2*pi*(seed mod n)/n, n tn's phases.
func PlaySpec(t topology.Topology, ua string, c Call, seed uint64, tn Tone) (playfile.Spec, error) {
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
	if tn.Amplitude < 1 || tn.Amplitude > math.MaxInt16 {
		return playfile.Spec{}, fmt.Errorf("tone amplitude %d is not from 1 to 32767", tn.Amplitude)
	}
	if tn.Phases < 1 {
		return playfile.Spec{}, fmt.Errorf("tone phase count %d is under 1", tn.Phases)
	}
	n := uint64(tn.Phases)
	return playfile.Spec{
		UA:        ua,
		Freq:      tone.Frequencies[u.Tone],
		Amplitude: tn.Amplitude,
		Phase:     2 * math.Pi * float64(seed%n) / float64(n),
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
