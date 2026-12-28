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

package sip

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// ReadM08 judges M08 as ReadM13 does M13.
func ReadM08(dir, sha, env string) ([]g1.Observation, []string, error) {
	r, err := ReadBeside(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	obs, notes := M08(r)
	return obs, notes, nil
}

// ReadM14 judges the variant of M14 that the run's one call has the name of,
// as ReadM13 does M13.
func ReadM14(dir, sha, env string) ([]g1.Observation, []string, error) {
	r, err := ReadBeside(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	variant := ""
	if len(r.Calls) == 1 {
		variant = r.Calls[0].Name
	}
	obs, notes := M14(r, variant)
	return obs, notes, nil
}

// ReadBeside reads the run of a case whose calls come and go beside that
// of ua-a and ua-b. sipcase left call NAME, from ua-c to ua-d, in
// calls/NAME of dir. capture/backend.pcap and capture/gate.pcap are of the
// gate of the relay that carried the call of ua-a.
func ReadBeside(dir, sha, env string) (BesideRun, error) {
	run, err := ReadRun(dir, sha, env)
	if err != nil {
		return BesideRun{}, err
	}
	r := BesideRun{Run: run}
	mask := func(err error) error {
		if err == nil {
			return nil
		}
		return errors.New(g0a.MaskText(dir, err.Error()))
	}
	captures := filepath.Join(dir, "capture")
	r.Backend, err = gatefault.CountedBackend(captures)
	r.BackendErr = mask(err)
	r.Gate, err = g2.ReadCapture(captures, "gate.pcap", "gate.pcap.stderr")
	r.GateErr = mask(err)
	if env == "g0b" {
		r.RelayClock = anyClock
		evidence{dir, r.Unread}.read(relayClock, func(path string) (err error) {
			var at []time.Time
			for _, d := range r.Backend {
				for _, m := range d.Messages {
					at = append(at, m.At)
				}
			}
			r.RelayClock, err = clockOff(path, at)
			return err
		})
	}
	calls, err := os.ReadDir(filepath.Join(dir, "calls"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return BesideRun{}, mask(err)
	}
	for _, c := range calls {
		r.Calls = append(r.Calls, readCall(filepath.Join(dir, "calls", c.Name())))
	}
	return r, nil
}

// readCall reads the call from ua-c to ua-d in dir.
func readCall(dir string) BesideCall {
	e := evidence{dir, map[string]string{}}
	c := BesideCall{Name: filepath.Base(dir), A: e.ua("ua-c"), B: e.ua("ua-d")}
	e.read("ua-c/out/steps.jsonl", func(path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		line, _, _ := strings.Cut(string(b), "\n")
		var step struct{ CallID string }
		err = json.Unmarshal([]byte(line), &step)
		c.ID = step.CallID
		if c.ID == "" {
			err = cmp.Or(err, errors.New("no Call-ID in its first step"))
		}
		return err
	})
	for name, why := range e.unread {
		c.Unread = append(c.Unread, name+": "+why)
	}
	slices.Sort(c.Unread)
	return c
}
