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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// AddBlock appends to record name the blocks that out plans for it after
// the ones it has, unless one collides with the blocks of any record, and
// returns them. Without such blocks it writes nothing. Given sets, it
// first creates the planned blocks' sets and waits for the Kamailio
// executor to load them, so that Kamailio has a block's set before a node
// offers the block. Once the record has every planned block, it disables
// the sets of the retired blocks that the record's status lists retired,
// and fails if a block that is not retired collides or a relay runs on a
// block that neither a record nor out has, or on one of the record's on a
// node that never owned it or at a later incarnation than the last owner's.
// It adds none while such a relay runs, or one on a missing block that the
// last owner did not start. It claims the ports of every planned block before
// it writes one, and again after, when it also looks for collisions and
// relays once more. It stops before a block that has ports of a retired one
// it adds, which that one's node must first report clean, and fails.
func AddBlock(ctx context.Context, c Client, sets Sets, claims *Claimer, out *Output, name string) ([]v1alpha1.BlockEntry, error) {
	i := slices.IndexFunc(out.Records, func(r OutputRecord) bool { return r.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("the plan has no record %s", name)
	}
	planned := out.Records[i]
	for {
		r, err := c.Get(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		n := len(r.Blocks)
		switch {
		case n > len(planned.Blocks) || !slices.Equal(r.Blocks, planned.Blocks[:n]):
			return nil, fmt.Errorf("%s: its %d blocks are not the first of the %d the plan has", name, n, len(planned.Blocks))
		case ownerNode(r) != planned.NodeName:
			return nil, fmt.Errorf("%s is %s, not on node %s as planned", name, describe(r.Owners), planned.NodeName)
		case n == len(planned.Blocks):
			// A collision or a relay is reported after the rest, which a
			// restore needs.
			hit := errors.Join(checkHeld(ctx, c, r), checkRelays(ctx, c, out, r.Blocks, neverOwner(r)))
			if err := claims.claim(ctx, c, r, planned.Blocks); err != nil {
				return nil, errors.Join(hit, err)
			}
			if err := addSets(ctx, sets, planned.Blocks); err != nil {
				return nil, errors.Join(hit, err)
			}
			return nil, errors.Join(hit, disableRetired(ctx, c, sets, r))
		}
		missing := planned.Blocks[n:]
		if err := checkRelays(ctx, c, out, missing, notLastOwner(r)); err != nil {
			return nil, err
		}
		add, reused, err := beforeReuse(r, missing)
		if err != nil {
			return nil, err
		}
		if err := checkNew(ctx, c, r, add); err != nil {
			return nil, err
		}
		if err := claims.claim(ctx, c, r, planned.Blocks); err != nil {
			return nil, err
		}
		if err := addSets(ctx, sets, planned.Blocks); err != nil {
			return nil, err
		}
		// The wait for the sets can be long: check again for relays and for
		// blocks that other records gained meanwhile. After the claim, a
		// record that released these ports can gain none that its node
		// publishes.
		if err := checkRelays(ctx, c, out, missing, notLastOwner(r)); err != nil {
			return nil, err
		}
		if err := checkNew(ctx, c, r, add); err != nil {
			return nil, err
		}
		had := *r
		r.Blocks = append(r.Blocks, add...)
		err = c.Update(ctx, r)
		if errors.Is(err, ErrConflict) {
			// Judge the record again as it is now.
			continue
		}
		if err != nil {
			return add, err
		}
		// The record must have a range in effect for its new blocks.
		if err := claims.claim(ctx, c, r, planned.Blocks); err != nil {
			return add, fmt.Errorf("the new blocks are in %s, but claiming their ports again failed: %w", name, err)
		}
		// Of two add-blocks at once, the last to write sees the other's blocks.
		var errs []error
		if err := checkNew(ctx, c, &had, add); err != nil {
			errs = append(errs, fmt.Errorf("the new blocks are in %s, but the check for collisions after the write failed: %w", name, err))
		}
		if err := checkRelays(ctx, c, out, missing, notLastOwner(r)); err != nil {
			errs = append(errs, fmt.Errorf("the new blocks are in %s, but the check for relays after the write failed; "+
				"run again, add-block does not report a relay of an earlier owner: %w", name, err))
		}
		if len(errs) > 0 {
			return add, errors.Join(errs...)
		}
		if reused != "" {
			return add, fmt.Errorf("%d of the %d missing blocks are in %s; the next has ports of the retired block %s: wait until status.retiredBlocks names %s with clean true, then run add-block again",
				len(add), len(missing), name, reused, reused)
		}
		return add, nil
	}
}

// beforeReuse returns the blocks of add, new to r, that come before the
// first one with ports of a retired block earlier in add, and that retired
// block's name; without such a one, all of add.
func beforeReuse(r *Record, add []v1alpha1.BlockEntry) ([]v1alpha1.BlockEntry, string, error) {
	var before []endpoint.Placed
	for i, e := range add {
		cand, err := placed(r, ownerNode(r), e)
		if err != nil {
			return nil, "", fmt.Errorf("planned block %s: %w", e.Name, err)
		}
		for _, p := range before {
			if slices.ContainsFunc(endpoint.Collisions([]endpoint.Placed{p}, nil, cand), func(c endpoint.Collision) bool { return c.Rule == endpoint.RuleRetiredUnclean }) {
				return add[:i], p.Name, nil
			}
		}
		before = append(before, cand)
	}
	return add, "", nil
}

// notOwner is the error for a relay of who on a block of a record.
const notOwner = "%s, which does not own the record, has a relay on its block %s: wait for its end, or fence its machine and delete the RelayEpoch"

// laterOwner is the error for a relay on a block of a record with an older owner.
const laterOwner = "node %s has a relay on block %s at incarnation %d, later than the last owner's: reenroll the record first, or, if its machine is fenced, delete the RelayEpoch"

// neverOwner refuses a relay unless its node is or was an owner of r, and one
// of a later incarnation than the last owner's.
func neverOwner(r *Record) func(v1alpha1.RelayEpochSpec) string {
	last := r.Owners[len(r.Owners)-1]
	return func(s v1alpha1.RelayEpochSpec) string {
		if s.Incarnation > last.Incarnation {
			return fmt.Sprintf(laterOwner, s.Node, s.Block, s.Incarnation)
		}
		if !slices.ContainsFunc(r.Owners, func(o Owner) bool { return o.NodeName == s.Node }) {
			return fmt.Sprintf(notOwner, "node "+s.Node, s.Block)
		}
		return ""
	}
}

// notLastOwner refuses a relay unless its node is that of r's last owner, and
// one of a later incarnation, or of one at which another machine owned r.
func notLastOwner(r *Record) func(v1alpha1.RelayEpochSpec) string {
	last := r.Owners[len(r.Owners)-1]
	return func(s v1alpha1.RelayEpochSpec) string {
		if s.Incarnation > last.Incarnation {
			return fmt.Sprintf(laterOwner, s.Node, s.Block, s.Incarnation)
		}
		if s.Node != last.NodeName {
			return fmt.Sprintf(notOwner, "node "+s.Node, s.Block)
		}
		for _, o := range r.Owners {
			if o.Incarnation == s.Incarnation && o.MachineUUID != last.MachineUUID {
				return fmt.Sprintf(notOwner, fmt.Sprintf("machine %s of node %s", o.MachineUUID, s.Node), s.Block)
			}
		}
		return ""
	}
}

// checkRelays fails for each relay that has not ended on a block that neither
// a record nor out, if there is one, has, or on one of blocks if refuse says
// why.
func checkRelays(ctx context.Context, c Client, out *Output, blocks []v1alpha1.BlockEntry, refuse func(v1alpha1.RelayEpochSpec) string) error {
	relays, err := c.Relays(ctx)
	if err != nil {
		return err
	}
	rs, err := c.List(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, r := range rs {
		for _, b := range r.Blocks {
			known[b.Name] = true
		}
	}
	which := "no record has"
	if out != nil {
		which = "neither a record nor the plan has"
		for _, r := range out.Records {
			for _, b := range r.Blocks {
				known[b.Name] = true
			}
		}
	}
	var errs []error
	for _, re := range relays {
		if re.Status.Node.Phase == "Ended" {
			continue
		}
		ours := slices.ContainsFunc(blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == re.Spec.Block })
		switch {
		case !known[re.Spec.Block]:
			errs = append(errs, fmt.Errorf("RelayEpoch %s: node %s has a relay on block %s, which %s", re.Name, re.Spec.Node, re.Spec.Block, which))
		case ours:
			if why := refuse(re.Spec); why != "" {
				errs = append(errs, fmt.Errorf("RelayEpoch %s: %s", re.Name, why))
			}
		}
	}
	return errors.Join(errs...)
}

// disableRetired disables the set of each block of r that r's status
// lists retired, as retire does once the node reports it.
func disableRetired(ctx context.Context, c Client, sets Sets, r *Record) error {
	if sets == nil {
		return nil
	}
	for _, e := range r.Blocks {
		if _, ok := r.RetiredClean[e.Name]; !ok {
			continue
		}
		if _, err := DisableSet(ctx, c, sets, r.Name, e.Name); err != nil {
			return err
		}
	}
	return nil
}

func ownerNode(r *Record) string {
	if len(r.Owners) == 0 {
		return ""
	}
	return r.Owners[len(r.Owners)-1].NodeName
}

// checkNew fails with a line for each collision of the blocks add of r
// with the blocks of every record, retired ones included.
func checkNew(ctx context.Context, c Client, r *Record, add []v1alpha1.BlockEntry) error {
	rs, err := c.List(ctx)
	if err != nil {
		return err
	}
	rs = append(slices.DeleteFunc(slices.Clone(rs), func(x *Record) bool { return x.Name == r.Name }), r)
	var existing []endpoint.Placed
	var host []endpoint.HostListener
	for _, x := range rs {
		node := ownerNode(x)
		if !slices.ContainsFunc(host, func(h endpoint.HostListener) bool { return h.Node == node }) {
			host = append(host, endpoint.NodeHostListeners(node)...)
		}
		for _, e := range x.Blocks {
			p, err := placed(x, node, e)
			if err != nil {
				return fmt.Errorf("%s block %s: %w", x.Name, e.Name, err)
			}
			existing = append(existing, p)
		}
	}
	var errs []error
	for _, e := range add {
		cand, err := placed(r, ownerNode(r), e)
		if err != nil {
			return fmt.Errorf("planned block %s: %w", e.Name, err)
		}
		for _, col := range endpoint.Collisions(existing, host, cand) {
			errs = append(errs, errors.New(col.String()))
		}
		existing = append(existing, cand)
	}
	return errors.Join(errs...)
}

// checkHeld is checkNew for the blocks of r that are not retired.
func checkHeld(ctx context.Context, c Client, r *Record) error {
	rest := *r
	rest.Blocks = nil
	var held []v1alpha1.BlockEntry
	for _, e := range r.Blocks {
		if e.Retired {
			rest.Blocks = append(rest.Blocks, e)
		} else {
			held = append(held, e)
		}
	}
	return checkNew(ctx, c, &rest, held)
}

func placed(r *Record, node string, e v1alpha1.BlockEntry) (endpoint.Placed, error) {
	b, err := endpoint.ParseBlockEntry(v1alpha1.EndpointOwnershipSpec{Realm: r.Realm, LocalIP: r.LocalIP}, e)
	p := endpoint.Placed{Node: node, Name: e.Name, Block: b, Retired: e.Retired}
	if clean, ok := r.RetiredClean[e.Name]; ok {
		p.Clean = &clean
	}
	return p, err
}

// Retire sets retired on the block of record name, and reports whether it
// was not retired before.
func Retire(ctx context.Context, c Client, name, block string) (bool, error) {
	for {
		r, err := c.Get(ctx, name)
		if err != nil {
			return false, fmt.Errorf("%s: %w", name, err)
		}
		i := slices.IndexFunc(r.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == block })
		switch {
		case i < 0:
			return false, fmt.Errorf("%s has no block %s", name, block)
		case r.Blocks[i].Retired:
			return false, nil
		}
		r.Blocks[i].Retired = true
		if err := c.Update(ctx, r); !errors.Is(err, ErrConflict) {
			return err == nil, err
		}
	}
}

// AckConflicts sets conflictAck of record name to its number of conflicts.
// Like Reenroll, it fails if more conflicts come while it writes.
func AckConflicts(ctx context.Context, c Client, name string) (Ack, error) {
	seen := int64(-1)
	for {
		r, err := c.Get(ctx, name)
		if err != nil {
			return Ack{}, fmt.Errorf("%s: %w", name, err)
		}
		if seen >= 0 && r.Conflicts > seen {
			return Ack{}, fmt.Errorf("%s got %d more conflicts while it was being written; look at them and run ack-conflicts again",
				name, r.Conflicts-seen)
		}
		seen = r.Conflicts
		a := Ack{From: r.ConflictAck, To: r.Conflicts}
		if a.From == a.To {
			return a, nil
		}
		r.ConflictAck = r.Conflicts
		if err := c.Update(ctx, r); !errors.Is(err, ErrConflict) {
			return a, err
		}
	}
}
