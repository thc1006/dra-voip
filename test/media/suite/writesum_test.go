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
	"strings"
	"testing"
)

func TestWriteSum(t *testing.T) {
	dir := t.TempDir()
	for range 2 {
		if err := WriteSum(dir, "a.txt", []byte("one\n")); err != nil {
			t.Fatal(err)
		}
	}
	sums, _ := os.ReadFile(filepath.Join(dir, SumsFile))
	if strings.Count(string(sums), "\n") != 1 || !strings.HasSuffix(string(sums), "  a.txt\n") {
		t.Errorf("%s is %q, want one line for a.txt", SumsFile, sums)
	}
	err := WriteSum(dir, "a.txt", []byte("two\n"))
	got, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	after, _ := os.ReadFile(filepath.Join(dir, SumsFile))
	if err == nil || string(got) != "one\n" || string(after) != string(sums) {
		t.Errorf("WriteSum of other text = %v, a.txt %q, %s %q; want an error, %q and %q", err, got, SumsFile, after, "one\n", sums)
	}
}
