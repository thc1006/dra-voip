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
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Recover finishes or undoes what a crash left in dir when NewDBName is
// there, deciding by the contents of both files, not their names. It
// returns what it did, for the node's Event, and a refusal: Unreadable
// when either file is one this binary does not read and not part of a
// corruption path, which it leaves alone, and Incomplete when it could
// not decide or act. On a later start of the boot, markerPath as in
// SettleCommit, the file it keeps as the new database must match the
// disk before it takes DBName's place. The node calls it after
// CheckStateDir and before Verify.
func Recover(ctx context.Context, dir, markerPath, bootID string, now time.Time) (string, Report) {
	path, newPath := filepath.Join(dir, DBName), filepath.Join(dir, NewDBName)
	if _, err := os.Lstat(newPath); errors.Is(err, fs.ErrNotExist) {
		return "", Report{}
	}
	// A failed commit of a new database may have left pages in the page
	// cache that are not on the disk (design L403). The file archived may
	// well not read; only the one kept is compared.
	keep := func(p string) error { return compareLater(markerPath, p) }
	nr := Inspect(ctx, newPath)
	_, serr := os.Lstat(path)
	hasOld := serr == nil
	var or Report
	if hasOld {
		or = Inspect(ctx, path)
	}
	var done string
	var err error
	if hasOld {
		// A marker finds the archived file without reading it, so the
		// path goes on even when this binary does not read that file.
		done, err = resumed(dir, nr, or, keep)
	}
	if done == "" && err == nil {
		for _, r := range []Report{nr, or} {
			if r.Verdict == Unreadable {
				return "", r
			}
		}
		done, err = recovered(dir, bootID, now, nr, hasOld, keep)
	}
	if err != nil {
		return done, Report{Verdict: Incomplete, Evidence: err.Error()}
	}
	return done, Report{}
}

// resumed goes on with a corruption path that stopped before its
// exchange, or after it: nr and or are the reports of NewDBName and
// DBName. It does nothing when neither is a new database marking the
// other. keep checks the new database before the path goes on.
func resumed(dir string, nr, or Report, keep func(string) error) (string, error) {
	path, newPath := filepath.Join(dir, DBName), filepath.Join(dir, NewDBName)
	if ok, err := markerOf(dir, nr, path); err != nil || ok {
		if err == nil {
			err = keep(newPath)
		}
		if err == nil {
			err = exchange(dir)
		}
		if err != nil {
			return "", err
		}
		return "exchanged the corrupt state.db with its new database", archiveOld(dir, nr.Marker.Path)
	}
	if ok, err := markerOf(dir, or, newPath); err != nil || ok {
		if err == nil {
			err = keep(path)
		}
		if err != nil {
			return "", err
		}
		return "archived the corrupt state database", archiveOld(dir, or.Marker.Path)
	}
	return "", nil
}

// recovered acts on nr, the report of NewDBName, when it is not part of
// a corruption path; DBName is there when hasOld is set. keep checks
// NewDBName before it becomes DBName.
func recovered(dir, bootID string, now time.Time, nr Report, hasOld bool, keep func(string) error) (string, error) {
	path, newPath := filepath.Join(dir, DBName), filepath.Join(dir, NewDBName)
	if nr.Verdict == Incomplete {
		return "", errors.New(nr.Evidence)
	}
	if !hasOld && nr.Fresh {
		ok := true
		if nr.Marker != nil {
			// The archived file may be gone too; then only the layout counts.
			_, err := os.Lstat(nr.Marker.Path)
			switch {
			case err == nil:
				ok, err = markerOf(dir, nr, nr.Marker.Path)
			case errors.Is(err, fs.ErrNotExist):
				err = nil
			}
			if err != nil {
				return "", err
			}
		}
		if ok {
			if err := keep(newPath); err != nil {
				return "", err
			}
			if err := os.Rename(newPath, path); err != nil {
				return "", err
			}
			return "renamed state.db.new to state.db", syncDir(dir)
		}
	}
	arch, err := archiveDir(dir, bootID, now)
	if err != nil {
		return "", err
	}
	return "set state.db.new aside in " + arch, archiveOld(dir, filepath.Join(arch, NewDBName))
}

// markerOf reports whether r is of a fresh database whose marker is of
// the file at path: the same inode and size, and the same SHA-256 when
// both the marker and the file have one.
func markerOf(dir string, r Report, path string) (bool, error) {
	if !r.Fresh || r.Marker == nil || filepath.Dir(filepath.Dir(r.Marker.Path)) != filepath.Join(dir, "archive") {
		return false, nil
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if st := fi.Sys().(*syscall.Stat_t); st.Ino != r.Marker.Inode || uint64(fi.Size()) != r.Marker.Size {
		return false, nil
	}
	if r.Marker.SHA256 == "unreadable" {
		return true, nil
	}
	mk, err := markOf(path)
	return mk.SHA256 == "unreadable" || mk.SHA256 == r.Marker.SHA256, err
}
