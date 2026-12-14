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

package journal

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/fault"
)

// The fault points stay quiet unless a test writes faults.json.
func init() { fault.Dir = "/nonexistent/dravoip-journal-test" }

// A failed write or sync leaves the journal's state on disk unknown, so it
// takes nothing more, not even a record that would have worked.
func TestJournalFailureSticks(t *testing.T) {
	for _, point := range []string{fault.JournalWrite, fault.JournalSync} {
		dir := t.TempDir()
		old := fault.Dir
		fault.Dir = dir
		faults := fmt.Sprintf(`[{"point":%q,"action":"error","count":1,"errno":5}]`, point)
		if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
			t.Fatal(err)
		}
		j, err := Create(filepath.Join(dir, "j"), 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Reserve(2); err != nil {
			t.Fatal(err)
		}
		err = j.Append(Record{Kind: Request})
		if err == nil {
			err = j.Sync()
		}
		if err == nil {
			t.Errorf("%s: no error", point)
		}
		if err := j.Append(Record{Kind: Request}); err == nil {
			t.Errorf("%s: append after a failure", point)
		}
		if err := j.Sync(); err == nil {
			t.Errorf("%s: sync after a failure", point)
		}
		if _, err := j.Terminate("e1", "rtpengine exited"); err == nil {
			t.Errorf("%s: termination after a failure", point)
		}
		if _, err := j.Seal("e1"); err == nil {
			t.Errorf("%s: seal after a failure", point)
		}
		if rs, _ := Records(filepath.Join(dir, "j")); len(rs) > 1 {
			t.Errorf("%s: journal holds %+v after the failure", point, rs)
		}
		_ = j.Close()
		fault.Dir = old
	}
}

// A termination whose sync fails is not on disk for sure: Terminate says
// so, and the journal takes nothing more.
func TestTerminateSyncFails(t *testing.T) {
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	faults := `[{"point":"` + fault.JournalSync + `","action":"error","count":1,"errno":5}]`
	if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := Create(filepath.Join(t.TempDir(), "j"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	if _, err := j.Terminate("e1", "rtpengine exited"); err == nil {
		t.Error("Terminate: no error for a failed sync")
	}
	if err := j.Sync(); err == nil {
		t.Error("sync after the failed termination")
	}
}
