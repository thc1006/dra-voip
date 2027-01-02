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
	"strings"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// The most retiredClaimUIDs an owner holds, and all owners of a record.
const (
	maxRetiredClaims    = endpoint.MaxBlocks
	maxAllRetiredClaims = 4096
)

// TransferOptions name a record, the machine that takes it over and the
// fencing of the old one. Statement is the administrator's word that the
// old machine has no other copy; to the same machine it is the fencing
// reference when FencingRef is empty.
type TransferOptions struct {
	Realm, LocalIP, Node, MachineUUID string
	FencingRef, Statement             string
}

// Transfer appends an owner with reason transfer, the next incarnation and
// the claims the old node's relays held in the record's blocks, and
// acknowledges the record's conflicts in the same write. It refuses while
// a Pod uses one of those claims or a relay Pod of those blocks on the old
// node is still in the API, or a node reports the record at a later
// incarnation than its last owner's, or at the same one for another machine,
// or the record has an OlderOwner conflict that is not acknowledged. Run again
// with the same fencing reference, it appends nothing, and fails on conflicts
// that came since.
func Transfer(ctx context.Context, c Client, o TransferOptions) (Ack, error) {
	if o.Statement == "" {
		return Ack{}, errors.New("a transfer needs the statement that the old machine has no other copy")
	}
	if err := checkMachine(ctx, c, o.Node, o.MachineUUID); err != nil {
		return Ack{}, err
	}
	name := o.Realm + "." + o.LocalIP
	if err := oneRecord(ctx, c, o.Node, name); err != nil {
		return Ack{}, err
	}
	seen := int64(-1)
	for {
		r, err := c.Get(ctx, name)
		if err != nil {
			return Ack{}, fmt.Errorf("%s: %w", name, err)
		}
		if len(r.Owners) == 0 {
			return Ack{}, fmt.Errorf("%s has no owner to transfer from", name)
		}
		if seen >= 0 && r.Conflicts > seen {
			return Ack{}, fmt.Errorf("%s got %d more conflicts while it was being written; look at them and run transfer again",
				name, r.Conflicts-seen)
		}
		seen = r.Conflicts
		last := r.Owners[len(r.Owners)-1]
		ref := o.FencingRef
		if ref == "" && last.MachineUUID == o.MachineUUID {
			ref = o.Statement
		}
		mine := Owner{MachineUUID: o.MachineUUID, NodeName: o.Node, Incarnation: last.Incarnation + 1, Reason: "transfer", FencingRef: ref}
		a := Ack{From: r.ConflictAck, To: r.Conflicts}
		switch {
		case ref == "":
			return Ack{}, errors.New("a transfer to another machine needs the reference of the old machine's fencing")
		case last.Reason == "transfer" && last.MachineUUID == mine.MachineUUID && last.NodeName == mine.NodeName && last.FencingRef == ref:
			// An earlier run appended it and acknowledged the conflicts
			// then; it may have lost the reply. Later ones are not its own.
			if r.ConflictAck != r.Conflicts {
				return Ack{}, fmt.Errorf("%s was transferred to node %s with this fencing reference, and has %d conflicts since; "+
					"look at them, then run ack-conflicts, or transfer again with a new -fencing-ref", name, o.Node, r.Conflicts-r.ConflictAck)
			}
			return a, nil
		default:
			if err := reportedLater(ctx, c, name, last.MachineUUID, last.Incarnation); err != nil {
				return Ack{}, err
			}
			if len(r.OlderOwner) > 0 {
				return Ack{}, fmt.Errorf("%s has an OlderOwner conflict of node %s: reenroll it on that node first, "+
					"or, if its machine is fenced and cannot come back, run ack-conflicts", name, r.OlderOwner[len(r.OlderOwner)-1].NodeName)
			}
			var blocks []string
			for _, b := range r.Blocks {
				blocks = append(blocks, b.Name)
			}
			held := 0
			for _, w := range r.Owners {
				held += len(w.RetiredClaimUIDs)
			}
			uids, pods, err := c.Claims(ctx, last.NodeName, blocks)
			switch {
			case err != nil:
				return Ack{}, err
			case len(pods) > 0:
				return Ack{}, fmt.Errorf("%s: Pods still use the claims of node %s: %s", name, last.NodeName, strings.Join(pods, ", "))
			case len(uids) > maxRetiredClaims:
				return Ack{}, fmt.Errorf("%s: %d claims to retire, more than %d: %s", name, len(uids), maxRetiredClaims, strings.Join(uids, ", "))
			case held+len(uids) > maxAllRetiredClaims:
				return Ack{}, fmt.Errorf("%s: %d claims to retire besides the %d its owners hold, more than %d in all", name, len(uids), held, maxAllRetiredClaims)
			}
			mine.At, mine.RetiredClaimUIDs = now(), uids
			r.Owners = append(r.Owners, mine)
			a.Appended = true
		}
		r.ConflictAck = r.Conflicts
		// On a conflict, judge the record again as it is now.
		if err := c.Update(ctx, r); !errors.Is(err, ErrConflict) {
			return a, err
		}
	}
}
