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

package reconcile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/fault"
)

// The fault points of this build stay quiet: no faults.json is there.
func init() { fault.Dir = "/nonexistent/dravoip-reconcile-test" }

func TestSyncFaultBeforeAckedGen(t *testing.T) {
	dir := t.TempDir()
	faults := `[{"point": "sync/after-cas", "action": "error", "errno": 5, "count": 1}]`
	if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	old := fault.Dir
	fault.Dir = dir
	t.Cleanup(func() { fault.Dir = old })
	r, l, a := withAPI()
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	// The sync took effect, but the node stopped before it saw that.
	if err := r.SyncTightenings(t.Context()); err == nil || a.latest().Status.Generation != 6 || l.record().acked != 5 {
		t.Errorf("generation %d, ackedGen %d: %v", a.latest().Status.Generation, l.record().acked, err)
	}
}
