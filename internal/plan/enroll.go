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

// Package plan implements the dra-voip-plan subcommands, with which an
// administrator writes the EndpointOwnership records.
package plan

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Finalizer keeps an EndpointOwnership from being deleted.
const Finalizer = "dra.voip/endpoint-ownership"

// Owner is an entry of an EndpointOwnership's spec.owners.
type Owner struct {
	MachineUUID, NodeName  string
	Incarnation            int64
	Reason, At, FencingRef string
	RetiredClaimUIDs       []string
}

// Record is what the subcommands read and write of an EndpointOwnership.
type Record struct {
	Name, ResourceVersion    string
	Finalizers               []string
	Realm, LocalIP, IPFamily string
	Owners                   []Owner
	ConflictAck              int64
	// Conflicts is the length of status.conflicts.
	Conflicts int64
	// OlderOwner is the OlderOwner conflicts after the first ConflictAck
	// conflicts.
	OlderOwner []v1alpha1.Conflict
	Blocks     []v1alpha1.BlockEntry
	// RetiredClean is status.retiredBlocks, clean by block name.
	RetiredClean map[string]bool
}

// Errors a Client returns, possibly wrapped.
var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrConflict = errors.New("changed since it was read")
)

// Client reads and writes EndpointOwnerships and reads Nodes.
type Client interface {
	Get(ctx context.Context, name string) (*Record, error)
	List(ctx context.Context) ([]*Record, error)
	// Create creates r with no blocks.
	Create(ctx context.Context, r *Record) error
	// Update sets spec.owners, spec.conflictAck and spec.blocks to r's if
	// the record is still at r.ResourceVersion, and fails with ErrConflict
	// if not.
	Update(ctx context.Context, r *Record) error
	// SystemUUID returns the Node's status.nodeInfo.systemUUID.
	SystemUUID(ctx context.Context, node string) (string, error)
	// Reports returns the messages of the Events with reason that
	// dra-voip-node sent about the Node node, or about any Node if node
	// is empty.
	Reports(ctx context.Context, node, reason string) ([]string, error)
	// Claims returns the UIDs of the relay claims on node in blocks, and their Pods.
	Claims(ctx context.Context, node string, blocks []string) (uids, pods []string, err error)
	// Relays returns the RelayEpochs of every node.
	Relays(ctx context.Context) ([]v1alpha1.RelayEpoch, error)
}

// The form the kernel writes product_uuid in, which the node compares.
var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// checkMachine fails unless uuid is a lowercase UUID and the Node's
// systemUUID.
func checkMachine(ctx context.Context, c Client, node, uuid string) error {
	if !uuidPattern.MatchString(uuid) {
		return fmt.Errorf("machine UUID %q is not a lowercase UUID", uuid)
	}
	sys, err := c.SystemUUID(ctx, node)
	if err != nil {
		return fmt.Errorf("node %s: %w", node, err)
	}
	if sys != uuid {
		return fmt.Errorf("machine UUID %s is not node %s's systemUUID %q", uuid, node, sys)
	}
	return nil
}

// oneRecord fails when node, given the record name, would own more than
// one record: like dra-voip-node, it counts those whose last owner is node.
func oneRecord(ctx context.Context, c Client, node, name string) error {
	all, err := c.List(ctx)
	if err != nil {
		return err
	}
	n := 1
	for _, r := range all {
		if o := r.Owners; r.Name != name && len(o) > 0 && o[len(o)-1].NodeName == node {
			n++
		}
	}
	return endpoint.OneRecord(node, n)
}

// EnrollOptions name a record and its first owner. Incarnation is 0 for a
// first enroll; a record that disappeared is created again with the
// incarnation its node reports. Statement is the administrator's word that no
// other machine served the address, or that the one that did is fenced.
type EnrollOptions struct {
	Realm, LocalIP, Node, MachineUUID string
	Incarnation                       int64
	Statement                         string
}

