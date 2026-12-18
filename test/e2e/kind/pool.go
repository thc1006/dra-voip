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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// The longest a cluster may take to be made, past cluster.sh's 900 s wait
// for another create's nodes, and to be deleted, past its 6 minutes of
// waits for the nodes to stop.
const (
	makeLimit   = 20 * time.Minute
	deleteLimit = 10 * time.Minute
)

// inotifyNeed is three clusters' inotify instances, at most 99 each measured.
const inotifyNeed = 3 * 99

// poolSlots is how many clusters a pool has at once, from create to the end
// of a delete: the running one and the next, or one being deleted.
const poolSlots = 2

// Pool gives each variant a cluster of its own. With DRAVOIP_E2E_PREBUILD=1
// it makes the next variant's cluster while a variant runs, as ClusterName
// plus -p1, -p2 and so on, and deletes clusters in the background.
type Pool struct {
	root, dir, runtime string
	on                 bool
	n                  int
	next               chan made // the cluster being made, if any
	stop               context.CancelFunc

	slots   chan struct{} // one for each cluster until it is deleted
	halt    chan struct{} // closed when a cluster may be left
	halted  sync.Once
	deletes sync.WaitGroup
	mu      sync.Mutex
	errs    []error // of the deletes
}

type made struct {
	c   *Cluster // nil if nothing is left to delete
	err error
}

// NewPool returns a pool that makes its clusters in dir. When t ends, it
// stops the cluster being made and waits for the deletes, and fails t if
// one failed or a cluster not taken could not be made.
func NewPool(t *testing.T, root, dir string) *Pool {
	return newPool(t, root, dir, "/proc/sys/fs/inotify/max_user_instances")
}

// newPool is NewPool with limit in place of fs.inotify.max_user_instances.
func newPool(t *testing.T, root, dir, limit string) *Pool {
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	p := &Pool{root: root, dir: dir, runtime: rt.Name, on: os.Getenv("DRAVOIP_E2E_PREBUILD") == "1",
		slots: make(chan struct{}, poolSlots), halt: make(chan struct{})}
	if p.on {
		if err := checkInotify(limit); err != nil {
			t.Logf("making each cluster when its variant starts: %v", err)
			p.on = false
		}
	}
	t.Cleanup(func() {
		if err := p.close(t.Context()); err != nil {
			t.Error(err)
		}
	})
	return p
}

// Cluster is NewCluster from the pool: the cluster made for this variant,
// moved to dir.
func (p *Pool) Cluster(t *testing.T, dir string, recs []ImageRecord, seed uint64) *Cluster {
	if !p.on {
		return NewCluster(t, p.root, dir, recs, seed)
	}
	start := time.Now()
	c, err := p.take(t.Context(), dir, recs)
	if c != nil {
		t.Cleanup(func() { p.release(t.Context(), c) })
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cluster %s, waited %.1f s", c.Name, time.Since(start).Seconds())
	c.install(t, seed)
	return c
}

// take returns the cluster made for the next variant, moved to dir, or one
// made now, and then starts making the cluster after it. A failed take starts
// none: after a halt it could only fail too.
func (p *Pool) take(ctx context.Context, dir string, recs []ImageRecord) (*Cluster, error) {
	var m made
	if p.next != nil {
		m = <-p.next
		p.stop()
		p.next = nil
	}
	if m.err == nil && (m.c == nil || !slices.Equal(m.c.Records, recs)) {
		if m.c != nil {
			p.release(ctx, m.c)
		}
		name := p.name()
		m = p.build(ctx, name, filepath.Join(p.dir, name), recs)
	}
	if m.err != nil {
		return m.c, m.err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return m.c, err
	}
	if err := os.Rename(m.c.Dir, dir); err != nil {
		return m.c, err
	}
	m.c.Dir = dir
	p.spare(ctx, recs)
	return m.c, nil
}

func (p *Pool) name() string {
	p.n++
	return fmt.Sprintf("%s-p%d", ClusterName, p.n)
}

// spare starts making a cluster for the next variant.
func (p *Pool) spare(ctx context.Context, recs []ImageRecord) {
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	name, next := p.name(), make(chan made, 1)
	p.next, p.stop = next, stop
	go func() { next <- p.build(ctx, name, filepath.Join(p.dir, name), recs) }()
}

// build makes cluster name in dir. A cluster whose create its context
// stopped is deleted too, since the create may have left some of it.
func (p *Pool) build(ctx context.Context, name, dir string, recs []ImageRecord) made {
	if err := p.reserve(ctx); err != nil {
		return made{err: fmt.Errorf("making cluster %s: %w", name, err)}
	}
	ctx, cancel := context.WithTimeout(ctx, makeLimit)
	defer cancel()
	c, err := makeCluster(ctx, p.root, p.runtime, name, dir, recs)
	if err == nil {
		return made{c: c}
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("%w: %w", context.Cause(ctx), err)
		if c == nil {
			c = &Cluster{Root: p.root, Dir: dir, Name: name}
		}
	}
	if c == nil {
		// cluster.sh create deletes what a failed create made, but may fail to.
		p.halted.Do(func() { close(p.halt) })
	}
	return made{c: c, err: fmt.Errorf("making cluster %s: %w", name, err)}
}

// release deletes c in the background, also after ctx ends.
func (p *Pool) release(ctx context.Context, c *Cluster) {
	p.deletes.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteLimit)
		defer cancel()
		if err := c.delete(ctx); err != nil {
			p.halted.Do(func() { close(p.halt) })
			p.mu.Lock()
			defer p.mu.Unlock()
			p.errs = append(p.errs, err)
			return
		}
		<-p.slots
	})
}

// reserve waits for a slot for a cluster, until ctx ends or a cluster may
// have been left.
func (p *Pool) reserve(ctx context.Context) error {
	select {
	case p.slots <- struct{}{}:
		// select picks at random among ready cases: a halt wins here.
		select {
		case <-p.halt:
			<-p.slots
		case <-ctx.Done():
			<-p.slots
		default:
			return nil
		}
	case <-p.halt:
	case <-ctx.Done():
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return errors.New("no more clusters: a create or delete failed and may have left one")
}

// close stops the cluster being made, deletes it, and waits for the
// deletes.
func (p *Pool) close(ctx context.Context) error {
	var errs []error
	if p.next != nil {
		p.stop()
		m := <-p.next
		if m.c != nil {
			p.release(ctx, m.c)
		}
		if m.err != nil && !errors.Is(m.err, context.Canceled) {
			errs = append(errs, m.err)
		}
	}
	p.deletes.Wait()
	return errors.Join(append(errs, p.errs...)...)
}

// checkInotify fails when file, fs.inotify.max_user_instances, allows
// fewer than inotifyNeed: kubelets beside a second cluster then fail to
// start or to register dra-voip-node.
func checkInotify(file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if n < inotifyNeed {
		return fmt.Errorf("DRAVOIP_E2E_PREBUILD=1 needs %s of at least %d, not %d", file, inotifyNeed, n)
	}
	return nil
}
