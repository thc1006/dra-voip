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

package state

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/fault"
)

// A first creation killed after opening state.db.new or before renaming
// it leaves no state.db, only state.db.new, and a creation after it
// refuses rather than build over it. Recovering it is the next step.
func TestCreateDBKilled(t *testing.T) {
	for _, point := range []string{fault.CreateAfterOpen, fault.CreateBeforeRename} {
		dir := t.TempDir()
		faults := `[{"point":"` + point + `","action":"kill","count":1}]`
		if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestCreateDBChild$")
		cmd.Env = append(os.Environ(), "DRAVOIP_CREATE_CHILD="+dir)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("%s: child was not killed: %v\n%s", point, err, out)
		}
		if _, err := os.Lstat(filepath.Join(dir, DBName)); !os.IsNotExist(err) {
			t.Errorf("%s: %s is there: %v", point, DBName, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, NewDBName)); err != nil {
			t.Errorf("%s: %v", point, err)
		}
		fault.Dir = dir
		err = CreateDB(dir, testMeta.ProductUUID)
		fault.Dir = noFaults
		if err == nil {
			t.Errorf("%s: created over a crashed creation", point)
		}
	}
}

func TestCreateDBChild(t *testing.T) {
	dir := os.Getenv("DRAVOIP_CREATE_CHILD")
	if dir == "" {
		t.Skip("run by TestCreateDBKilled")
	}
	fault.Dir = dir
	err := CreateDB(dir, testMeta.ProductUUID)
	t.Fatalf("not killed: %v", err)
}

// An error at create/after-open stops the creation before anything is
// committed to state.db.new.
func TestCreateDBStopsAtFaultError(t *testing.T) {
	dir := t.TempDir()
	faults := `[{"point":"create/after-open","action":"error","count":1,"errno":5}]`
	if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
	fault.Dir = dir
	err := CreateDB(dir, testMeta.ProductUUID)
	fault.Dir = noFaults
	if err == nil {
		t.Fatal("CreateDB went on past an error fault")
	}
	db := openAt(t, filepath.Join(dir, NewDBName))
	t.Cleanup(func() { _ = db.Close() })
	if err := db.View(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte("meta")) != nil {
			t.Error("the stopped creation committed meta")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
