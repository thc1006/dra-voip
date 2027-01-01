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

package receiver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestReport(t *testing.T) {
	dir := t.TempDir()
	planPath, wavPath := filepath.Join(dir, "plan.json"), filepath.Join(dir, "call.wav")
	plan := `{"turns":[{"start":0,"end":480,"expect":"odd","frames":1,"cut":160},{"start":480,"end":800,"expect":"even","frames":2}]}`
	if err := os.WriteFile(planPath, []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, in string
		rate     uint32
		want     string // or an error
	}{
		{"as planned", "o..ee", rate, Pass},
		{"late frame of the first turn", "oo.ee", rate, Fail},
		{"short recording", "o..e", rate, ""},
		{"other rate", "o..ee", 2 * rate, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := wav.Write(wavPath, tc.rate, recording(tc.in)); err != nil {
				t.Fatal(err)
			}
			r, err := Grade(planPath, wavPath)
			if r.Verdict != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("Grade() = %+v, %v, want %q", r, err, tc.want)
			}
			if err != nil {
				return
			}
			b, err := os.ReadFile(wavPath)
			if err != nil {
				t.Fatal(err)
			}
			if r.Plan != digest([]byte(plan)) || r.WAV != digest(b) || r.Frames["even"] != 2 {
				t.Errorf("Grade() = %+v, want the digests of the files and 2 even frames", r)
			}
		})
	}
	none := filepath.Join(dir, "none")
	for _, tc := range [][2]string{{none, wavPath}, {planPath, none}, {wavPath, wavPath}} {
		if r, err := Grade(tc[0], tc[1]); err == nil {
			t.Errorf("Grade(%q) = %+v, want an error", tc, r)
		}
	}
}
