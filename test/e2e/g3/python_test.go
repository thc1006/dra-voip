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
	"os/exec"
	"path/filepath"
	"testing"
)

// TestPython runs the tests of the Python tools next to this package.
func TestPython(t *testing.T) {
	for _, dir := range []string{"m07timeline"} {
		t.Run(dir, func(t *testing.T) {
			// go test runs again only for files that this process has read.
			files, err := filepath.Glob(filepath.Join(dir, "*.py"))
			if err != nil || len(files) == 0 {
				t.Fatalf("%s has the Python files %q, %v", dir, files, err)
			}
			for _, file := range files {
				if _, err := os.ReadFile(file); err != nil {
					t.Fatal(err)
				}
			}
			out, err := exec.CommandContext(t.Context(), "python3", "-I", "-B", "-m", "unittest", "discover", "-s", dir).CombinedOutput()
			if err != nil {
				t.Errorf("python3 tests of %s: %v\n%s", dir, err, out)
			}
		})
	}
}
