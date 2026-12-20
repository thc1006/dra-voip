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
	"path/filepath"
	"strings"
	"testing"
)

// CleanHead gives HEAD's commit of a checkout without changes, and
// refuses one with a change, staged or not.
func TestCleanHead(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "f")
	git("commit", "-q", "-m", "f")
	if got, err := CleanHead(dir); err != nil || got != git("rev-parse", "HEAD") {
		t.Errorf("CleanHead of a clean checkout = %q, %v, want HEAD", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := CleanHead(dir); err == nil {
		t.Errorf("CleanHead of a changed checkout = %q, want an error", got)
	}
	// A staged change differs from HEAD, not from the index.
	git("add", "f")
	if got, err := CleanHead(dir); err == nil {
		t.Errorf("CleanHead of a checkout with a staged change = %q, want an error", got)
	}
}
