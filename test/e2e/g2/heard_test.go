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
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestHeard(t *testing.T) {
	top, err := CallTopology("n", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"), 2)
	if err != nil {
		t.Fatal(err)
	}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	// record writes seconds of the tone of UA of as ua's recording in dir.
	record := func(t *testing.T, dir, ua, of string, seconds int) {
		t.Helper()
		u, err := top.UA(of)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, ua, "out")
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, seconds*8000)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name               string
		heardByA, heardByB string // whose tone each recorded
		secondsA, secondsB int    // of each recording; 0 for the call's 20
		faint              bool   // ua-a's recording has a fiftieth of its own tone
		wantFaint          bool   // the error is a g0a.ErrFaintOwnTone
		zeroRateA          bool   // ua-a's header says 0 samples a second
		want               string // in the error; "" for none
	}{
		{name: "both", heardByA: "ua-b", heardByB: "ua-a"},
		{name: "a hears itself", heardByA: "ua-a", heardByB: "ua-a", want: "ua-a does not hear ua-b"},
		{name: "b hears itself", heardByA: "ua-b", heardByB: "ua-b", want: "ua-b does not hear ua-a"},
		{name: "no recording", heardByB: "ua-a", want: "ua-a does not hear ua-b"},
		{name: "short recording", heardByA: "ua-b", heardByB: "ua-a", secondsA: 2, want: "ua-a does not hear ua-b: recorded 2s of a 20s call"},
		{name: "17 s", heardByA: "ua-b", heardByB: "ua-a", secondsA: 17, want: "ua-a does not hear ua-b: recorded 17s of a 20s call"},
		{name: "18 s", heardByA: "ua-b", heardByB: "ua-a", secondsA: 18},
		{name: "short callee recording", heardByA: "ua-b", heardByB: "ua-a", secondsB: 2, want: "ua-b does not hear ua-a: recorded 2s of a 20s call"},
		{name: "a hears itself faintly", heardByA: "ua-b", heardByB: "ua-a", faint: true, wantFaint: true, want: "ua-a does not hear ua-b"},
		{name: "a hears itself faintly for 17 s", heardByA: "ua-b", heardByB: "ua-a", secondsA: 17, faint: true, want: "ua-a does not hear ua-b: recorded 17s"},
		{name: "a hears itself faintly and b hears itself", heardByA: "ua-b", heardByB: "ua-b", faint: true, want: "ua-b does not hear ua-a"},
		{name: "no sample rate", heardByA: "ua-b", heardByB: "ua-a", zeroRateA: true, want: "ua-a does not hear ua-b: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.heardByA != "" {
				record(t, dir, "ua-a", tc.heardByA, cmp.Or(tc.secondsA, 20))
			}
			record(t, dir, "ua-b", tc.heardByB, cmp.Or(tc.secondsB, 20))
			if tc.zeroRateA {
				zeroRate(t, filepath.Join(dir, "ua-a", "out", "rec.wav"))
			}
			if tc.faint {
				addOwn(t, filepath.Join(dir, "ua-a", "out", "rec.wav"), top)
			}
			err := Heard(dir, top, c)
			if errors.Is(err, g0a.ErrFaintOwnTone) != tc.wantFaint {
				t.Errorf("Heard() = %v, want an ErrFaintOwnTone: %v", err, tc.wantFaint)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Heard() = %v, want %q", err, tc.want)
			}
		})
	}
}

// addOwn adds ua-a's tone at a fiftieth of its amplitude to its recording.
func addOwn(t *testing.T, file string, top topology.Topology) {
	t.Helper()
	info, s, err := wav.Read(file)
	u, uerr := top.UA("ua-a")
	if err := errors.Join(err, uerr); err != nil {
		t.Fatal(err)
	}
	for i, v := range tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude/50, 0, 8000, len(s)) {
		s[i] += v
	}
	if err := wav.Write(file, info.SampleRate, s); err != nil {
		t.Fatal(err)
	}
}

// zeroRate writes 0 into the sample rate of file's WAV header.
func zeroRate(t *testing.T, file string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	clear(b[24:28])
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
