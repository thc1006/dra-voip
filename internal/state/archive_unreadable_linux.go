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
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// ArchiveUnreadable runs the corruption path on dir's state.db whatever
// its verdict, as an administrator asks for a database the node refuses.
// It holds the node's locks, socket and the lock file in dir, throughout,
// and fails at once while a node holds them. It checks dir and recovers
// what a crash left first, as a start does. A state.db that is a new
// database with a marker is archived already.
func ArchiveUnreadable(dir, socket, productUUID, bootID string, now time.Time) (arch string, err error) {
	lock, err := AcquireLock(socket, filepath.Join(dir, filepath.Base(LockPath)))
	if err != nil {
		return "", fmt.Errorf("%w; move dra-voip-node off this node first", err)
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	if err := CheckStateDir(dir); err != nil {
		return "", err
	}
	if _, r := Recover(context.Background(), dir, bootID, now); r.Verdict != 0 {
		return "", fmt.Errorf("recovery before the archive: %v: %s", r.Verdict, r.Evidence)
	}
	// A run that stopped after its new database was finished just now.
	if r := Inspect(context.Background(), filepath.Join(dir, DBName)); r.Fresh && r.Marker != nil {
		return filepath.Dir(r.Marker.Path), nil
	}
	return ArchiveDB(dir, productUUID, bootID, "archive-unreadable", now)
}
