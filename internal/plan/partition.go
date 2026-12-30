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

package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// PartitionFinalizer is on every AddressPartition.
const PartitionFinalizer = "dra.voip/address-partition"

// Partitions reads and writes AddressPartitions; *kube.AddressPartitions is one.
type Partitions interface {
	Get(ctx context.Context, name string) (*v1alpha1.AddressPartition, error)
	Create(ctx context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error)
	Update(ctx context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error)
}

// Claimer claims the media ports of blocks for their record in the
// AddressPartitions of their advertisedIPs. RevocationRef goes into each
// range on ports that another record had, in a range or only in a block.
// A nil Claimer claims nothing.
type Claimer struct {
	Partitions    Partitions
	RevocationRef string
}

// claim gives r the ports of each block of blocks that is not retired. It
// fails, and leaves the partition of that address as it is, when another
// range in effect, or a block of another record that is not retired clean,
// has one of them.
func (c *Claimer) claim(ctx context.Context, cl Client, r *Record, blocks []v1alpha1.BlockEntry) error {
	if c == nil {
		return nil
	}
	rs, err := cl.List(ctx)
	if err != nil {
		return err
	}
	// The blocks of other records by advertisedIP, as ranges: a record
	// that never claimed has its ports only there.
	had := map[string][]v1alpha1.AddressRange{}
	for _, x := range rs {
		if x.Name == r.Name || x.Realm != r.Realm {
			continue
		}
		for _, e := range x.Blocks {
			had[e.AdvertisedIP] = append(had[e.AdvertisedIP],
				v1alpha1.AddressRange{First: e.MediaFirst, Last: e.MediaLast, Record: x.Name, Retired: e.Retired && x.RetiredClean[e.Name]})
		}
	}
	byIP := map[string][]v1alpha1.BlockEntry{}
	var ips []string
	for _, e := range blocks {
		if e.Retired {
			continue
		}
		if byIP[e.AdvertisedIP] == nil {
			ips = append(ips, e.AdvertisedIP)
		}
		byIP[e.AdvertisedIP] = append(byIP[e.AdvertisedIP], e)
	}
	for _, ip := range ips {
		if err := c.claimAt(ctx, r, ip, byIP[ip], had[ip]); err != nil {
			return err
		}
	}
	return nil
}

func (c *Claimer) claimAt(ctx context.Context, r *Record, ip string, blocks []v1alpha1.BlockEntry, had []v1alpha1.AddressRange) error {
	name := v1alpha1.AddressPartitionName(r.Realm, ip)
	for {
		ap, err := c.Partitions.Get(ctx, name)
		create := errors.Is(kubeError(err), ErrNotFound)
		if create {
			ap, err = &v1alpha1.AddressPartition{
				ObjectMeta: metav1.ObjectMeta{Name: name, Finalizers: []string{PartitionFinalizer}},
				Spec:       v1alpha1.AddressPartitionSpec{Realm: r.Realm, AdvertisedIP: ip},
			}, nil
		}
		if err != nil {
			return fmt.Errorf("AddressPartition %s: %w", name, err)
		}
		n := len(ap.Spec.Ranges)
		for _, e := range blocks {
			if err := c.add(&ap.Spec, r.Name, e, had); err != nil {
				return fmt.Errorf("AddressPartition %s: block %s: %w", name, e.Name, err)
			}
		}
		if len(ap.Spec.Ranges) == n {
			return nil
		}
		if create {
			_, err = c.Partitions.Create(ctx, ap)
		} else {
			_, err = c.Partitions.Update(ctx, ap)
		}
		// Another write came first: judge the ranges again as they are now.
		if err = kubeError(err); !errors.Is(err, ErrConflict) && !errors.Is(err, ErrExists) {
			return err
		}
	}
}

// add appends the range of block e of record to s, unless one in effect
// gives it to the record already. had lists more ranges of other records.
func (c *Claimer) add(s *v1alpha1.AddressPartitionSpec, record string, e v1alpha1.BlockEntry, had []v1alpha1.AddressRange) error {
	if s.Has(record, e.MediaFirst, e.MediaLast) {
		return nil
	}
	a := v1alpha1.AddressRange{First: e.MediaFirst, Last: e.MediaLast, Record: record}
	for _, r := range slices.Concat(s.Ranges, had) {
		switch {
		case !r.Overlaps(a.First, a.Last):
		case !r.Retired:
			return fmt.Errorf("ports %d to %d overlap %d to %d of %s", a.First, a.Last, r.First, r.Last, r.Record)
		case r.Record != record && c.RevocationRef == "":
			return fmt.Errorf("%s had ports %d to %d: revoke their forwarding at the ingress and name its evidence with -revocation-ref",
				r.Record, r.First, r.Last)
		case r.Record != record:
			a.RevocationRef = c.RevocationRef
		}
	}
	s.Ranges = append(s.Ranges, a)
	return nil
}

