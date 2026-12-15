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
	"testing"
)

// TestPoolSpareOutlivesTake ends the context of the take that started the
// next cluster before that cluster is made, as the variant's end does, and
// takes it for the next variant.
func TestPoolSpareOutlivesTake(t *testing.T) {
	p2 := ClusterName + "-p2"
	p, recs, hack := pool(t, "hold-create-"+p2)
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := p.take(ctx, filepath.Join(t.TempDir(), "cluster"), recs); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := os.WriteFile(filepath.Join(hack, "go-"+p2), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := p.take(t.Context(), filepath.Join(t.TempDir(), "cluster"), recs)
	if err != nil || c.Name != p2 {
		t.Errorf("second take() = %v, %v, want %s", c, err, p2)
	}
	if err := p.close(t.Context()); err != nil {
		t.Errorf("close() = %v", err)
	}
}

// TestPoolSpareStale takes the second cluster with other image records,
// as after an image was built again, and reads that the one made with the
// old records is deleted and another made.
func TestPoolSpareStale(t *testing.T) {
	p, recs, hack := pool(t)
	if _, err := p.take(t.Context(), filepath.Join(t.TempDir(), "cluster"), recs); err != nil {
		t.Fatal(err)
	}
	other := slices.Clone(recs)
	other[0].Upstream.Commit = "other"
	c, err := p.take(t.Context(), filepath.Join(t.TempDir(), "cluster"), other)
	if err != nil || c.Name != ClusterName+"-p3" || !slices.Equal(c.Records, other) {
		t.Errorf("take() with other records = %v, %v, want %s-p3 with them", c, err, ClusterName)
	}
	if err := p.close(t.Context()); err != nil {
		t.Errorf("close() = %v", err)
	}
	if got := calls(t, hack); !slices.Contains(got, "delete "+ClusterName+"-p2") {
		t.Errorf("cluster.sh calls %q, want delete %s-p2", got, ClusterName)
	}
}
