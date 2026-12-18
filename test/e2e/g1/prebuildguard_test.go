//go:build e2e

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

package g1

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestG1FormalPrebuild runs TestG1 with -purpose=formal and
// DRAVOIP_E2E_PREBUILD=1, and no case, and wants it to fail.
func TestG1FormalPrebuild(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestG1$/^none$", "-test.count=1", "-test.timeout=60s",
		"-env=kind", "-evidence="+dir, "-purpose=formal")
	cmd.Env = append(os.Environ(), "DRAVOIP_E2E_PREBUILD=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "DRAVOIP_E2E_PREBUILD") {
		t.Errorf("TestG1: %v, want a failure that names DRAVOIP_E2E_PREBUILD:\n%s", err, out)
	}
}
