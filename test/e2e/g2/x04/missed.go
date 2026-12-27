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

package x04

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// Missed judges x04-missed on missed.txt, where the driver names what the
// product did not do within the driver's limit, or returns false when
// there is none. Such a state of the cluster fails it. So does a call
// step that sipua says was refused or not answered; one without such a
// record voids it, as the UA may not have sent it.
func Missed(dir string) (g1.Observation, bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, "missed.txt"))
	if errors.Is(err, fs.ErrNotExist) {
		return g1.Observation{}, false, nil
	}
	if err != nil {
		return g1.Observation{}, true, err
	}
	var fails, voids []string
	if !bytes.HasSuffix(b, []byte("\n")) {
		voids = append(voids, "missed.txt is empty or ends within a line")
	}
	for line := range strings.Lines(string(b)) {
		what, why, _ := strings.Cut(strings.TrimSpace(line), ": ")
		switch f := strings.Fields(what); {
		case what == "cluster" && why != "":
			fails = append(fails, why)
		case len(f) == 3 && f[0] == "call":
			result, err := stepResult(dir, f[1], f[2])
			if strings.HasPrefix(result, "SIP/2.0 ") && !strings.HasPrefix(result, "SIP/2.0 2") {
				fails = append(fails, fmt.Sprintf("%s: %s", why, result))
			} else {
				voids = append(voids, fmt.Sprintf("%s, and %s's %s ended with %q, error %v", why, f[1], f[2], result, err))
			}
		default:
			voids = append(voids, fmt.Sprintf("missed.txt: %q names nothing known", line))
		}
	}
	return g1.NewObservation("x04-missed", fails, voids), true, nil
}

// missedRow returns x04-missed for a run whose driver missed a step, and
// nothing for another run. When topology does not hold, that may be why,
// so a fail is void.
func missedRow(dir string, topology g1.Observation) []g1.Observation {
	o, ok, err := Missed(dir)
	switch {
	case !ok:
		return nil
	case err != nil:
		o = g1.NewObservation("x04-missed", nil, []string{g0a.MaskText(dir, err.Error())})
	case o.Result == "fail" && topology.Result != "holds":
		o = g1.NewObservation("x04-missed", nil, []string{fmt.Sprintf("x04-topology does not hold beside %v", o.Reasons)})
	}
	return []g1.Observation{o}
}

// stepResult returns the result of step id in the steps.jsonl of UA name,
// or "" when it has none.
func stepResult(dir, name, id string) (string, error) {
	f, err := os.Open(filepath.Join(dir, "ua", name, "steps.jsonl"))
	if err != nil {
		return "", errors.Unwrap(err) // without the path
	}
	defer func() { _ = f.Close() }() // read-only
	for s := bufio.NewScanner(f); s.Scan(); {
		var step struct{ ID, Result string }
		if err := json.Unmarshal(s.Bytes(), &step); err == nil && step.ID == id {
			return step.Result, nil
		}
	}
	return "", nil
}
