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
	"time"
)

// kindFlag sets -env=kind for t, as a cluster test's command line does.
func kindFlag(t *testing.T) {
	t.Helper()
	old := *env
	*env = "kind"
	t.Cleanup(func() { *env = old })
}

// TestImagesNeedKind calls images without -env, as a cluster test missing
// from make test's skip list would, and wants it to fail at once.
func TestImagesNeedKind(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestImagesNeedKindChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "DRAVOIP_IMAGES_CHILD="+t.TempDir())
	start := time.Now()
	out, err := cmd.CombinedOutput()
	took := time.Since(start)
	if err == nil || !strings.Contains(string(out), `needs -env=kind, not ""`) || took > 5*time.Second {
		t.Errorf("images without -env: %v after %v, want the -env=kind failure within 5 s:\n%s", err, took, out)
	}
}

func TestImagesNeedKindChild(t *testing.T) {
	root := os.Getenv("DRAVOIP_IMAGES_CHILD")
	if root == "" {
		t.Skip("run by TestImagesNeedKind")
	}
	images(t, root)
}
