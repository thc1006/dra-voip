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
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCompareDirect(t *testing.T) {
	path, _ := created(t)
	t.Cleanup(func() { directPread = unix.Pread })
	for _, tc := range []struct {
		name  string
		pread func(fd int, p []byte, off int64) (int, error)
		want  string
	}{
		{"same", unix.Pread, ""},
		{"different", func(fd int, p []byte, off int64) (int, error) {
			n, err := unix.Pread(fd, p, off)
			if off == 0 && n > 3*4096 {
				p[3*4096+7] ^= 1
			}
			return n, err
		}, "page at 12288 differs"},
		{"EIO", func(int, []byte, int64) (int, error) { return 0, unix.EIO }, "input/output error"},
	} {
		directPread = tc.pread
		err := CompareDirect(path)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
