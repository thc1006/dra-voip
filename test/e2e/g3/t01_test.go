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

package g3

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestT01(t *testing.T) {
	for _, tc := range []struct {
		name, pod string
		want      runjson.JudgmentResult
	}{
		{"ready", `{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}`, "holds"},
		{"not ready", `{"spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "Ready", "status": "False"}]}}`, "fail"},
		{"other node", `{"spec": {"nodeName": "worker-b"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}`, "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "pod.json"), []byte(tc.pod), 0o644); err != nil {
				t.Fatal(err)
			}
			obs, err := T01(dir)
			if err != nil || len(obs) != 1 || obs[0].Kind != "t01-ready" || obs[0].Result != tc.want {
				t.Errorf("T01() = %+v, %v, want t01-ready %s", obs, err, tc.want)
			}
		})
	}
	if _, err := T01(t.TempDir()); err == nil {
		t.Error("T01() without pod.json = nil error, want one, which voids the run")
	}
}
