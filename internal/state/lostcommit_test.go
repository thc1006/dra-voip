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
	"os"
	"path/filepath"
	"testing"
)

func TestLostCommitNoted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lost-commit")
	if noted, err := LostCommitNoted(path, testBootID); noted || err != nil {
		t.Errorf("no note: %t, %v; want false", noted, err)
	}
	if err := NoteLostCommit(path, testBootID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		boot  string
		line  string // written over the note, "" for none
		noted bool
	}{
		{testBootID, "", true},
		{"0f1e2d3c-4b5a-4697-8877-665544332211", "", false},
		{testBootID, "v1\n", true},
		{testBootID, "v2 " + testBootID + "\n", true},
	} {
		if tc.line != "" {
			if err := os.WriteFile(path, []byte(tc.line), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if noted, err := LostCommitNoted(path, tc.boot); noted != tc.noted || err != nil {
			t.Errorf("boot %s, note %q: %t, %v; want %t", tc.boot, tc.line, noted, err, tc.noted)
		}
	}
}