// Enroll creates the EndpointOwnership of o.LocalIP, owned by o.Node. An
// incarnation must be one the node sent in a ReenrollNeeded Event. Without
// one it needs the statement, which the owner keeps as its fencing reference,
// and no relay may run on a block that no record has. No node may have
// reported the record at a later incarnation, or at the same one for another
// machine.
func Enroll(ctx context.Context, c Client, o EnrollOptions) error {
	if o.Incarnation < 0 {
		return fmt.Errorf("incarnation %d is negative", o.Incarnation)
	}
	if o.Incarnation == 0 && o.Statement == "" {
		return errors.New("an enroll without an incarnation needs the statement that no other machine served the address, or that it is fenced")
	}
	if err := checkMachine(ctx, c, o.Node, o.MachineUUID); err != nil {
		return err
	}
	name := o.Realm + "." + o.LocalIP
	if err := oneRecord(ctx, c, o.Node, name); err != nil {
		return err
	}
	owner := Owner{MachineUUID: o.MachineUUID, NodeName: o.Node, Incarnation: 1, Reason: "enroll", At: now(), FencingRef: o.Statement}
	var err error
	if o.Incarnation > 0 {
		err = reportedBy(ctx, c, o.Node, endpoint.EnrollReport(name, o.MachineUUID, o.Incarnation))
		owner.Incarnation, owner.Reason = o.Incarnation, "reenroll"
	} else {
		err = checkRelays(ctx, c, nil, nil, nil)
	}
	if err == nil {
		err = reportedLater(ctx, c, name, o.MachineUUID, o.Incarnation)
	}
	if err != nil {
		// An earlier run's create may have succeeded unseen, and the
		// node then reports nothing.
		if _, ok, _ := created(ctx, c, name, owner); ok {
			return nil
		}
		return err
	}
	r := &Record{Name: name, Finalizers: []string{Finalizer},
		Realm: o.Realm, LocalIP: o.LocalIP, IPFamily: "IPv4", Owners: []Owner{owner}}
	err = c.Create(ctx, r)
	if !errors.Is(err, ErrExists) {
		return err
	}
	// The create of an earlier run may have succeeded unseen.
	got, ok, gerr := created(ctx, c, r.Name, owner)
	switch {
	case gerr != nil:
		return errors.Join(err, gerr)
	case ok:
		return nil
	}
	return fmt.Errorf("%s %w, %s", r.Name, ErrExists, describe(got.Owners))
}

// created reads record name and reports whether owner is its only owner,
// as a create of the record with owner leaves it.
func created(ctx context.Context, c Client, name string, owner Owner) (*Record, bool, error) {
	got, err := c.Get(ctx, name)
	return got, err == nil && len(got.Owners) == 1 && sameOwner(got.Owners[0], owner), err
}

// reportedBy fails unless node sent a ReenrollNeeded Event with message
// want, which names the record, machine UUID and incarnation.
func reportedBy(ctx context.Context, c Client, node, want string) error {
	got, err := c.Reports(ctx, node, endpoint.ReenrollReason)
	if err != nil {
		return fmt.Errorf("node %s: %w", node, err)
	}
	if !slices.Contains(got, want) {
		return fmt.Errorf("node %s did not report %q; its %s Events say %q", node, want, endpoint.ReenrollReason, got)
	}
	return nil
}

// reportedLater fails if a node sent a ReenrollNeeded Event that reports
// record name at an incarnation above inc, or at inc for another machine than
// uuid. It quotes one with the highest incarnation.
func reportedLater(ctx context.Context, c Client, name, uuid string, inc int64) error {
	got, err := c.Reports(ctx, "", endpoint.ReenrollReason)
	if err != nil {
		return err
	}
	var latest string
	for _, msg := range got {
		if r, u, i, ok := endpoint.ParseReport(msg); ok && r == name && (i > inc || i == inc && u != uuid) {
			latest, inc = msg, i
		}
	}
	if latest != "" {
		return fmt.Errorf("a node reported %q; settle that first", latest)
	}
	return nil
}

// ReenrollOptions are the machine UUID and incarnation a node reports, and the
// fencing of the record's last owner if that is another machine.
type ReenrollOptions struct {
	Realm, LocalIP, Node, MachineUUID string
	Incarnation                       int64
	FencingRef                        string
}

// Ack is what a reenroll wrote: whether it appended the owner, and
// conflictAck before and after.
type Ack struct {
	Appended bool
	From, To int64
}

