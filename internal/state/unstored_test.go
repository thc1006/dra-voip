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
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// A start reads the note of its own boot, and refuses one the node did not
// write.
func TestUnstored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unstored-quarantines")
	if got, err := Unstored(path, testBootID); len(got) != 0 || err != nil {
		t.Errorf("no note: %v, %v; want none", got, err)
	}
	want := map[string]string{"ep-1": "ForeignSocket", "ep-2": "ForcedStop"}
	for _, reasons := range []map[string]string{want, nil, want} {
		if err := NoteUnstored(path, testBootID, reasons); err != nil {
			t.Fatal(err)
		}
		if got, err := Unstored(path, testBootID); !maps.Equal(got, reasons) || err != nil {
			t.Errorf("note of %v: %v, %v", reasons, got, err)
		}
	}
	if got, err := Unstored(path, "0f1e2d3c-4b5a-4697-8877-665544332211"); len(got) != 0 || err != nil {
		t.Errorf("another boot: %v, %v; want none", got, err)
	}
	for _, line := range []string{"v1 " + testBootID + " ep-1\n", "v2 " + testBootID + " ep-1 ForcedStop\n", "v1 " + testBootID + " ep-1 ForcedStop"} {
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := Unstored(path, testBootID); err == nil {
			t.Errorf("note %q: %v, want an error", line, got)
		}
	}
}
