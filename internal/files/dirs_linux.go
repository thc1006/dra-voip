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

package files

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/internal/fault"
)

// MakeConfigDir makes uid's config directory in claims, unless it is
// there, and syncs claims. It returns the directory.
func MakeConfigDir(claims, uid string) (string, error) {
	dir, err := makeDir(claims, uid, 0o755)
	if err != nil {
		return "", err
	}
	return dir, fault.Point(fault.FilesAfterClaimsDirFsync)
}

// MakeJournalDir makes uid's journal directory in journal for the relay's
// user, unless it is there, and syncs journal. It returns the directory.
func MakeJournalDir(journal, uid string, owner int) (string, error) {
	dir, err := makeDir(journal, uid, 0o700)
	if err != nil {
		return "", err
	}
	return dir, lchown(dir, owner, owner)
}

var lchown = os.Lchown

// makeDir never makes a directory again: a running relay has it mounted.
func makeDir(parent, uid string, mode os.FileMode) (string, error) {
	if err := ValidUID(uid); err != nil {
		return "", err
	}
	dir := filepath.Join(parent, uid)
	if err := MakeDir(dir, mode); err != nil {
		return "", err
	}
	return dir, nil
}

// MakeDir makes dir with mode, or gives the directory there mode, and
// syncs its parent.
func MakeDir(dir string, mode os.FileMode) error {
	err := os.Mkdir(dir, mode)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := os.Chmod(dir, mode); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dir))
}

// RemoveConfigDir removes uid's config directory in claims, if there, and
// syncs claims.
func RemoveConfigDir(claims, uid string) error {
	if err := ValidUID(uid); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(claims, uid)); err != nil {
		return err
	}
	return syncDir(claims)
}

// asidePrefix starts the name of a journal directory set aside, which
// ValidUID refuses.
const asidePrefix = ".removed-"

// AsideJournalDir is where SetAsideJournalDir puts uid's journal directory.
func AsideJournalDir(journal, uid string) string {
	return filepath.Join(journal, asidePrefix+uid)
}

// SetAsideJournalDir renames uid's journal directory in journal for
// RemoveJournalDirs.
func SetAsideJournalDir(journal, uid string) error {
	if err := ValidUID(uid); err != nil {
		return err
	}
	return os.Rename(filepath.Join(journal, uid), AsideJournalDir(journal, uid))
}

// JournalsSetAside returns the UIDs of the claims whose journal directories
// are set aside in journal.
func JournalsSetAside(journal string) ([]string, error) {
	dirs, err := os.ReadDir(journal)
	var uids []string
	for _, d := range dirs {
		if uid, ok := strings.CutPrefix(d.Name(), asidePrefix); ok && ValidUID(uid) == nil {
			uids = append(uids, uid)
		}
	}
	return uids, err
}

// RemoveJournalDirs removes the directories of uids set aside in journal.
// It takes each from the relay's user first: the node may not write in
// another user's directory. One that a crash brings back goes next time.
func RemoveJournalDirs(journal string, uids []string) error {
	var errs []error
	for _, uid := range uids {
		dir := AsideJournalDir(journal, uid)
		err := lchown(dir, os.Geteuid(), os.Getegid())
		if err == nil {
			err = os.RemoveAll(dir)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
