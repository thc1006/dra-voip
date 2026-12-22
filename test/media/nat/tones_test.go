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

package nat_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

var dropCount = regexp.MustCompile(`counter packets ([0-9]+) bytes [0-9]+ drop`)

// toneErrs judges the tone checks of a call from ua-a behind the NAT to
// ua-b. ua-a hears ua-b only while its return path works, and then from
// the call's start. With drop, its recording must be fine, its tone too
// quiet, and the NAT's drop rule in nat/ruleset-end.txt must have counted
// packets.
func toneErrs(dir string, checks []g0a.Check, drop bool) []error {
	found := map[string]error{}
	for _, ch := range checks {
		found[ch.Name] = ch.Err
	}
	var errs []error
	for _, name := range []string{"ua-a recording", "ua-a tone", "ua-a tone start", "ua-b tone"} {
		if _, ok := found[name]; !ok {
			errs = append(errs, fmt.Errorf("no %s check", name))
		}
	}
	if err := found["ua-b tone"]; err != nil {
		errs = append(errs, fmt.Errorf("ua-b tone: %w", err))
	}
	toneErr := found["ua-a tone"]
	if !drop {
		if toneErr != nil {
			errs = append(errs, fmt.Errorf("ua-a tone: %w", toneErr))
		}
		if err := found["ua-a tone start"]; err != nil {
			errs = append(errs, fmt.Errorf("ua-a tone start: %w", err))
		}
		return errs
	}
	if err := found["ua-a recording"]; err != nil {
		errs = append(errs, fmt.Errorf("ua-a recording: %w", err))
	}
	if toneErr == nil || !strings.Contains(toneErr.Error(), "under the floor") {
		errs = append(errs, fmt.Errorf("ua-a tone: %v; want it under the floor with the return dropped", toneErr))
	}
	b, err := os.ReadFile(filepath.Join(dir, "nat/ruleset-end.txt"))
	m := dropCount.FindSubmatch(b)
	if err == nil && m == nil {
		err = errors.New("no drop counter")
	}
	if err == nil {
		if n, _ := strconv.Atoi(string(m[1])); n == 0 {
			err = errors.New("the drop rule counted no packets")
		}
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("nat/ruleset-end.txt: %w", err))
	}
	return errs
}

func TestToneErrs(t *testing.T) {
	top := topology.G0a()
	a, _ := top.UA("ua-a")
	b, _ := top.UA("ua-b")
	silence := make([]int16, 3*8000)
	aTone := tone.Sine(tone.Frequencies[a.Tone], g0a.ToneAmplitude, 0, 8000, len(silence))
	bTone := tone.Sine(tone.Frequencies[b.Tone], g0a.ToneAmplitude, 0, 8000, len(silence))
	ruleset := func(packets string) string {
		return "table ip dravoip_nat {\n\tchain inbound {\n\t\tip daddr 10.77.11.21 udp dport 4000 counter packets " +
			packets + " bytes 0 drop\n\t}\n}\n"
	}
	counted, zero := ruleset("998"), ruleset("0")
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	for _, tc := range []struct {
		name     string
		uaA, uaB []int16 // what each recorded; nil for no rec.wav
		rules    string  // nat/ruleset-end.txt; "" for none
		without  string  // a check left out
		drop     bool
		quiet    bool   // ua-a's tone start check fails
		want     string // in the first error; "" for none
	}{
		{"return works", bTone, aTone, zero, "", false, false, ""},
		{"return works, ua-a silent", silence, aTone, zero, "", false, false, "ua-a tone: "},
		{"return works, no ua-a tone check", bTone, aTone, zero, "ua-a tone", false, false, "no ua-a tone check"},
		{"return works, quiet start", bTone, aTone, zero, "", false, true, "ua-a tone start: "},
		{"return works, no ua-a tone start check", bTone, aTone, zero, "ua-a tone start", false, false, "no ua-a tone start check"},
		{"return dropped", silence, aTone, counted, "", true, true, ""},
		{"return dropped, no recording", nil, aTone, counted, "", true, true, "ua-a recording: "},
		{"return dropped, ua-a hears ua-b", bTone, aTone, counted, "", true, true, "want it under the floor"},
		{"return dropped, ua-b silent", silence, silence, counted, "", true, true, "ua-b tone: "},
		{"return dropped, nothing counted", silence, aTone, zero, "", true, true, "counted no packets"},
		{"return dropped, no counter", silence, aTone, "table ip dravoip_nat {}\n", "", true, true, "no drop counter"},
		{"return dropped, no ruleset", silence, aTone, "", "", true, true, "ruleset-end.txt: open "},
	} {
		dir := t.TempDir()
		write := func(name string, s []int16) {
			if err := os.MkdirAll(filepath.Join(dir, name, "out"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := wav.Write(filepath.Join(dir, name, "out/rec.wav"), 8000, s); err != nil {
				t.Fatal(err)
			}
		}
		if tc.uaA != nil {
			write("ua-a", tc.uaA)
		}
		if tc.uaB != nil {
			write("ua-b", tc.uaB)
		}
		if tc.rules != "" {
			if err := os.MkdirAll(filepath.Join(dir, "nat"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "nat/ruleset-end.txt"), []byte(tc.rules), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		start := g0a.Check{Name: "ua-a tone start"}
		if tc.quiet {
			start.Err = errors.New("1031 Hz under the floor in 150 of the first 150 stretches of 20 ms")
		}
		checks := append(g0a.Analyze(dir, top, c), start)
		checks = slices.DeleteFunc(checks, func(ch g0a.Check) bool { return ch.Name == tc.without })
		errs := toneErrs(dir, checks, tc.drop)
		switch {
		case tc.want == "" && len(errs) > 0:
			t.Errorf("%s: %v, want no error", tc.name, errs)
		case tc.want != "" && (len(errs) == 0 || !strings.Contains(errs[0].Error(), tc.want)):
			t.Errorf("%s: %v, want first %q", tc.name, errs, tc.want)
		}
	}
}
