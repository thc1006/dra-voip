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

package m05

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A watch that stops before R's epoch ended does not show that the drain
// ended it, even if the epoch read later has ended.
func TestDrainWatchCut(t *testing.T) {
	dir := passingRun().write(t)
	watch := filepath.Join(dir, "relayepochs-watch.json")
	b, err := os.ReadFile(watch)
	if err != nil {
		t.Fatal(err)
	}
	last := strings.LastIndex(string(b), `{"object"`)
	if last <= 0 {
		t.Fatalf("no event in %s", b)
	}
	if err := os.WriteFile(watch, b[:last], 0o600); err != nil {
		t.Fatal(err)
	}
	v, _ := verdictOf(t, dir)
	if why := fmt.Sprint(v.Reasons); v.Value != "INVALID" || !strings.Contains(why, "m05-drain: ") || !strings.Contains(why, "want Ended last") {
		t.Errorf("verdict %s for %s, want INVALID and m05-drain with %q", v.Value, why, "want Ended last")
	}
}
