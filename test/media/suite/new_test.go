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

package suite

import (
	"os"
	"path/filepath"
	"testing"
)

const unapproved = "../oracle/testdata/oracle-v1.json"

func TestOracleSHA256RefusesUnapproved(t *testing.T) {
	if _, _, err := OracleSHA256(unapproved, "g0a-podman", false); err == nil {
		t.Errorf("OracleSHA256(%s, false) = nil error, want it refused", unapproved)
	}
	sum, approved, err := OracleSHA256(unapproved, "g0a-podman", true)
	if err != nil || approved || len(sum) != 64 {
		t.Errorf("OracleSHA256(%s, true) = %q, %v, %v; want its sha256, not approved", unapproved, sum, approved, err)
	}
}

func TestOracleSHA256RefusesNoBatch(t *testing.T) {
	if sum, _, err := OracleSHA256(unapproved, "g0a-docker", true); err == nil {
		t.Errorf("OracleSHA256(%s, g0a-docker, true) = %q, nil error; want no batch", unapproved, sum)
	}
}

func TestNewPutsUnapprovedInScratch(t *testing.T) {
	t.Chdir(t.TempDir())
	s := Suite{ID: "s1", Unapproved: true}
	if _, err := New("out", s); err == nil {
		t.Errorf("New(out) of an unapproved suite = nil error, want it refused")
	}
	if _, err := os.Stat("out"); err == nil {
		t.Errorf("the refused New made out")
	}
	dir, err := New(Scratch, s)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Load(dir); err != nil || !got.Unapproved || dir != filepath.Join(Scratch, "s1") {
		t.Errorf("New(%s) = %s, suite %+v, %v; want %s/s1, unapproved", Scratch, dir, got, err, Scratch)
	}
	if _, err := New(Scratch, s); err == nil {
		t.Errorf("a second New of s1 = nil error, want it refused")
	}
}
