//go:build linux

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

package node

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
)

// Driver is dra-voip-node's kubelet plugin. It hands each call to the
// Node of the record this node owns, once there is one; before that, it
// prepares and unprepares nothing and asks the kubelet to call again.
type Driver struct {
	node  atomic.Pointer[Node]
	calls sync.WaitGroup // the kubelet's calls in flight
}

var _ kubeletplugin.DRAPlugin = (*Driver)(nil)

// errNoRecord says that no record of this node is served yet.
var errNoRecord = fmt.Errorf("%w: no record of this node is served yet", reconcile.ErrRetry)

// PrepareResourceClaims prepares claims through the Node, if any.
func (d *Driver) PrepareResourceClaims(ctx context.Context, claims []*resourceapi.ResourceClaim) (map[types.UID]kubeletplugin.PrepareResult, error) {
	d.calls.Add(1)
	defer d.calls.Done()
	if n := d.node.Load(); n != nil {
		return n.PrepareResourceClaims(ctx, claims)
	}
	out := make(map[types.UID]kubeletplugin.PrepareResult, len(claims))
	for _, c := range claims {
		out[c.UID] = kubeletplugin.PrepareResult{Err: errNoRecord}
	}
	return out, nil
}

// UnprepareResourceClaims unprepares claims through the Node, if any.
func (d *Driver) UnprepareResourceClaims(ctx context.Context, claims []kubeletplugin.NamespacedObject) (map[types.UID]error, error) {
	d.calls.Add(1)
	defer d.calls.Done()
	if n := d.node.Load(); n != nil {
		return n.UnprepareResourceClaims(ctx, claims)
	}
	out := make(map[types.UID]error, len(claims))
	for _, c := range claims {
		out[c.UID] = errNoRecord
	}
	return out, nil
}

// HandleError logs errors of the helper's background work.
func (d *Driver) HandleError(_ context.Context, err error, msg string) {
	slog.Error(msg, "err", err)
}

// WatchHealthStatus declines: blocks have no device health.
func (d *Driver) WatchHealthStatus(context.Context, chan<- kubeletplugin.DeviceHealthReport) error {
	return kubeletplugin.ErrHealthNotSupported
}

// entries are the blocks of n's record to publish, with their states.
func (n *Node) entries(ctx context.Context) ([]publish.Entry, error) {
	var out []publish.Entry
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			blk, err := n.blockOf(tx.tx, b.Name)
			if err != nil {
				return err
			}
			out = append(out, publish.Entry{Name: b.Name, Block: blk, State: b.State})
		}
		return nil
	})
	return out, err
}
