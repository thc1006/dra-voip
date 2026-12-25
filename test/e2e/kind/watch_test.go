//go:build e2e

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

package kind

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestWatchStop reads what Stop writes of a watch that still runs and of
// one that ended, with fake kubectls that go on or end after one object.
func TestWatchStop(t *testing.T) {
	for end, whole := range map[string]bool{"exec sleep 60": true, "exit 1": false} {
		bin := t.TempDir()
		writeFiles(t, map[string]string{filepath.Join(bin, "kubectl"): "#!/bin/sh\necho '{}'\n" + end + "\n"})
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		w, err := (&Cluster{Dir: bin}).Watch(filepath.Join(bin, "watches", "slices.json"), "resourceslices")
		if err != nil {
			t.Fatal(err)
		}
		if !whole {
			<-w.done
		}
		if got := w.Stop(); got != whole {
			t.Errorf("%s: Stop() = %t, want %t", end, got, whole)
		}
		b, err := os.ReadFile(filepath.Join(bin, "watches", "slices.watch.json"))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			From, Stopped time.Time
			Whole         *bool
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if got.From.IsZero() || !got.Stopped.After(got.From) || got.Whole == nil || *got.Whole != whole {
			t.Errorf("%s: slices.watch.json is %s, want from before stopped and whole %t", end, b, whole)
		}
	}
}
