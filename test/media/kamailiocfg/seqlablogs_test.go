//go:build g0a && linux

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

package kamailiocfg_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// stamp is the time as the container runtime writes it in its logs.
func stamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z") }

// seqSlot is a run of the plan, which test/e2e/g3/x03study writes.
type seqSlot struct {
	Slot       string `json:"slot"`
	Sequence   int    `json:"sequence"`
	Kind       string `json:"kind"`
	TimingSeed string `json:"timing_seed"`
	n          int    // the number in Slot, from 1 on
}

// parse sets n and returns the seed, and what slot.json says of the run,
// which x03study compares with its plan.
func (slot *seqSlot) parse() (seed uint64, file []byte, err error) {
	var sequence int
	if _, err := fmt.Sscanf(slot.Slot, "s%d-r%d", &sequence, &slot.n); err != nil || sequence != slot.Sequence {
		return 0, nil, fmt.Errorf("slot %+v is not of its sequence: %v", *slot, err)
	}
	if seed, err = strconv.ParseUint(slot.TimingSeed, 10, 64); err != nil {
		return 0, nil, err
	}
	file, err = json.Marshal(map[string]string{"slot": slot.Slot, "kind": slot.Kind, "timing_seed": strconv.FormatUint(seed, 10)})
	return seed, append(file, '\n'), err
}

func TestSeqSlot(t *testing.T) {
	var slot seqSlot
	if err := json.Unmarshal([]byte(`{"slot": "s06-r012", "sequence": 6, "kind": "api-restored", "timing_seed": "18446744073709551615", "facts": []}`), &slot); err != nil {
		t.Fatal(err)
	}
	seed, file, err := slot.parse()
	want := `{"kind":"api-restored","slot":"s06-r012","timing_seed":"18446744073709551615"}` + "\n"
	if err != nil || seed != 1<<64-1 || slot.n != 12 || string(file) != want {
		t.Errorf("parse: seed %d, run %d, %s, %v; want %s", seed, slot.n, file, err, want)
	}
	for _, bad := range []seqSlot{{Slot: "s06-r001", Sequence: 7, TimingSeed: "1"}, {Slot: "x", TimingSeed: "1"}, {Slot: "s06-r001", Sequence: 6}} {
		if _, _, err := bad.parse(); err == nil {
			t.Errorf("parse took %+v", bad)
		}
	}
}

// withCommands returns the lines of executor.log and kamailio.log by time:
// the containers' own, and from ctl.log the executor's commands and
// Kamailio's replies.
func withCommands(executor, kamailio []string, ctl string) map[string][]string {
	executor, kamailio = slices.Clone(executor), slices.Clone(kamailio)
	for l := range strings.Lines(ctl) {
		if _, what, _ := strings.Cut(l, " "); strings.HasPrefix(what, "<") {
			kamailio = append(kamailio, l)
		} else {
			executor = append(executor, l)
		}
	}
	slices.Sort(executor)
	slices.Sort(kamailio)
	return map[string][]string{"executor.log": executor, "kamailio.log": kamailio}
}

func TestWithCommands(t *testing.T) {
	got := withCommands([]string{"2 refused\n"}, []string{"5 end\n"}, "1 > a\n3 > b\n3 # judged\n4 < b: Ok\n")
	want := map[string][]string{"executor.log": {"1 > a\n", "2 refused\n", "3 # judged\n", "3 > b\n"}, "kamailio.log": {"4 < b: Ok\n", "5 end\n"}}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("withCommands: %q, want %q", got, want)
	}
}

// errorLine has one of the levels from ERROR up of Kamailio's dprint.c.
var errorLine = regexp.MustCompile(` (ERROR|CRITICAL|BUG|ALERT): `)

// errorLines are the errors in Kamailio's log, but for those of its start
// from the line of time started on: it logs that no set is the default.
func errorLines(log []string, started string) []string {
	var errs []string
	starts := false
	for _, l := range log {
		at, _, _ := strings.Cut(l, " ")
		if started != "" && at >= started {
			starts, started = true, ""
		}
		if starts {
			starts = !strings.Contains(l, "G2-READY")
			continue
		}
		if errorLine.MatchString(l) {
			errs = append(errs, l)
		}
	}
	return errs
}

func TestErrorLines(t *testing.T) {
	log := []string{"1 x ERROR: a", "2 x INFO: b", "3 x BUG: old", "4 x ERROR: no default", "5 x G2-READY", "6 x CRITICAL: c", "7 x ALERT: d"}
	for started, want := range map[string]string{
		"":  "1 x ERROR: a 3 x BUG: old 4 x ERROR: no default 6 x CRITICAL: c 7 x ALERT: d",
		"4": "1 x ERROR: a 3 x BUG: old 6 x CRITICAL: c 7 x ALERT: d",
	} {
		if got := strings.Join(errorLines(log, started), " "); got != want {
			t.Errorf("started at %q: %q, want %q", started, got, want)
		}
	}
}
