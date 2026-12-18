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
	"path/filepath"
	"slices"
	"testing"
)

// TestPoolReleaseEnded releases a cluster with the context of a variant
// that has ended, as its cleanup does, and reads that it is deleted.
func TestPoolReleaseEnded(t *testing.T) {
	p, recs, hack := pool(t)
	m := p.build(t.Context(), p.name(), filepath.Join(t.TempDir(), "cluster"), recs)
	if m.err != nil {
		t.Fatal(m.err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.release(ctx, m.c)
	if err := p.close(t.Context()); err != nil {
		t.Errorf("close() = %v", err)
	}
	if got := calls(t, hack); !slices.Contains(got, "delete "+m.c.Name) {
		t.Errorf("cluster.sh calls %q, want delete %s", got, m.c.Name)
	}
}
