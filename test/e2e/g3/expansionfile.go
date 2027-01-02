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

package g3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ExpansionFile is what cmd/expansion writes: the steps of adding a relay,
// the probe calls of the run and the longest gaps of its call.
type ExpansionFile struct {
	Expansion
	Probes []Probe `json:"probes,omitempty"`
	Gaps   []Gap   `json:"gaps,omitempty"`
}

// ReadCalls adds the probe calls in dir to e if media, the address of the
// added relay, is not nil, and the gaps of the call in dir/call if call is
// not empty. With an error, e has what could be read.
func (e *ExpansionFile) ReadCalls(dir string, media *Media, call string) error {
	var perr, gerr error
	if media != nil {
		e.Probes, perr = ReadProbes(dir)
		e.AddProbes(e.Probes, *media)
	}
	switch {
	case call == "":
	case e.Accepted.IsZero():
		gerr = errors.New("no gaps of the call: the watches do not show the request")
	default:
		e.Gaps, gerr = CallGaps(filepath.Join(dir, call), e.Accepted)
	}
	return errors.Join(perr, gerr)
}

// CheckExpansion fails unless expansion.json of the B01 or B02 run in dir,
// which has the name of its arm, is what cmd/expansion writes for the watches
// and the UAs' logs in dir.
func CheckExpansion(dir string) error {
	var e ExpansionFile
	var err error
	switch arm := filepath.Base(dir); arm {
	case "dra":
		e.Expansion, err = ReadExpansion(dir, "relay-3")
	case "baseline":
		e.Expansion, err = ReadBaselineExpansion(dir, "relay-3")
	case "kubevoip-widen", "kubevoip-replicas":
		e.Expansion, err = ReadKubeVoIPExpansion(dir, "relay", 2)
	default:
		err = fmt.Errorf("%s: no arm %q", dir, arm)
	}
	if err != nil {
		return err
	}
	// The driver writes no added-media when the relay got no ports.
	var media *Media
	switch b, err := os.ReadFile(filepath.Join(dir, "added-media")); {
	case err == nil:
		m, err := ParseMedia(strings.TrimSpace(string(b)))
		if err != nil {
			return err
		}
		media = &m
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	rerr := e.ReadCalls(dir, media, "call")
	want, err := json.Marshal(e)
	if err != nil {
		return err
	}
	got, err := os.ReadFile(filepath.Join(dir, "expansion.json"))
	if err == nil && !bytes.Equal(got, append(want, '\n')) {
		err = errors.Join(fmt.Errorf("%s: expansion.json is not what the run's other files give", dir), rerr)
	}
	return err
}
