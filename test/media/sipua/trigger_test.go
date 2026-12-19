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

package sipua

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestWaitFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c2-answer")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		time.AfterFunc(2*time.Second, func() {
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Error(err)
			}
		})
		if err := waitFile(t.Context(), path, 5*time.Second); err != nil || time.Since(start) > 2*time.Second+fileWait {
			t.Errorf("waitFile = %v after %v, want nil within %v of the file", err, time.Since(start), fileWait)
		}
		start = time.Now()
		err := waitFile(t.Context(), path+".none", time.Second)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("waitFile of a file that never comes = %v after %v, want the deadline at 1s", err, time.Since(start))
		}
		start = time.Now()
		err = waitFile(t.Context(), filepath.Join(path, "under-a-file"), time.Second)
		if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 0 {
			t.Errorf("waitFile of a path under a file = %v after %v, want its stat error at once", err, time.Since(start))
		}
	})
}
