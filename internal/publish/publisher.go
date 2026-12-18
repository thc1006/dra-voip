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

package publish

import (
	"context"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

var readyzListener = endpoint.NodeHostListeners("")[0]

// ReadyzAddr is the loopback address of /readyz, for the kubelet's probe.
var ReadyzAddr = netip.AddrPortFrom(readyzListener.BindIP, readyzListener.Port)

// Plugin is the kubelet plugin helper as far as publishing goes.
type Plugin interface {
	PublishResources(ctx context.Context, r resourceslice.DriverResources) error
	Stop()
}

// Publisher publishes the node's entries through a Plugin started for the
// Node's UID. The slice controller looks the UID up only once, so a Node
// with a new UID gets a new Plugin.
type Publisher struct {
	node  string
	ctx   context.Context
	rec   *events.Recorder
	start func(ctx context.Context, uid types.UID) (Plugin, error)

	mu          sync.Mutex
	uid         types.UID
	plugin      Plugin
	pool        resourceslice.Pool // last published
	republished time.Time          // republish's own
	again       atomic.Bool        // see Again
	published   atomic.Bool
	seen        atomic.Bool  // check found the slices match since the plugin started
	checked     atomic.Int64 // when check last compared them, in Unix nanoseconds
	heard       atomic.Int64 // when Watch last got a list or a watch event, in Unix nanoseconds
	silent      atomic.Bool  // Watch found heard over silentAfter ago
	outOfSync   atomic.Bool  // see check
	since       time.Time    // when check found the slices begin to differ; check's own
	unsent      event        // check's own

	storeMu sync.Mutex
	store   cache.Store                                                     // Watch's informer store, once Watch runs
	read    func(ctx context.Context) ([]*resourceapi.ResourceSlice, error) // lists the node's slices from the API, once Watch runs
	changed chan struct{}                                                   // closed when Watch sees a slice added or updated
}

// NewPublisher returns a Publisher for node whose plugins run under ctx,
// the node process's, rather than a Publish call's, and that records
// each publication in rec.
func NewPublisher(ctx context.Context, node string, rec *events.Recorder, start func(ctx context.Context, uid types.UID) (Plugin, error)) *Publisher {
	return &Publisher{node: node, ctx: ctx, rec: rec, start: start, changed: make(chan struct{})}
}

// Publish publishes entries for the Node with uid.
func (p *Publisher) Publish(ctx context.Context, uid types.UID, entries []Entry) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if p.plugin != nil && p.uid != uid {
		p.plugin.Stop()
		p.plugin = nil
		p.published.Store(false)
	}
	if p.plugin == nil {
		plugin, err := p.start(p.ctx, uid)
		if err != nil {
			return err
		}
		p.plugin, p.uid = plugin, uid
		p.seen.Store(false)
	}
	again := p.again.Swap(false)
	r := Resources(p.node, entries)
	p.record(r.Pools[p.node])
	if err := p.plugin.PublishResources(ctx, r); err != nil {
		if again {
			p.again.Store(true)
		}
		return err
	}
	p.pool = r.Pools[p.node]
	p.published.Store(true)
	return nil
}

// Again reports whether Watch asked for a Publish since the last one.
func (p *Publisher) Again() bool { return p.again.Load() }

// record writes a publish-resources event with the taints of each device
// of pool, before pool goes to PublishResources.
func (p *Publisher) record(pool resourceslice.Pool) {
	devices := map[string]string{}
	for _, s := range pool.Slices {
		for _, d := range s.Devices {
			devices[d.Name] = taints(d)
		}
	}
	_ = p.rec.Record("publish-resources", map[string]any{"devices": devices})
}

// Readyz answers /readyz: 200 once Watch found the slices of the running
// plugin as published, 503 before, while they are out of sync or Watch
// got no list or watch event for over silentAfter, when Watch has not
// compared them for over staleAfter, and once the node process's ctx
// ends, which stops the plugin.
func (p *Publisher) Readyz(w http.ResponseWriter, _ *http.Request) {
	if p.ctx.Err() != nil {
		http.Error(w, "plugin stopped", http.StatusServiceUnavailable)
		return
	}
	if !p.published.Load() {
		http.Error(w, "nothing published yet", http.StatusServiceUnavailable)
		return
	}
	if !p.seen.Load() {
		http.Error(w, "ResourceSlices not seen yet", http.StatusServiceUnavailable)
		return
	}
	if time.Since(time.Unix(0, p.checked.Load())) > staleAfter {
		http.Error(w, "ResourceSlices not compared for over "+staleAfter.String(), http.StatusServiceUnavailable)
		return
	}
	if p.silent.Load() {
		http.Error(w, "no ResourceSlice list or watch event for over "+silentAfter.String(), http.StatusServiceUnavailable)
		return
	}
	if p.outOfSync.Load() {
		http.Error(w, "ResourceSlices out of sync", http.StatusServiceUnavailable)
	}
}
