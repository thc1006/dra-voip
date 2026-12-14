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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/internal/hostcheck"
)

// ArchiveUnreadable runs the corruption path on dir's state.db whatever
// its verdict, as an administrator asks for a database the node refuses.
// It holds the node's locks, socket and the lock file in dir, throughout,
// and fails at once while a node holds them. It checks dir and recovers
// what a crash left first, as a start does. A state.db that is a new
// database with a marker is archived already. Before it archives, it
// removes the commit-error marker at marker, whose transaction is the
// archived file's; a commit of the new database of unknown outcome
// writes it again, as a start does.
func ArchiveUnreadable(dir, marker, socket, productUUID, bootID string, now time.Time) (arch string, err error) {
	lock, err := AcquireLock(socket, filepath.Join(dir, filepath.Base(LockPath)))
	if err != nil {
		return "", fmt.Errorf("%w; move dra-voip-node off this node first", err)
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	if err := CheckStateDir(dir); err != nil {
		return "", err
	}
	if _, r := Recover(context.Background(), dir, marker, bootID, now); r.Verdict != 0 {
		return "", fmt.Errorf("recovery before the archive: %v: %s", r.Verdict, r.Evidence)
	}
	// A run that stopped after its new database was finished just now.
	// A marker there may be the new database's.
	if r := Inspect(context.Background(), filepath.Join(dir, DBName)); r.Fresh && r.Marker != nil {
		return filepath.Dir(r.Marker.Path), nil
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	arch, err = ArchiveDB(dir, productUUID, bootID, "archive-unreadable", now)
	if ce, ok := errors.AsType[*CommitError](err); ok && ce.Unknown {
		err = errors.Join(err, NoteCommitError(marker, bootID, ce, now))
	}
	return arch, err
}

// archiveHost returns what `state archive-unreadable` works on: the
// node's state directory, commit-error marker and socket, and this
// host's product_uuid and boot ID; a seam for tests.
var archiveHost = func() (dir, marker, socket, productUUID, bootID string, err error) {
	if productUUID, err = hostcheck.ProductUUID(); err == nil {
		bootID, err = hostcheck.BootID()
	}
	return filepath.Dir(LockPath), CommitErrorPath, SocketName, productUUID, bootID, err
}

// archiveUnreadable is `state archive-unreadable`: it archives this
// node's state.db with ArchiveUnreadable and writes the archive.
func archiveUnreadable(stdout, stderr io.Writer) int {
	dir, marker, socket, productUUID, bootID, err := archiveHost()
	var arch string
	if err == nil {
		arch, err = ArchiveUnreadable(dir, marker, socket, productUUID, bootID, time.Now())
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, arch)
	return 0
}
