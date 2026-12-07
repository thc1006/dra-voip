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
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// ReadyzAddr is the loopback address of /readyz, for the kubelet's probe.
var ReadyzAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(endpoint.NodeReadyzPort))

// Plugin is the kubelet plugin helper as far as publishing goes.
type Plugin interface {
	PublishResources(ctx context.Context, r resourceslice.DriverResources) error
	Stop()
}

// Publisher publishes the node's entries through a Plugin started for the
// Node's UID. The slice controller looks the UID up only once, so a Node
// with a new UID gets a new Plugin.
type Publisher struct {
	Node  string
	Start func(ctx context.Context, uid types.UID) (Plugin, error)

	mu        sync.Mutex
	uid       types.UID
	plugin    Plugin
	published atomic.Bool
}

// Publish publishes entries for the Node with uid.
func (p *Publisher) Publish(ctx context.Context, uid types.UID, entries []Entry) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.plugin != nil && p.uid != uid {
		p.plugin.Stop()
		p.plugin = nil
	}
	if p.plugin == nil {
		plugin, err := p.Start(ctx, uid)
		if err != nil {
			return err
		}
		p.plugin, p.uid = plugin, uid
	}
	if err := p.plugin.PublishResources(ctx, Resources(p.Node, entries)); err != nil {
		return err
	}
	p.published.Store(true)
	return nil
}

// Readyz answers /readyz: 200 once a Publish went through, 503 before.
func (p *Publisher) Readyz(w http.ResponseWriter, _ *http.Request) {
	if !p.published.Load() {
		http.Error(w, "nothing published yet", http.StatusServiceUnavailable)
	}
}
