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
	"time"
)

func TestNoteExclusion(t *testing.T) {
	const boot = "6f1a9c2e-3b4d-4e5f-8a7b-9c0d1e2f3a4b"
	now := time.Unix(0, 1765065600000000009)
	for _, tc := range []struct {
		name, before, after string
		suspect             bool
	}{
		{"first", "", "v1 " + boot + " 1 1765065600000000009 1765065600000000009\n", false},
		{"second", "v1 " + boot + " 1 5 5\n", "v1 " + boot + " 2 5 1765065600000000009\n", true},
		{"third", "v1 " + boot + " 2 5 7\n", "v1 " + boot + " 3 5 1765065600000000009\n", true},
		{"another boot", "v1 0b6c1b0e-6a39-4f5e-9d6c-2f1e8a7b4c3e 4 5 7\n", "v1 " + boot + " 1 1765065600000000009 1765065600000000009\n", false},
		{"v2", "v2 " + boot + " 1 5 5\n", "v1 " + boot + " 2 1765065600000000009 1765065600000000009\n", true},
		{"a field short", "v1 " + boot + " 1 5\n", "v1 " + boot + " 2 1765065600000000009 1765065600000000009\n", true},
		{"two lines", "v1 " + boot + " 1 5 5\nv1 " + boot + " 1 5 5\n", "v1 " + boot + " 2 1765065600000000009 1765065600000000009\n", true},
		{"not decimal", "v1 " + boot + " 0x1 5 5\n", "v1 " + boot + " 2 1765065600000000009 1765065600000000009\n", true},
		{"a plus sign", "v1 " + boot + " +1 5 5\n", "v1 " + boot + " 2 1765065600000000009 1765065600000000009\n", true},
		{"no LF", "v1 " + boot + " 1 5 5", "v1 " + boot + " 2 1765065600000000009 1765065600000000009\n", true},
	} {
		path := filepath.Join(t.TempDir(), "host-health")
		if tc.before != "" {
			if err := os.WriteFile(path, []byte(tc.before), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		suspect, err := NoteExclusion(path, boot, now)
		got, _ := os.ReadFile(path)
		if err != nil || suspect != tc.suspect || string(got) != tc.after {
			t.Errorf("%s: suspect %v, %q, %v; want %v, %q", tc.name, suspect, got, err, tc.suspect, tc.after)
		}
	}
}
