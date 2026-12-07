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
	"time"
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
	// Create creates r with no blocks.
	Create(ctx context.Context, r *Record) error
	// Update sets spec.owners and spec.conflictAck to r's if the record is
	// still at r.ResourceVersion, and fails with ErrConflict if not.
	Update(ctx context.Context, r *Record) error
	// SystemUUID returns the Node's status.nodeInfo.systemUUID.
	SystemUUID(ctx context.Context, node string) (string, error)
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

// EnrollOptions name a record and its first owner. Incarnation is 0 for a
// first enroll; a record that disappeared is created again with the
// incarnation its node reports.
type EnrollOptions struct {
	Realm, LocalIP, Node, MachineUUID string
	Incarnation                       int64
}

// Enroll creates the EndpointOwnership of o.LocalIP, owned by o.Node.
func Enroll(ctx context.Context, c Client, o EnrollOptions) error {
	if o.Incarnation < 0 {
		return fmt.Errorf("incarnation %d is negative", o.Incarnation)
	}
	if err := checkMachine(ctx, c, o.Node, o.MachineUUID); err != nil {
		return err
	}
	owner := Owner{MachineUUID: o.MachineUUID, NodeName: o.Node, Incarnation: 1, Reason: "enroll", At: now()}
	if o.Incarnation > 0 {
		owner.Incarnation, owner.Reason = o.Incarnation, "reenroll"
	}
	r := &Record{Name: o.Realm + "." + o.LocalIP, Finalizers: []string{Finalizer},
		Realm: o.Realm, LocalIP: o.LocalIP, IPFamily: "IPv4", Owners: []Owner{owner}}
	err := c.Create(ctx, r)
	if !errors.Is(err, ErrExists) {
		return err
	}
	// The create of an earlier run may have succeeded unseen.
	got, gerr := c.Get(ctx, r.Name)
	if gerr != nil {
		return errors.Join(err, gerr)
	}
	if len(got.Owners) == 1 && sameOwner(got.Owners[0], owner) {
		return nil
	}
	return fmt.Errorf("%s %w, %s", r.Name, ErrExists, describe(got.Owners))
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
