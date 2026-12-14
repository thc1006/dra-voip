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
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/fault"
)

// The database and the file a new one is built in. Both names are fixed
// for good: a release on either side of an upgrade must know them.
const (
	DBName    = "state.db"
	NewDBName = "state.db.new"
)

// fsync is swapped in tests to see when dir is synced.
var fsync = (*os.File).Sync

var rootBuckets = []string{"meta", "markers", "boots", "claims.granted", "claims.revoked", "claims.retired", "rec", "archive"}

// CreateDB makes the first state database in dir, when neither DBName nor
// NewDBName is there. It builds the empty layout and every meta key in a
// new NewDBName, commits, and only then renames it to DBName and fsyncs
// dir, so a crash leaves no half-made DBName. A NewDBName left by a crash
// stops a later creation. A failed commit is a *CommitError.
func CreateDB(dir, productUUID string) error {
	path, newPath := filepath.Join(dir, DBName), filepath.Join(dir, NewDBName)
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(err, fmt.Errorf("%s is there: not a first creation", path))
	}
	if err := newDB(dir, productUUID, nil); err != nil {
		return err
	}
	if err := fault.Point(fault.CreateBeforeRename); err != nil {
		return err
	}
	if err := os.Rename(newPath, path); err != nil {
		return err
	}
	return syncDir(dir)
}

// newDB builds a new NewDBName in dir, which must not be there: the empty
// layout, every meta key with a new dbID and, unless mk is nil, the one
// marker mk, committed in one transaction by Update.
func newDB(dir, productUUID string, mk *Marker) error {
	if err := lowerUUID("productUUID", productUUID); err != nil {
		return err
	}
	m := Meta{Schema: TargetSchema, ProductUUID: productUUID, WriterMaxSchema: MaxSupportedSchema()}
	if _, err := rand.Read(m.DBID[:]); err != nil {
		return err
	}
	db, err := bolt.Open(filepath.Join(dir, NewDBName), 0o600, &bolt.Options{Timeout: OpenTimeout, PageSize: 4096, OpenFile: exclusive})
	if err != nil {
		return err
	}
	if err := fault.Point(fault.CreateAfterOpen); err != nil {
		return errors.Join(err, db.Close())
	}
	err = Update(db, func(ltx *LocalTx) error {
		tx := ltx.tx
		for _, name := range rootBuckets {
			if _, err := tx.CreateBucket([]byte(name)); err != nil {
				return err
			}
		}
		if err := putMeta(tx, m); err != nil || mk == nil {
			return err
		}
		if _, err := putMarker(tx, *mk); err != nil {
			return err
		}
		return putCounts(tx, Counts{Markers: 1})
	})
	return errors.Join(err, db.Close())
}

// syncDir fsyncs the directory dir, so that its entries reach the disk.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(fsync(d), d.Close())
}

// exclusive is bbolt's open of a file that must not exist yet.
func exclusive(name string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(name, flag|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, perm)
}
