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

package g1

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/internal/state/statetest"
)

// TestCorruptRootPage overwrites the page rootPage names in a new
// state.db, as D07's corrupt variant does, and verifies it as the run
// does on the worker.
func TestCorruptRootPage(t *testing.T) {
	const machine = "0b6e8f8e-5c4f-4b8e-9a43-3f5e2d1c0b7a"
	dir := statetest.DiskTemp(t)
	if err := state.CreateDB(dir, machine); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, state.DBName)
	verify := func() []byte {
		var out bytes.Buffer
		state.Command([]string{"verify", file, machine, "0"}, &out, io.Discard)
		return out.Bytes()
	}
	if why := notCorrupt(verify()); why == "" {
		t.Fatal("a new state.db is Corrupt")
	}
	page, err := rootPage(file)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xa5}, 4096), int64(page)*4096); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if why := notCorrupt(verify()); why != "" {
		t.Errorf("root page %d overwritten: %s", page, why)
	}
	if why := notCorrupt([]byte("exit status 127: dravoip-node: not found")); why == "" {
		t.Error("a line that is no report is Corrupt")
	}
}
