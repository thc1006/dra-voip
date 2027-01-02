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
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Driver is dra-voip-node's kubelet plugin. It hands each call to the
// Node of the record this node owns, once there is one; before that, it
// prepares and unprepares nothing and asks the kubelet to call again.
type Driver struct {
	node   atomic.Pointer[Node]
	calls  sync.WaitGroup // the kubelet's calls in flight
	events *publish.NodeEvents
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

// HandleError logs errors of the helper's background work. The helper's
// slice controller hands over its errors as recoverable ones; each goes
// out as a ResourceSlicePublishFailed Event too.
func (d *Driver) HandleError(ctx context.Context, err error, msg string) {
	if !errors.Is(err, kubeletplugin.ErrRecoverable) {
		slog.Error(msg, "err", err)
		return
	}
	kind := "transient"
	// Dropped fields and invalid slices do not mend on retry.
	if _, ok := errors.AsType[*resourceslice.DroppedFieldsError](err); ok || apierrors.IsInvalid(err) {
		kind = "configuration"
	}
	slog.Error(msg, "err", err, "kind", kind)
	d.events.Send(ctx, corev1.EventTypeWarning, "ResourceSlicePublishFailed", "", fmt.Sprintf("%s, a %s error: %v", msg, kind, err))
}

// WatchHealthStatus declines: blocks have no device health.
func (d *Driver) WatchHealthStatus(context.Context, chan<- kubeletplugin.DeviceHealthReport) error {
	return kubeletplugin.ErrHealthNotSupported
}

// entries are the blocks of n's record to publish, with their states,
// frozen unless the last reconcile found the record neither frozen nor
// to isolate (design L432), and the unretired blocks left out: absent,
// as onHost says their localIP is on no interface and Prepare would
// refuse them, and other, as another authority than this build's grants
// them. An Available block that publishable refuses is left out too;
// AddBlocks reports it. One whose AddressPartition is not read yet, or for
// which the port sysctls could not be read, is frozen, and unread says so.
// One the record does not offer, or an Untrusted one, is frozen too, as
// Prepare refuses it. Every block of another machine's record is left out
// (design L418). The baseline build publishes none: its blocks are not
// granted through DRA.
func (n *Node) entries(tx *ledgerTx, onHost func(netip.Addr) bool) (out, absent, other []publish.Entry, err error) {
	if n.notMine.Load() || endpoint.BuildAuthority != endpoint.AuthorityDRA {
		n.unread.Store(false)
		return nil, nil, nil, nil
	}
	blocks, err := tx.tx.Blocks(n.Record)
	if err != nil {
		return nil, nil, nil, err
	}
	unread := false
	for _, b := range blocks {
		blk, err := n.blockOf(tx.tx, b.Name)
		if err != nil {
			return nil, nil, nil, err
		}
		e := publish.Entry{Name: b.Name, Block: blk, State: b.State, Frozen: b.Untrusted || n.blockFrozen(b.Name)}
		if blk.Authority != endpoint.BuildAuthority {
			if b.State != "Retired" {
				other = append(other, e)
			}
			continue
		}
		if b.State != "Retired" && !onHost(blk.LocalIP) {
			absent = append(absent, e)
			continue
		}
		if b.State == "Available" {
			err := n.publishable(blk)
			if errors.Is(err, errCollides) || errors.Is(err, errNoRange) {
				continue
			}
			if err != nil {
				e.Frozen, unread = true, true
			}
		}
		out = append(out, e)
	}
	n.unread.Store(unread)
	return out, absent, other, nil
}

// blockFrozen reports whether block is published Frozen while it is
// Available, by the last reads of the record.
func (n *Node) blockFrozen(block string) bool {
	// First: judge withholds blocks before it clears frozen.
	if n.frozen.Load() {
		return true
	}
	withheld := n.withheld.Load()
	return withheld != nil && slices.Contains(*withheld, block)
}
