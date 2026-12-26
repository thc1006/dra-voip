//go:build dravoip_faults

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

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
)

// The fault points of this build stay quiet: no faults.json is there. A
// failed commit freezes a running node's writes for at most 100 ms.
func init() {
	fault.Dir = "/nonexistent/dravoip-node-test"
	maxBackoff = 100 * time.Millisecond
}

// faultsIn points fault.Dir at a new directory for the rest of the test,
// so it must come before Run starts. The function it returns makes the
// next count hits of point fail with EIO.
func faultsIn(t *testing.T) func(point string, count int) {
	t.Helper()
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	return func(point string, count int) {
		t.Helper()
		faults := fmt.Sprintf(`[{"point":%q,"action":"error","count":%d,"errno":5}]`, point, count)
		// Run may read faults.json at any time.
		tmp := filepath.Join(fault.Dir, "faults.json.new")
		if err := os.WriteFile(tmp, []byte(faults), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(fault.Dir, "faults.json")); err != nil {
			t.Fatal(err)
		}
	}
}
