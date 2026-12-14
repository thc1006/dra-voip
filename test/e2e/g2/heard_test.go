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
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestHeard(t *testing.T) {
	top, err := CallTopology("n", netip.MustParsePrefix("10.89.0.0/24"), netip.MustParseAddr("10.89.0.4"))
	if err != nil {
		t.Fatal(err)
	}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	// record writes 3 s of the tone of UA of as ua's recording in dir.
	record := func(t *testing.T, dir, ua, of string) {
		t.Helper()
		u, err := top.UA(of)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, ua, "out")
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, 3*8000)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name               string
		heardByA, heardByB string // whose tone each recorded
		want               string // in the error; "" for none
	}{
		{name: "both", heardByA: "ua-b", heardByB: "ua-a"},
		{name: "a hears itself", heardByA: "ua-a", heardByB: "ua-a", want: "ua-a does not hear ua-b"},
		{name: "b hears itself", heardByA: "ua-b", heardByB: "ua-b", want: "ua-b does not hear ua-a"},
		{name: "no recording", heardByB: "ua-a", want: "ua-a does not hear ua-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.heardByA != "" {
				record(t, dir, "ua-a", tc.heardByA)
			}
			record(t, dir, "ua-b", tc.heardByB)
			err := Heard(dir, top, c)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Heard() = %v, want %q", err, tc.want)
			}
		})
	}
}
