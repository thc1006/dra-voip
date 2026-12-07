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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/state"
)

// openState takes the single-instance locks, the abstract socket and the
// flock of the lock file in dir, then opens dir's state.db, made first
// if neither it nor state.db.new is there. A state.db.new left by a crash
// stops the start: its recovery is not written yet.
func openState(dir, socket, productUUID string) (*state.Lock, *bolt.DB, error) {
	lock, err := state.AcquireLock(socket, filepath.Join(dir, filepath.Base(state.LockPath)))
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, state.DBName)
	_, err = os.Lstat(filepath.Join(dir, state.NewDBName))
	switch {
	case err == nil:
		err = fmt.Errorf("%s is there: the recovery after a crash is not supported yet", state.NewDBName)
	case errors.Is(err, fs.ErrNotExist):
		err = nil
		if _, serr := os.Lstat(path); errors.Is(serr, fs.ErrNotExist) {
			err = state.CreateDB(dir, productUUID)
		}
	}
	var db *bolt.DB
	if err == nil {
		db, err = state.OpenDB(path)
	}
	if err != nil {
		return nil, nil, errors.Join(err, lock.Close())
	}
	return lock, db, nil
}
