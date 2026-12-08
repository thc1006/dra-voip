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
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// euid is os.Geteuid, another user's in tests.
var euid = os.Geteuid

// openOwned is how state files are opened, bbolt's opens too: never
// through a link, and only a regular file of this user with mode 0600.
// O_NONBLOCK keeps a FIFO from blocking the open before the check.
func openOwned(name string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(name, flag|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, perm)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil {
		err = owned(name, fi, 0o600)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// owned says how fi, of the file at name, differs from want, its type
// and permissions, and from this user as its owner.
func owned(name string, fi fs.FileInfo, want fs.FileMode) error {
	st, _ := fi.Sys().(*syscall.Stat_t)
	switch {
	case fi.Mode() != want:
		return fmt.Errorf("%s is %v, not %v", name, fi.Mode(), want)
	case st == nil || int(st.Uid) != euid():
		return fmt.Errorf("%s is not owned by uid %d", name, euid())
	}
	return nil
}
