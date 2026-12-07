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
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNeedsRevertLifecycle(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "builds", testBuild), 0o700); err != nil {
		t.Fatal(err)
	}
	read := func() *NeedsRevert {
		n, err := ReadNeedsRevert(dir, testBuild)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := read(); n != nil {
		t.Errorf("no mark: %+v", n)
	}
	mark := NeedsRevert{Schema: 1, RunID: "run-1", Reason: "run-in-progress", At: time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)}
	if err := MarkNeedsRevert(dir, testBuild, mark); err != nil {
		t.Fatal(err)
	}
	if n := read(); n == nil || *n != mark {
		t.Errorf("mark read back %+v", n)
	}
	if err := ClearNeedsRevert(dir, testBuild, "run-2"); err == nil || read() == nil {
		t.Error("another run cleared the mark")
	}
	if err := ClearNeedsRevert(dir, testBuild, "run-1"); err != nil || read() != nil {
		t.Errorf("own run did not clear the mark: %v", err)
	}
	if err := ClearNeedsRevert(dir, testBuild, "run-1"); err != nil {
		t.Errorf("clearing no mark: %v", err)
	}
	for _, bad := range []NeedsRevert{{Schema: 1, Reason: "x"}, {Schema: 1, RunID: "r"}, {RunID: "r", Reason: "x"}} {
		if err := MarkNeedsRevert(dir, testBuild, bad); err == nil {
			t.Errorf("marked %+v", bad)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "builds", testBuild, "needs-revert"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadNeedsRevert(dir, testBuild); err == nil {
		t.Error("a broken mark read as none; the caller must take it as a revert to do")
	}
}
