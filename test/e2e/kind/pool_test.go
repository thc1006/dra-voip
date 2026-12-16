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
	"time"
)

// fakeCluster is a cluster.sh that logs each call. A file fail-STEP-NAME
// next to it fails that step of cluster NAME, slow-create-NAME makes that
// create wait for SIGTERM, from when it writes waiting-NAME, and
// hold-create-NAME makes it wait for go-NAME.
const fakeCluster = `#!/bin/sh
d=$(dirname "$0")
echo "$1 $2" >>"$d/calls"
if [ -e "$d/fail-$1-$2" ]; then echo "cannot $1 $2" >&2; exit 1; fi
case $1 in
create)
  while [ -e "$d/hold-create-$2" ] && [ ! -e "$d/go-$2" ]; do sleep 0.1; done
  mkdir -p "$3" && touch "$3/kubeconfig"
  if [ -e "$d/slow-create-$2" ]; then
    trap 'kill $!; echo "stopped $2" >>"$d/calls"; exit 143' TERM
    sleep 60 >/dev/null 2>&1 &
    touch "$d/waiting-$2"
    wait
  fi ;;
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
	p := &Pool{root: root, dir: filepath.Join(root, "pool"), runtime: filepath.Join(bin, "podman"),
		slots: make(chan struct{}, poolSlots), halt: make(chan struct{})}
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
	if err := p.close(t.Context()); err != nil {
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
			if err := p.close(t.Context()); tc.closeErr == "" && err != nil || !strings.Contains(fmt.Sprint(err), tc.closeErr) {
				t.Errorf("close() = %v, want an error with %q", err, tc.closeErr)
			}
			if got := slices.Contains(calls(t, hack), "delete "+p1); got != tc.deleted {
				t.Errorf("%s deleted: %v, want %v", p1, got, tc.deleted)
			}
		})
	}
}

// TestPoolTake takes the clusters of two variants: the second is the one
// made while the first ran, the third is stopped at the end, and all are
// deleted.
func TestPoolTake(t *testing.T) {
	name := func(i int) string { return fmt.Sprintf("%s-p%d", ClusterName, i) }
	p, recs, hack := pool(t, "slow-create-"+name(3))
	for i, v := range []string{"v1", "v2"} {
		dir := filepath.Join(t.TempDir(), v, "cluster")
		c, err := p.take(t.Context(), dir, recs)
		if err != nil {
			t.Fatalf("take() for %s: %v", v, err)
		}
		if c.Name != name(i+1) || c.Dir != dir || !slices.Equal(c.Images, []string{recs[0].Image + "@digest"}) {
			t.Errorf("take() for %s = %s in %s with %q, want %s in %s", v, c.Name, c.Dir, c.Images, name(i+1), dir)
		}
		if _, err := os.Stat(filepath.Join(dir, "kubeconfig")); err != nil {
			t.Errorf("take() for %s: %v", v, err)
		}
		p.release(t.Context(), c)
	}
	if _, ok := WaitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(hack, "waiting-"+name(3))); return err == nil }); !ok {
		t.Fatalf("%s's create did not start in 30 s", name(3))
	}
	if err := p.close(t.Context()); err != nil {
		t.Errorf("close() = %v", err)
	}
	want := []string{"create " + name(1), "create " + name(2), "create " + name(3), "delete " + name(1), "delete " + name(2),
		"delete " + name(3), "load " + name(1), "load " + name(2), "stopped " + name(3)}
	if got := calls(t, hack); !slices.Equal(got, want) {
		t.Errorf("cluster.sh calls %q, want %q", got, want)
	}
}

// TestPoolSpareErrors fails a step of the cluster made for the second
// variant and reads the error of its take.
func TestPoolSpareErrors(t *testing.T) {
	p2 := ClusterName + "-p2"
	for _, tc := range []struct {
		name, fail string
		err        string // in the error of the take
		deleted    bool
	}{
		{name: "create", fail: "fail-create-" + p2, err: "making cluster " + p2 + ": hack/kind/cluster.sh create " + p2},
		{name: "load", fail: "fail-load-" + p2, err: "cannot load " + p2, deleted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, recs, hack := pool(t, tc.fail)
			var err error
			for range 2 {
				var c *Cluster
				c, err = p.take(t.Context(), filepath.Join(t.TempDir(), "cluster"), recs)
				if c != nil {
					p.release(t.Context(), c)
				}
			}
			if !strings.Contains(fmt.Sprint(err), tc.err) || p.next != nil {
				t.Errorf("take() = %v and a next cluster %v, want an error with %q and none", err, p.next != nil, tc.err)
			}
			if err := p.close(t.Context()); err != nil {
				t.Errorf("close() = %v", err)
			}
			if got := slices.Contains(calls(t, hack), "delete "+p2); got != tc.deleted {
				t.Errorf("%s deleted: %v, want %v", p2, got, tc.deleted)
			}
		})
	}
}

// TestPoolSpareFails fails the create of the cluster made for a variant
// that never comes, and reads the error of close.
func TestPoolSpareFails(t *testing.T) {
	p2 := ClusterName + "-p2"
	p, recs, _ := pool(t, "fail-create-"+p2)
	c, err := p.take(t.Context(), filepath.Join(t.TempDir(), "cluster"), recs)
	if err != nil {
		t.Fatalf("take() = %v", err)
	}
	p.release(t.Context(), c)
	if _, ok := WaitFor(30*time.Second, func() bool { return len(p.next) == 1 }); !ok {
		t.Fatalf("%s's create did not end in 30 s", p2)
	}
	want := "making cluster " + p2 + ": hack/kind/cluster.sh create " + p2
	if err := p.close(t.Context()); !strings.Contains(fmt.Sprint(err), want) {
		t.Errorf("close() = %v, want an error with %q", err, want)
	}
}
