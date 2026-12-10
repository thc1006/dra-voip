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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// statfs is unix.Statfs, a disk file system in tests that run on tmpfs.
var statfs = unix.Statfs

// CheckStateDir checks the state directory and each file the node keeps
// in it against its baseline: dir and archive/ are directories with mode
// 0700, the rest regular files with mode 0600, all of this user, never a
// link. Only dir must exist. dir must not be on tmpfs, where O_DIRECT
// reads the page cache, or on a file system statfs cannot name. A
// difference is an installation error: the node stops without archiving
// or changing anything.
func CheckStateDir(dir string) error {
	var errs []error
	for _, p := range []struct {
		name string
		want fs.FileMode
	}{
		{"", fs.ModeDir | 0o700},
		{"archive", fs.ModeDir | 0o700},
		{DBName, 0o600},
		{NewDBName, 0o600},
		{filepath.Base(LockPath), 0o600},
	} {
		name := filepath.Join(dir, p.name)
		fi, err := os.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) && p.name != "" {
			continue
		}
		if err == nil {
			err = owned(name, fi, p.want)
		}
		errs = append(errs, err)
	}
	var st unix.Statfs_t
	switch err := statfs(dir, &st); {
	case err != nil:
		errs = append(errs, fmt.Errorf("statfs %s: %w", dir, err))
	case st.Type == unix.TMPFS_MAGIC:
		errs = append(errs, fmt.Errorf("%s is on tmpfs", dir))
	}
	return errors.Join(errs...)
}
