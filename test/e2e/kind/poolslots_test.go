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
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestPoolSlots holds the delete of the first variant's cluster while the
// second variant runs: the third cluster is made only after that delete
// ended well, and not at all after it failed.
func TestPoolSlots(t *testing.T) {
	p1, p3 := ClusterName+"-p1", ClusterName+"-p3"
	for _, tc := range []struct {
		name string
		fail bool
	}{{"delete ok", false}, {"delete fails", true}} {
		t.Run(tc.name, func(t *testing.T) {
			p, recs, hack := pool(t)
			files := map[string]string{filepath.Join(hack, "cluster.sh"): strings.Replace(fakeCluster, "delete) rm", `delete)
  if [ "$2" = "`+p1+`" ]; then
    touch "$d/blocked"
    while [ ! -e "$d/resume" ]; do sleep 0.1; done
    echo "deleted $2" >>"$d/calls"
    if [ -e "$d/fail-late" ]; then exit 1; fi
  fi
  rm`, 1)}
			if tc.fail {
				files[filepath.Join(hack, "fail-late")] = ""
			}
			writeFiles(t, files)
			first, err := p.take(t.Context(), filepath.Join(t.TempDir(), "cluster"), recs)
			if err != nil {
				t.Fatalf("take() = %v", err)
			}
			p.release(t.Context(), first)
			if _, ok := WaitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(hack, "blocked")); return err == nil }); !ok {
				t.Fatalf("%s's delete did not start in 30 s", p1)
			}
			second, err := p.take(t.Context(), filepath.Join(t.TempDir(), "cluster"), recs)
			if err != nil {
				t.Fatalf("take() = %v", err)
			}
			writeFiles(t, map[string]string{filepath.Join(hack, "resume"): ""})
			if _, ok := WaitFor(30*time.Second, func() bool { return len(p.next) == 1 }); !ok {
				t.Fatalf("%s was not made or refused in 30 s", p3)
			}
			p.release(t.Context(), second)
			err = p.close(t.Context())
			b, _ := os.ReadFile(filepath.Join(hack, "calls"))
			got := strings.Split(strings.TrimSpace(string(b)), "\n")
			made, deleted := slices.Index(got, "create "+p3), slices.Index(got, "deleted "+p1)
			if tc.fail && (made >= 0 || err == nil) || !tc.fail && (made < deleted || err != nil) {
				t.Errorf("cluster.sh calls %q, close() = %v; want %s made only after %s's delete ended well", got, err, p3, p1)
			}
		})
	}
}

// TestPoolReserve waits for a third slot, and ends the wait by its context
// or by a halt.
func TestPoolReserve(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(p *Pool, cancel context.CancelFunc)
		err  string
	}{
		{"cancel", func(_ *Pool, cancel context.CancelFunc) { cancel() }, context.Canceled.Error()},
		{"halt", func(p *Pool, _ context.CancelFunc) { close(p.halt) }, "no more clusters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &Pool{slots: make(chan struct{}, poolSlots), halt: make(chan struct{})}
				for range poolSlots {
					if err := p.reserve(t.Context()); err != nil {
						t.Fatalf("reserve() = %v", err)
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- p.reserve(ctx) }()
				synctest.Wait()
				if len(done) != 0 {
					t.Fatalf("reserve() of slot %d returned with %d taken", poolSlots+1, poolSlots)
				}
				tc.end(p, cancel)
				if err := <-done; err == nil || !strings.Contains(err.Error(), tc.err) || len(p.slots) != poolSlots {
					t.Errorf("reserve() = %v with %d slots taken, want an error with %q and %d", err, len(p.slots), tc.err, poolSlots)
				}
			})
		})
	}
}

// TestPoolCreateHalts fails a create that leaves nothing to delete, and
// makes another cluster.
func TestPoolCreateHalts(t *testing.T) {
	p1, p2 := ClusterName+"-p1", ClusterName+"-p2"
	p, recs, hack := pool(t, "fail-create-"+p1)
	if m := p.build(t.Context(), p.name(), t.TempDir(), recs); m.err == nil {
		t.Fatalf("build() of %s made it", p1)
	}
	m := p.build(t.Context(), p.name(), t.TempDir(), recs)
	if m.err == nil || !strings.Contains(m.err.Error(), "no more clusters") || slices.Contains(calls(t, hack), "create "+p2) {
		t.Errorf("build() of %s = %v, calls %q; want no create", p2, m.err, calls(t, hack))
	}
}

// TestPoolReserveHalted reserves a free slot after a halt, which must fail
// although select may pick the slot first.
func TestPoolReserveHalted(t *testing.T) {
	p := &Pool{slots: make(chan struct{}, poolSlots), halt: make(chan struct{})}
	close(p.halt)
	for range 100 {
		if err := p.reserve(t.Context()); err == nil || len(p.slots) != 0 {
			t.Fatalf("reserve() after a halt = %v with %d slots taken, want an error and none", err, len(p.slots))
		}
	}
}
