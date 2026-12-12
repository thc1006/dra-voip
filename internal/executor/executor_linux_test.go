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

package executor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenExclusive(t *testing.T) {
	dir := t.TempDir()
	e, err := Open(dir, nil, Kube{})
	if err != nil {
		t.Fatal(err)
	}
	if second, err := Open(dir, nil, Kube{}); err == nil {
		_ = second.Close()
		t.Fatal("a second executor took the flock")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "lock")); err != nil {
		t.Errorf("lock file after Close: %v", err)
	}
	again, err := Open(dir, nil, Kube{})
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	_ = again.Close()
}
