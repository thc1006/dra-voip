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
	"time"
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

// A driver's deadline on SECONDS passes in a tenth of its time, and one in
// wait_for does not.
func TestFastSleep(t *testing.T) {
	cmd := exec.Command("bash", "-euc", `wait_for() { sleep 9; }
SECONDS=0; sleep 12; a=$SECONDS; wait_for; echo "$a $((SECONDS - a))"`)
	cmd.Env = append(cmd.Environ(), FastSleep(t))
	start := time.Now()
	b, err := cmd.Output()
	took := time.Since(start)
	var slept, waited int
	if _, serr := fmt.Sscan(string(b), &slept, &waited); err != nil || serr != nil || slept < 12 || waited >= 9 || took < 2*time.Second || took >= 12*time.Second {
		t.Errorf("sleep 12 and wait_for's sleep 9 = %q, %v after %v; want 12 s and 0 s or so counted, after 2.1 s", b, err, took)
	}
}
