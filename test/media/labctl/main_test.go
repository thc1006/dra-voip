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

package labctl

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain fails the run when a test left a child process behind, running
// or not waited for.
func TestMain(m *testing.M) {
	// The tests read their files back while the machine stays up, where a
	// sync changes nothing; TestWriteFile keeps the real one.
	fsync = func(*os.File) error { return nil }
	// A sample in the middle of a phase would read the fake host while the
	// test changes it; TestLowsWithinPhase sets its own time.
	sampleEvery = time.Hour
	code := m.Run()
	if left := children(); code == 0 && len(left) != 0 {
		fmt.Fprintf(os.Stderr, "child processes left: %s\n", strings.Join(left, "; "))
		code = 1
	}
	os.Exit(code)
}

// children returns the pid, name and state of each child of this process.
func children() []string {
	files, _ := filepath.Glob("/proc/self/task/*/children")
	var left []string
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for pid := range strings.FieldsSeq(string(b)) {
			stat, _ := os.ReadFile("/proc/" + pid + "/stat")
			// The state follows the name in parentheses.
			if i := bytes.LastIndexByte(stat, ')'); i >= 0 && len(stat) > i+2 {
				pid = string(stat[:i+3])
			}
			left = append(left, pid)
		}
	}
	return left
}
