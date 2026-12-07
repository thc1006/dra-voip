//go:build linux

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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/state"
)

const testMachine = "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22"

// testSocket is an abstract socket name of this test only.
func testSocket(t *testing.T) string {
	return "@dra-voip-node-test-" + t.Name()
}

func TestOpenStateFirstStart(t *testing.T) {
	dir := t.TempDir()
	lock, db, err := openState(dir, testSocket(t), testMachine)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := openState(dir, testSocket(t)+"-2", testMachine); err == nil || !strings.Contains(err.Error(), "flock") {
		t.Errorf("second open while the first holds the lock file: %v, want the flock refused", err)
	}
	if _, _, err := openState(t.TempDir(), testSocket(t), testMachine); err == nil || !strings.Contains(err.Error(), "network namespace") {
		t.Errorf("second open while the first holds the socket: %v, want the socket refused", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	// A later start opens the same database: CreateDB would refuse it.
	lock, db, err = openState(dir, testSocket(t), testMachine)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	_ = db.Close()
	_ = lock.Close()
}

func TestOpenStateLeftNewDB(t *testing.T) {
	for _, c := range []struct {
		name  string
		files []string
	}{
		{"new only", []string{state.NewDBName}},
		{"both", []string{state.NewDBName, state.DBName}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range c.files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := openState(dir, testSocket(t), testMachine)
			if err == nil || !strings.Contains(err.Error(), state.NewDBName) {
				t.Errorf("open with %q: %v, want %s refused", c.files, err, state.NewDBName)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, state.NewDBName)); string(b) != "x" {
				t.Errorf("%s changed to %q", state.NewDBName, b)
			}
			// The lock is free again.
			lock, err := state.AcquireLock(testSocket(t), filepath.Join(dir, "lock"))
			if err != nil {
				t.Fatalf("lock after a refused start: %v", err)
			}
			_ = lock.Close()
		})
	}
}
