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
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolterrors "go.etcd.io/bbolt/errors"
)

func TestOpenDBTimeout(t *testing.T) {
	if OpenTimeout != time.Second {
		t.Errorf("OpenTimeout %v, want 1s", OpenTimeout)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	first, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := first.Close(); err != nil {
			t.Error(err)
		}
	})

	done := make(chan error, 1)
	start := time.Now()
	go func() {
		db, err := OpenDB(path)
		if err == nil {
			_ = db.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		elapsed := time.Since(start)
		if !errors.Is(err, bolterrors.ErrTimeout) || !strings.Contains(err.Error(), path) {
			t.Errorf("error %q is not the flock timeout on %s", err, path)
		}
		// bbolt gives up once more than the timeout less its 50 ms retry
		// step has passed.
		if elapsed < 950*time.Millisecond {
			t.Errorf("OpenDB gave up after %v", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OpenDB still waits for the flock")
	}
}
