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
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// Missed judges x04-missed on missed.txt, where the driver names what the
// product did not do within the driver's limit, or returns false when
// there is none. Such a state of the cluster fails it. So does a call
// step that sipua says was refused or not answered; one without such a
// record voids it, as the UA may not have sent it. A state or an answer
// that did not come while the driver may have stalled voids it too.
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
	stall, windows := missedInStall(dir)
	diff, _ := clockDiff(dir)
	for line := range strings.Lines(string(b)) {
		what, why, _ := strings.Cut(strings.TrimSpace(line), ": ")
		cut := !strings.HasSuffix(line, "\n") // maybe within the limit
		stalled := stall != "" && (cut || ranOut.MatchString(why))
		switch f := strings.Fields(what); {
		case what == "cluster" && stalled:
			voids = append(voids, why+", but "+stall)
		case what == "cluster" && why != "":
			fails = append(fails, why)
		case len(f) == 3 && f[0] == "call":
			step, err := readStep(dir, f[1], f[2])
			result := step.Result
			switch {
			case stalled && strings.HasPrefix(result, "SIP/2.0 408") && step.in(windows, diff):
				voids = append(voids, fmt.Sprintf("%s: %s, but %s, or within the %v that the clocks may differ", why, result, stall, diff))
			case strings.HasPrefix(result, "SIP/2.0 ") && !strings.HasPrefix(result, "SIP/2.0 2"):
				fails = append(fails, fmt.Sprintf("%s: %s", why, result))
			default:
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

// ranOut matches a reason of the driver that names its limit.
var ranOut = regexp.MustCompile(` (within|after) \d+ s$`)

// missedInStall says why the time between the start of the row that the
// driver missed and its limit may hold a stall of the driver, or "", and
// gives the stalls it knows. wait_for writes "not within" when it has
// waited for all of the limit.
func missedInStall(dir string) (string, []lab.Window) {
	steps, at, _ := stepTimes(dir) // a broken row line leaves an earlier start
	end := slices.IndexFunc(steps, func(s string) bool { return strings.HasPrefix(s, "missed ") }) - 1
	begin := end
	for begin >= 0 && !strings.HasPrefix(steps[begin], "row ") {
		begin--
	}
	switch {
	case begin < 0:
		return "steps.txt does not show when the driver began to wait", nil
	case !strings.HasPrefix(steps[end], "not within "):
		return "steps.txt does not show that the driver waited that long", nil
	}
	stalls, err := Stalls(filepath.Join(dir, "heartbeat.txt"), at[end])
	if err != nil {
		return "the driver's stalls are not known", nil
	}
	stalls = slices.DeleteFunc(stalls, func(w lab.Window) bool { return !w.From.Before(at[end]) || !w.To.After(at[begin]) })
	if len(stalls) == 0 {
		return "", nil
	}
	return "the driver may have stalled meanwhile", stalls
}

// A callStep is a line of a UA's steps.jsonl.
type callStep struct {
	ID, Result string
	Start, End time.Time
}

// maxClockDiff is assumed when clocks.txt does not tell.
const maxClockDiff = time.Second

// clockDiff is the most that the clock of a UA's VM, which times its
// steps, and the host's, which times the beats, may differ. Each line of
// clocks.txt has the VM's IP and its time between two of the host's, from
// row 0 or the exit. A line that took ssh longer than maxClockDiff counts
// only with what it shows for certain. known is whether both VMs have a
// line of row 0 and one of the exit.
func clockDiff(dir string) (diff time.Duration, known bool) {
	b, err := os.ReadFile(filepath.Join(dir, "clocks.txt"))
	if err != nil {
		return maxClockDiff, false
	}
	lines := map[string]int{}
	for l := range strings.Lines(string(b)) {
		var ip string
		var before, vm, after int64
		if n, err := fmt.Sscanf(l, "%s %d %d %d\n", &ip, &before, &vm, &after); err != nil || n != 4 || after < before {
			continue
		}
		if time.Duration(after-before) > maxClockDiff {
			diff = max(diff, time.Duration(before-vm), time.Duration(vm-after))
			continue
		}
		lines[ip]++
		diff = max(diff, time.Duration(vm-before), time.Duration(after-vm))
	}
	if lines["10.78.0.21"] < 2 || lines["10.78.0.22"] < 2 {
		return max(diff, maxClockDiff), false
	}
	return diff, true
}

// in reports whether s may have run in one of the stalls, when its clock
// and theirs differ by up to diff. It may if there are none, as then they
// are not known, or if s has no end.
func (s callStep) in(stalls []lab.Window, diff time.Duration) bool {
	return len(stalls) == 0 || s.End.IsZero() || slices.ContainsFunc(stalls, func(w lab.Window) bool {
		return w.From.Before(s.End.Add(diff)) && w.To.After(s.Start.Add(-diff))
	})
}

// readStep returns step id of the steps.jsonl of UA name, or an empty one
// when it has none.
func readStep(dir, name, id string) (callStep, error) {
	f, err := os.Open(filepath.Join(dir, "ua", name, "steps.jsonl"))
	if err != nil {
		return callStep{}, errors.Unwrap(err) // without the path
	}
	defer func() { _ = f.Close() }() // read-only
	for s := bufio.NewScanner(f); s.Scan(); {
		var step callStep
		if err := json.Unmarshal(s.Bytes(), &step); err == nil && step.ID == id {
			return step, nil
		}
	}
	return callStep{}, nil
}