// Reenroll appends the owner a node reports, with reason reenroll, to the
// record of o.LocalIP and acknowledges the record's conflicts in the same
// write. The node must have sent that owner in a ReenrollNeeded Event, and a
// record that another machine owns needs the reference of that one's fencing.
// No node may have reported the record at a later incarnation, or at the same
// one for another machine, and no other machine may have an OlderOwner conflict
// that is not acknowledged.
// Run again, it writes nothing, and fails on conflicts that came since.
func Reenroll(ctx context.Context, c Client, o ReenrollOptions) (Ack, error) {
	if o.Incarnation < 1 {
		return Ack{}, fmt.Errorf("incarnation %d is below 1", o.Incarnation)
	}
	if err := checkMachine(ctx, c, o.Node, o.MachineUUID); err != nil {
		return Ack{}, err
	}
	name := o.Realm + "." + o.LocalIP
	if err := oneRecord(ctx, c, o.Node, name); err != nil {
		return Ack{}, err
	}
	mine := Owner{MachineUUID: o.MachineUUID, NodeName: o.Node, Incarnation: o.Incarnation, Reason: "reenroll", FencingRef: o.FencingRef}
	seen := int64(-1)
	for {
		r, err := c.Get(ctx, name)
		if err != nil {
			return Ack{}, fmt.Errorf("%s: %w", name, err)
		}
		// Only the conflicts there at the first read were shown to be acknowledged.
		if seen >= 0 && r.Conflicts > seen {
			return Ack{}, fmt.Errorf("%s got %d more conflicts while it was being written; look at them and run reenroll again",
				name, r.Conflicts-seen)
		}
		seen = r.Conflicts
		a := Ack{From: r.ConflictAck, To: r.Conflicts}
		n := len(r.Owners)
		other := slices.IndexFunc(r.OlderOwner, func(x v1alpha1.Conflict) bool { return x.MachineUUID != o.MachineUUID })
		switch {
		case n > 0 && sameOwner(r.Owners[n-1], mine):
			// An earlier run appended it and acknowledged the conflicts
			// then; it may have lost the reply. Later ones are not its own.
			if err := reportedLater(ctx, c, name, o.MachineUUID, o.Incarnation); err != nil {
				return Ack{}, err
			}
			if other >= 0 {
				return Ack{}, fmt.Errorf("%s was reenrolled on node %s at incarnation %d, and has an OlderOwner conflict of node %s since: reenroll it on that node, "+
					"or, if its machine is fenced and cannot come back, run ack-conflicts", name, o.Node, o.Incarnation, r.OlderOwner[other].NodeName)
			}
			if r.ConflictAck != r.Conflicts {
				return Ack{}, fmt.Errorf("%s was reenrolled on node %s at incarnation %d, and has %d conflicts since; "+
					"look at them, then run ack-conflicts", name, o.Node, o.Incarnation, r.Conflicts-r.ConflictAck)
			}
			return a, nil
		case n > 0 && o.Incarnation <= r.Owners[n-1].Incarnation:
			return Ack{}, fmt.Errorf("%s is %s; a reenroll needs a later incarnation", name, describe(r.Owners))
		case n > 0 && r.Owners[n-1].MachineUUID != o.MachineUUID && o.FencingRef == "":
			return Ack{}, fmt.Errorf("%s is %s; a reenroll on another machine needs the reference of that machine's fencing", name, describe(r.Owners))
		default:
			if err := reportedBy(ctx, c, o.Node, endpoint.ReenrollReport(name, o.MachineUUID, o.Incarnation)); err != nil {
				return Ack{}, err
			}
			if err := reportedLater(ctx, c, name, o.MachineUUID, o.Incarnation); err != nil {
				return Ack{}, err
			}
			if other >= 0 {
				x := r.OlderOwner[other]
				return Ack{}, fmt.Errorf("%s has an OlderOwner conflict of another machine, %s of node %s: reenroll the one with the later incarnation; "+
					"if both have such a conflict, fence the other and run ack-conflicts first", name, x.MachineUUID, x.NodeName)
			}
			mine.At = now()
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

func sameOwner(a, b Owner) bool {
	return a.MachineUUID == b.MachineUUID && a.NodeName == b.NodeName &&
		a.Incarnation == b.Incarnation && a.Reason == b.Reason
}

func describe(owners []Owner) string {
	if len(owners) == 0 {
		return "with no owner"
	}
	o := owners[len(owners)-1]
	return fmt.Sprintf("owned by node %s (machine %s, incarnation %d)", o.NodeName, o.MachineUUID, o.Incarnation)
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