// ReleaseRange retires the range in effect of record name that starts at
// port first of the advertised address ip, so that another record can
// claim its ports, and reports whether it retired the range. It fails if
// the record has a block on the range that is not retired clean. After the
// release, and on ranges released before, only a block without a range in
// effect counts, and it fails if the record has some of the ports in
// effect again.
func ReleaseRange(ctx context.Context, c Client, parts Partitions, name, ip string, first int64) (bool, error) {
	released := false
	for {
		r, ap, err := recordAndPartition(ctx, c, parts, name, ip)
		if err != nil {
			if released {
				err = fmt.Errorf("the range is released, but looking for blocks on its ports failed: %w; run release-range again", err)
			}
			return released, err
		}
		i := -1
		var old []v1alpha1.AddressRange
		for j, a := range ap.Spec.Ranges {
			switch {
			case a.Record != name || a.First != first:
			case a.Retired:
				old = append(old, a)
			default:
				i = j
			}
		}
		if released || i < 0 {
			if len(old) == 0 {
				return released, fmt.Errorf("AddressPartition %s has no range of %s that starts at port %d", ap.Name, name, first)
			}
			return released, errors.Join(notInEffect(name, ap, old[len(old)-1]), covered(r, ap, old))
		}
		if err := unused(r, ip, ap.Spec.Ranges[i]); err != nil {
			return false, fmt.Errorf("%w; retire it, and wait until its node reports it retired clean", err)
		}
		ap.Spec.Ranges[i].Retired = true
		// Once it is written, look at the record and the partition again.
		if _, err = parts.Update(ctx, ap); !errors.Is(kubeError(err), ErrConflict) {
			if err != nil {
				return false, err
			}
			released = true
		}
	}
}

// recordAndPartition reads record name, then the partition of ip in its
// realm, so that a range claimed for a block of the record is in it.
func recordAndPartition(ctx context.Context, c Client, parts Partitions, name, ip string) (*Record, *v1alpha1.AddressPartition, error) {
	r, err := c.Get(ctx, name)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	ap, err := parts.Get(ctx, v1alpha1.AddressPartitionName(r.Realm, ip))
	if err != nil {
		return nil, nil, fmt.Errorf("AddressPartition of %s: %w", ip, err)
	}
	return r, ap, nil
}

// notInEffect fails if record name has a range in effect on ports of a.
func notInEffect(name string, ap *v1alpha1.AddressPartition, a v1alpha1.AddressRange) error {
	for _, x := range ap.Spec.Ranges {
		if x.Record == name && !x.Retired && x.Overlaps(a.First, a.Last) {
			return fmt.Errorf("%s has ports %d to %d in effect: leave their forwarding at the ingress as it is", name, x.First, x.Last)
		}
	}
	return nil
}

// covered fails if r has a block on one of the ranges old of ap that is not
// retired clean and has no range in effect.
func covered(r *Record, ap *v1alpha1.AddressPartition, old []v1alpha1.AddressRange) error {
	bare := *r
	bare.Blocks = slices.DeleteFunc(slices.Clone(r.Blocks), func(e v1alpha1.BlockEntry) bool {
		return ap.Spec.Has(r.Name, e.MediaFirst, e.MediaLast)
	})
	for _, a := range old {
		if err := unused(&bare, ap.Spec.AdvertisedIP, a); err != nil {
			return fmt.Errorf("%w and has no range in effect; run add-block -address-partitions again to claim its ports", err)
		}
	}
	return nil
}

// unused fails if r has a block on range a of ip that is not retired clean.
func unused(r *Record, ip string, a v1alpha1.AddressRange) error {
	for _, e := range r.Blocks {
		if e.AdvertisedIP == ip && a.Overlaps(e.MediaFirst, e.MediaLast) && (!e.Retired || !r.RetiredClean[e.Name]) {
			return fmt.Errorf("%s still has block %s on ports %d to %d, which is not retired clean", r.Name, e.Name, e.MediaFirst, e.MediaLast)
		}
	}
	return nil
}
