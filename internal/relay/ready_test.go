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

package relay

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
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

func TestProbeOverPrivateSocket(t *testing.T) {
	path := filepath.Join(fdDir(t), "ready.sock")
	if err := Probe(path); err == nil {
		t.Error("ready before the relay listens")
	}
	l, err := ServeReady(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Probe(path); err != nil {
			t.Errorf("probe: %v", err)
		}
	}
	_ = l.Close()
	if err := Probe(path); err == nil {
		t.Error("ready after the listener closed")
	}

	other := filepath.Join(fdDir(t), "other.sock")
	ol, err := net.Listen("unix", other)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ol.Close() }()
	go func() {
		c, err := ol.Accept()
		if err == nil {
			_, _ = c.Write([]byte("starting\n"))
			_ = c.Close()
		}
	}()
	if err := Probe(other); err == nil {
		t.Error("ready on another answer")
	}
}

func TestInstallCopiesSelf(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "voip-relay")
	if err := Install(dst); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(self)
	got, _ := os.ReadFile(dst)
	if fi, err := os.Stat(dst); err != nil || fi.Mode().Perm() != 0o755 || !bytes.Equal(got, want) {
		t.Errorf("copy of %d bytes, mode %v, %v", len(got), fi.Mode(), err)
	}
	if err := Install(dst); err == nil {
		t.Error("Install wrote over an existing file")
	}
}
