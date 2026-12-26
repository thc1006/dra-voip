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
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
)

func TestCaptureHoles(t *testing.T) {
	const whole = `{"Stop": {"ExitCode": 0, "Signaled": true, "DropsKnown": true, "KernelDrops": 0}}`
	for _, tc := range []struct {
		name, exit, record string
		st                 capture.Stats
		want               int
	}{
		{name: "whole", exit: "0", record: whole},
		{name: "cut short", exit: "0", record: whole, st: capture.Stats{Truncated: 1}, want: 1},
		{name: "a lost fragment", exit: "0", record: whole, st: capture.Stats{FragmentsDropped: 1}, want: 1},
		{name: "a cut file", exit: "0", record: whole, st: capture.Stats{IncompleteTail: true}, want: 1},
		{name: "labcap failed", exit: "1", record: whole, want: 1},
		{name: "a kernel drop", exit: "0", record: `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 1}}`, want: 1},
		{name: "drops unknown", exit: "0", record: `{"Stop": {"Signaled": true}}`, want: 1},
		{name: "tcpdump ended by itself", exit: "0", record: `{"Stop": {"DropsKnown": true}}`, want: 1},
		{name: "tcpdump failed", exit: "0", record: `{"Stop": {"ExitCode": 1, "Signaled": true, "DropsKnown": true}}`, want: 1},
		{name: "an empty record", exit: "0", want: 1},
	} {
		dir := t.TempDir()
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "labcap.exit"): tc.exit + "\n", filepath.Join(dir, "capture", "bridge.json"): tc.record})
		if _, why := CaptureHoles(dir, "bridge", tc.st); len(why) != tc.want {
			t.Errorf("%s: CaptureHoles() = %q, want %d reasons", tc.name, why, tc.want)
		}
	}
}
