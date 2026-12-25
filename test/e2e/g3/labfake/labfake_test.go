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

package labfake

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// Parallel tests write their fakes while others start theirs: a child
// forked in between must not hold a fake open for writing, or it does not
// start ("text file busy").
func TestWriteFilesWhileForking(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 100 {
				f := filepath.Join(dir, fmt.Sprintf("%d-%d", g, i))
				WriteFiles(t, map[string]string{f: "#!/bin/sh\n"})
				if err := exec.Command(f).Run(); err != nil {
					t.Errorf("a fake just written: %v", err)
				}
			}
		})
	}
	wg.Wait()
}
