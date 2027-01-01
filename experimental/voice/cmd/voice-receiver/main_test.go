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

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/experimental/voice/receiver"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	planPath, wavPath := filepath.Join(dir, "plan.json"), filepath.Join(dir, "call.wav")
	samples := make([]int16, 160)
	for _, tc := range []struct {
		name, plan string
		first      int16 // sample of silence otherwise
		verdict    string
		code       int
	}{
		{"silence", `{"turns":[{"start":0,"end":160,"expect":"silence","frames":0}]}`, 0, receiver.Pass, 0},
		{"no tone", `{"turns":[{"start":0,"end":160,"expect":"odd","frames":1}]}`, 0, receiver.Fail, 1},
		{"unknown sound", `{"turns":[{"start":0,"end":160,"expect":"odd","frames":1}]}`, 1, receiver.Inconclusive, 2},
		{"no turns", `{"turns":[]}`, 0, "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			samples[0] = tc.first
			if err := wav.Write(wavPath, 8000, samples); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(planPath, []byte(tc.plan), 0o600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			code, err := run(planPath, wavPath, &out)
			if code != tc.code || (err != nil) != (tc.verdict == "") {
				t.Fatalf("run() = %d, %v, want %d", code, err, tc.code)
			}
			if err != nil {
				return
			}
			var r receiver.Report
			if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Verdict != tc.verdict {
				t.Errorf("run() wrote %s, %v, want %s", out.String(), err, tc.verdict)
			}
		})
	}
}
