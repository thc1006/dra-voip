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

package g3

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M17's replaced variant is judged by the gate fault judge, which fails
// here on the relay's binary, the first file it reads that the fixture
// lacks. Any other variant is judged by L5's, which wants m17.sh's files.
func TestM17ByVariant(t *testing.T) {
	src := os.DirFS(filepath.Join("..", "g2", "gatefault", "testdata", "m17"))
	for variant, binary := range map[string]bool{"replaced": true, "listen": false} {
		dir := filepath.Join(t.TempDir(), variant)
		if err := os.CopyFS(dir, src); err != nil {
			t.Fatal(err)
		}
		obs, err := Judges["M17"](dir)
		if err == nil || strings.Contains(err.Error(), "image/voip-relay") != binary {
			t.Errorf("%s: judged %v, %v, want an error that names image/voip-relay: %v", variant, obs, err, binary)
		}
	}
}
