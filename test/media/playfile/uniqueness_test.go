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

package playfile_test

import (
	"cmp"
	"os"
	"testing"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// maxRecur80 is the most places at which one 80-sample frame recurs
// within range, measured at amplitude 8192 over 4 and over 32 phases:
// 0 to 2 for tones A to C, 4 for D. A new amplitude that exceeds it is
// reviewed with the candidate oracle file before the bound moves.
const maxRecur80 = 4

// files returns each UA's play file at amp for seconds, and self-test
// 4a's: B's tone with C's from second 5, on which crosstalk is located
// frame by frame.
func files(amp, seconds int) map[string]playfile.Spec {
	f := map[string]playfile.Spec{"4a": {UA: "ua-b", Freq: tone.Frequencies[1], Amplitude: amp, Seconds: seconds, Mix: &playfile.Mix{Freq: tone.Frequencies[2], FromSecond: 5}}}
	for i, ua := range uas {
		f[ua] = playfile.Spec{UA: ua, Freq: tone.Frequencies[i], Amplitude: amp, Seconds: seconds}
	}
	return f
}

// checkUnique runs Uniqueness on each file and wants no recurring
// 160-sample frame, none of either length within 400 samples and no
// 80-sample frame recurring more than maxRecur80 times.
func checkUnique(t *testing.T, specs map[string]playfile.Spec, phases int) {
	t.Helper()
	for name, s := range specs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d160, d80, d400 := playfile.Uniqueness(s, phases)
			if d160 != 0 || d400 != 0 || d80 > maxRecur80 {
				t.Errorf("%d over %d phases: %d, %d, %d; want 0, at most %d, 0", s.Amplitude, phases, d160, d80, d400, maxRecur80)
			}
			t.Logf("an 80-sample frame recurs at most %d times", d80)
		})
	}
}

func TestUniquenessDesignCase(t *testing.T) {
	f := files(8192, 40)
	delete(f, "4a")
	checkUnique(t, f, 4)
}

func TestUniqueness4a(t *testing.T) {
	checkUnique(t, map[string]playfile.Spec{"4a": files(8192, 40)["4a"]}, 4)
}

// TestUniquenessOracle checks the tone of the oracle settings in $ORACLE,
// or of the fixture, at all of its phases, 4a's file included.
func TestUniquenessOracle(t *testing.T) {
	p, _, err := oracle.Load(cmp.Or(os.Getenv("ORACLE"), "../oracle/testdata/oracle-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	checkUnique(t, files(p.Tone.Amplitude, 20), p.Tone.Phases)
}

// TestUniquenessFindsRecurrence feeds a file that repeats: a tone of
// exactly 400 Hz repeats every 20 samples.
func TestUniquenessFindsRecurrence(t *testing.T) {
	d160, d80, d400 := playfile.Uniqueness(playfile.Spec{UA: "ua-a", Freq: 400, Amplitude: 8192, Seconds: 2}, 1)
	if d160 == 0 || d400 == 0 || d80 < 300 {
		t.Errorf("400 Hz: %d, %d, %d; want each found", d160, d80, d400)
	}
}

// TestUniquenessPhases checks that every phase is visited: B's tone has a
// recurring 80-sample frame at some phase of 32 but none at phase 0.
func TestUniquenessPhases(t *testing.T) {
	s := playfile.Spec{UA: "ua-b", Freq: tone.Frequencies[1], Amplitude: 8192, Seconds: 20}
	_, one, _ := playfile.Uniqueness(s, 1)
	_, all, _ := playfile.Uniqueness(s, 32)
	if all <= one {
		t.Errorf("most recurrences %d over 32 phases, %d at phase 0; want more over 32", all, one)
	}
}

// TestUniquenessBound feeds a file that only the 80-sample bound
// refuses: D's tone at amplitude 7250 has no recurring 160-sample frame,
// but an 80-sample frame recurs at more than maxRecur80 places.
func TestUniquenessBound(t *testing.T) {
	d160, d80, _ := playfile.Uniqueness(playfile.Spec{UA: "ua-d", Freq: tone.Frequencies[3], Amplitude: 7250, Seconds: 20}, 4)
	if d160 != 0 || d80 <= maxRecur80 {
		t.Errorf("D at 7250: %d, %d; want 0 and over %d", d160, d80, maxRecur80)
	}
}
