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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCluster is a cluster.sh that logs each call. A file fail-STEP-NAME
// next to it fails that step of cluster NAME.
const fakeCluster = `#!/bin/sh
d=$(dirname "$0")
echo "$1 $2" >>"$d/calls"
if [ -e "$d/fail-$1-$2" ]; then echo "cannot $1 $2" >&2; exit 1; fi
case $1 in
create)
  mkdir -p "$3" && touch "$3/kubeconfig" ;;
load) shift 2; for i; do echo "$i@digest"; done ;;
delete) rm -f "$3/kubeconfig" ;;
esac
`

// pool returns a Pool whose cluster.sh is fakeCluster and whose runtime is
// fakePodman, the image records it loads, and cluster.sh's directory, where
// it puts the files named.
func pool(t *testing.T, files ...string) (*Pool, []ImageRecord, string) {
	t.Helper()
	root, bin := t.TempDir(), t.TempDir()
	hack := filepath.Join(root, "hack", "kind")
	fs := map[string]string{filepath.Join(hack, "cluster.sh"): fakeCluster, filepath.Join(bin, "podman"): fakePodman,
		filepath.Join(bin, "ids", "voip-relay"): "id-relay\n"}
	for _, f := range files {
		fs[filepath.Join(hack, f)] = ""
	}
	writeFiles(t, fs)
	p := &Pool{root: root, runtime: filepath.Join(bin, "podman")}
	return p, []ImageRecord{{Image: "localhost/dra-voip/voip-relay:t", ImageID: "id-relay"}}, hack
}

// calls returns the calls fakeCluster logged, sorted.
func calls(t *testing.T, hack string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(hack, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	c := strings.Split(strings.TrimSpace(string(b)), "\n")
	slices.Sort(c)
	return c
}

// TestPoolDeletes makes the clusters of two variants and deletes them
// in the background.
func TestPoolDeletes(t *testing.T) {
	p, recs, hack := pool(t)
	for i, v := range []string{"v1", "v2"} {
		dir := filepath.Join(t.TempDir(), v, "cluster")
		m := p.build(t.Context(), p.name(), dir, recs)
		if m.err != nil {
			t.Fatalf("build() for %s: %v", v, m.err)
		}
		if want := fmt.Sprintf("%s-p%d", ClusterName, i+1); m.c.Name != want || m.c.Dir != dir {
			t.Errorf("build() for %s = %s in %s, want %s in %s", v, m.c.Name, m.c.Dir, want, dir)
		}
		p.release(t.Context(), m.c)
	}
	if err := p.close(); err != nil {
		t.Errorf("close() = %v", err)
	}
	p1, p2 := ClusterName+"-p1", ClusterName+"-p2"
	want := []string{"create " + p1, "create " + p2, "delete " + p1, "delete " + p2, "load " + p1, "load " + p2}
	if got := calls(t, hack); !slices.Equal(got, want) {
		t.Errorf("cluster.sh calls %q, want %q", got, want)
	}
}

// TestPoolErrors fails a step of cluster.sh and reads the error of the
// make and of the close.
func TestPoolErrors(t *testing.T) {
	p1 := ClusterName + "-p1"
	for _, tc := range []struct {
		name     string
		fail     string // the file that fails a step
		makeErr  string // in the error of the make
		closeErr string // in the error of close
		deleted  bool
	}{
		{name: "create", fail: "fail-create-" + p1, makeErr: "making cluster " + p1 + ": hack/kind/cluster.sh create " + p1},
		{name: "load", fail: "fail-load-" + p1, makeErr: "cannot load " + p1, deleted: true},
		{name: "delete", fail: "fail-delete-" + p1, closeErr: "cannot delete " + p1, deleted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, recs, hack := pool(t, tc.fail)
			m := p.build(t.Context(), p.name(), filepath.Join(t.TempDir(), "cluster"), recs)
			if m.c != nil {
				p.release(t.Context(), m.c)
			}
			if tc.makeErr == "" && m.err != nil || !strings.Contains(fmt.Sprint(m.err), tc.makeErr) {
				t.Errorf("build() = %v, want an error with %q", m.err, tc.makeErr)
			}
			if err := p.close(); tc.closeErr == "" && err != nil || !strings.Contains(fmt.Sprint(err), tc.closeErr) {
				t.Errorf("close() = %v, want an error with %q", err, tc.closeErr)
			}
			if got := slices.Contains(calls(t, hack), "delete "+p1); got != tc.deleted {
				t.Errorf("%s deleted: %v, want %v", p1, got, tc.deleted)
			}
		})
	}
}
