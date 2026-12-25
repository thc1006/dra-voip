//go:build e2e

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

package kind

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestSnapshotRelays reads what Snapshot asks a fake kubectl for: the
// judges compare each relay Pod with the Relay that asked for it.
func TestSnapshotRelays(t *testing.T) {
	bin := t.TempDir()
	writeFiles(t, map[string]string{filepath.Join(bin, "kubectl"): "#!/bin/sh\necho \"$@\"\n"})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	b, err := (&Cluster{Root: bin, Dir: bin}).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(b))
	if kinds := strings.Split(args[len(args)-1], ","); !slices.Contains(kinds, "relays.dra.voip") {
		t.Errorf("a snapshot has %v, want relays.dra.voip too", kinds)
	}
}
