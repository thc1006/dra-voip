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
	"maps"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// AddressPartitions reads AddressPartitions.
type AddressPartitions interface {
	Get(ctx context.Context, name string) (*v1alpha1.AddressPartition, error)
}

// errNoRange says that no range in effect gives a block's ports to its record.
var errNoRange = errors.New("no range in effect gives its ports to the record")

// readPartitions reads the AddressPartition of each advertised address of
// eo. One that cannot be read stays as last read. eo must be read first: a
// block another record's claim did not see is in eo only after that claim,
// so this read then shows the claim.
func (n *Node) readPartitions(ctx context.Context, eo *v1alpha1.EndpointOwnership) error {
	if n.AddressPartitions == nil {
		return nil
	}
	ranges := map[string]v1alpha1.AddressPartitionSpec{}
	if last := n.ranges.Load(); last != nil {
		maps.Copy(ranges, *last)
	}
	read := map[string]bool{}
	var errs []error
	for _, e := range eo.Spec.Blocks {
		if read[e.AdvertisedIP] {
			continue
		}
		read[e.AdvertisedIP] = true
		name := v1alpha1.AddressPartitionName(eo.Spec.Realm, e.AdvertisedIP)
		gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
		ap, err := n.AddressPartitions.Get(gctx, name)
		cancel()
		switch {
		case err == nil:
			ranges[e.AdvertisedIP] = ap.Spec
		case apierrors.IsNotFound(err):
			ranges[e.AdvertisedIP] = v1alpha1.AddressPartitionSpec{}
		default:
			errs = append(errs, fmt.Errorf("%w: read AddressPartition %s: %w", reconcile.ErrRetry, name, err))
		}
	}
	n.ranges.Store(&ranges)
	return errors.Join(errs...)
}

// inRange fails with errNoRange when the AddressPartition of b's
// advertised address, as last read, does not give b's ports to n's record,
// and with another error before its first read.
func (n *Node) inRange(b endpoint.Block) error {
	if n.AddressPartitions == nil {
		return nil
	}
	ip := b.AdvertisedIP.String()
	var s v1alpha1.AddressPartitionSpec
	ok := false
	if last := n.ranges.Load(); last != nil {
		s, ok = (*last)[ip]
	}
	name := v1alpha1.AddressPartitionName(b.Realm, ip)
	if !ok {
		return fmt.Errorf("%w: AddressPartition %s is not read yet", reconcile.ErrRetry, name)
	}
	if !s.Has(n.Record, int64(b.MediaFirst), int64(b.MediaLast)) {
		return fmt.Errorf("block %s: AddressPartition %s: %w", endpoint.DeviceName(b), name, errNoRange)
	}
	return nil
}

// reportNotPublished sends the BlockNotPublished Event of block name.
func (n *Node) reportNotPublished(ctx context.Context, name string, err error) {
	n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "BlockNotPublished", name, err.Error())
}
