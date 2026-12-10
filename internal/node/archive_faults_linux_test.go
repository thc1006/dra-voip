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
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/fault"
)

// A start that stops at any step of the corruption path leaves the next
// start to finish it, send the Event naming the archive and take row 9,
// though this boot's mirror is there.
func TestRunArchiveStopped(t *testing.T) {
	for _, point := range []string{fault.CorruptAfterNewDB, fault.CorruptAfterSwap, fault.CorruptAfterArchiveRename} {
		t.Run(point, func(t *testing.T) {
			old := fault.Dir
			fault.Dir = t.TempDir()
			defer func() { fault.Dir = old }()
			err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+point+`","action":"error","count":1,"errno":5}]`), 0o600)
			if err != nil {
				t.Fatal(err)
			}
			tn, dir := servedThenCorrupt(t)
			r := startRunIn(t, tn, dir)
			if err := <-r.done; err == nil {
				t.Fatal("first start: no error")
			}
			r.done <- nil
			startRunIn(t, tn, dir).archivedRow9(t, dir)
		})
	}
}
