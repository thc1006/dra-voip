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

package g0b

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// An idle tap of a run without its topology is an error that says so.
func TestIdleJudgmentsNoTopology(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	if err := os.Remove(filepath.Join(dir, topologyFile)); err != nil {
		t.Fatal(err)
	}
	if js, err := idleJudgments(dir, readRun(t, dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("idleJudgments() = %+v, %v; want %v", js, err, fs.ErrNotExist)
	}
}
