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

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/relay"
)

// fdDir returns a new temporary directory as /proc/self/fd/<n>, short
// enough for a unix socket address however long TMPDIR is.
func fdDir(t *testing.T) string {
	t.Helper()
	d, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return fmt.Sprintf("/proc/self/fd/%d", d.Fd())
}

func TestSubcommands(t *testing.T) {
	dir := fdDir(t)
	old := readySocket
	t.Cleanup(func() { readySocket = old })
	readySocket = filepath.Join(dir, "ready.sock")
	for _, tc := range []struct {
		args []string
		rc   int
		want string
	}{
		{nil, 2, "usage: voip-relay run"},
		{[]string{"run", "extra"}, 2, "usage:"},
		{[]string{"run", "--bogus"}, 2, "usage:"},
		{[]string{"authorize"}, 2, "usage:"},
		{[]string{"run", "--demo-authorize-twice"}, 2, "usage:"},
		{[]string{"run", "--protocol=3"}, 2, "usage:"},
		{[]string{"run", "--protocol=0"}, 2, "usage:"},
		{[]string{"run", "--protocol=2", "--demo-media"}, 2, "usage:"},
		{[]string{"run", "--protocol=2", "--termination-grace-period=-1"}, 2, "usage:"},
		{[]string{"install"}, 2, "usage:"},
		{[]string{"probe", "extra"}, 2, "usage:"},
		{[]string{"probe"}, 1, "voip-relay probe: dial unix"},
		{[]string{"install", filepath.Join(dir, "voip-relay")}, 0, ""},
		{[]string{"install", filepath.Join(dir, "none", "voip-relay")}, 1, "voip-relay install:"},
	} {
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != tc.rc || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, rc, stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "voip-relay")); err != nil {
		t.Error(err)
	}
	l, err := relay.ServeReady(readySocket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if rc := run([]string{"probe"}, &bytes.Buffer{}); rc != 0 {
		t.Errorf("probe of a ready relay: exit %d", rc)
	}
}
