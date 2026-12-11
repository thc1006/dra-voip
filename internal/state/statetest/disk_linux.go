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

package statetest

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// DiskTemp returns a temporary directory that is not on tmpfs, where
// O_DIRECT reads the page cache and the node refuses a state directory.
// It is under DRAVOIP_DISK_TMPDIR if set: a disk for these tests on a
// host whose TMPDIR is tmpfs. Outside CI, tmpfs skips t.
func DiskTemp(t testing.TB) string {
	t.Helper()
	var d string
	if root := os.Getenv("DRAVOIP_DISK_TMPDIR"); root != "" {
		var err error
		if d, err = os.MkdirTemp(root, "state-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(d) })
	} else {
		d = t.TempDir()
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(d, &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == unix.TMPFS_MAGIC && os.Getenv("CI") != "true" {
		t.Skipf("the temporary directory %s is on tmpfs; set TMPDIR to a disk", d)
	}
	return d
}
