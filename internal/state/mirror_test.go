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

func TestMirror(t *testing.T) {
	dir := t.TempDir()
	at := Gen{Incarnation: 3, LocalGen: 7}
	if ahead, err := MirrorAhead(dir, testRecord, at); err != nil || ahead {
		t.Errorf("no mirror: ahead %t, %v", ahead, err)
	}
	if err := WriteMirror(dir, testRecord, at); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, testRecord)); string(b) != "v1 3 7\n" {
		t.Errorf("mirror %q", b)
	}
	for _, tc := range []struct {
		inc, gen uint64
		ahead    bool
	}{{3, 7, false}, {3, 8, false}, {4, 0, false}, {3, 6, true}, {2, 9, true}} {
		if ahead, err := MirrorAhead(dir, testRecord, Gen{Incarnation: tc.inc, LocalGen: tc.gen}); err != nil || ahead != tc.ahead {
			t.Errorf("state.db at %d %d: ahead %t, %v; want %t", tc.inc, tc.gen, ahead, err, tc.ahead)
		}
	}
	if err := WriteMirror(dir, "../x", at); err == nil {
		t.Error("wrote a mirror outside dir")
	}
}

// Every line the node did not write counts as newer than state.db.
func TestMirrorUnreadable(t *testing.T) {
	dir := t.TempDir()
	for _, line := range []string{"v2 3 7\n", "v1 3\n", "v1 3 7\nv1 3 7\n", "v1 3 0x7\n", "v1 3 7", "v1 -3 7\n", "v1 03 7\n"} {
		if err := os.WriteFile(filepath.Join(dir, testRecord), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if ahead, err := MirrorAhead(dir, testRecord, Gen{Incarnation: 9, LocalGen: 9}); err != nil || !ahead {
			t.Errorf("%q: ahead %t, %v; want ahead", line, ahead, err)
		}
	}
}
