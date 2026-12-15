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

// Pool gives each variant a cluster of its own. With DRAVOIP_E2E_PREBUILD=1
// it names them ClusterName plus -p1, -p2 and so on, and deletes them in
// the background.
type Pool struct {
	root, runtime string
	on            bool
	n             int

	deletes sync.WaitGroup
	mu      sync.Mutex
	errs    []error // of the deletes
}

type made struct {
	c   *Cluster // nil if nothing is left to delete
	err error
}

// NewPool returns a pool that, when t ends, waits for the deletes and
// fails t if one failed.
func NewPool(t *testing.T, root string) *Pool {
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	p := &Pool{root: root, runtime: rt.Name, on: os.Getenv("DRAVOIP_E2E_PREBUILD") == "1"}
	t.Cleanup(func() {
		if err := p.close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

// Cluster is NewCluster from the pool.
func (p *Pool) Cluster(t *testing.T, dir string, recs []ImageRecord, seed uint64) *Cluster {
	if !p.on {
		return NewCluster(t, p.root, dir, recs, seed)
	}
	start := time.Now()
	m := p.build(t.Context(), p.name(), dir, recs)
	c := m.c
	if c != nil {
		t.Cleanup(func() { p.release(t.Context(), c) })
	}
	if m.err != nil {
		t.Fatal(m.err)
	}
	t.Logf("cluster %s, waited %.1f s", c.Name, time.Since(start).Seconds())
	c.install(t, seed)
	return c
}

func (p *Pool) name() string {
	p.n++
	return fmt.Sprintf("%s-p%d", ClusterName, p.n)
}

// build makes cluster name in dir. A cluster whose create its context
// stopped is deleted too, since the create may have left some of it.
func (p *Pool) build(ctx context.Context, name, dir string, recs []ImageRecord) made {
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
	return made{c: c, err: fmt.Errorf("making cluster %s: %w", name, err)}
}

// release deletes c in the background, also after ctx ends.
func (p *Pool) release(ctx context.Context, c *Cluster) {
	p.deletes.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteLimit)
		defer cancel()
		if err := c.delete(ctx); err != nil {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.errs = append(p.errs, err)
		}
	})
}

// close waits for the deletes.
func (p *Pool) close() error {
	p.deletes.Wait()
	return errors.Join(p.errs...)
}
