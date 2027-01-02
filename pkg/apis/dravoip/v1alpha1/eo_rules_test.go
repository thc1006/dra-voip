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

package v1alpha1

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// Messages of the rules on the record and its spec.
const (
	msgName      = "metadata.name must be <realm>.<localIP>"
	msgKeep      = "status cannot be removed"
	msgRetired   = "status.retiredBlocks may name only retired blocks of spec.blocks"
	msgBind      = "gateIngress.bindIP must equal spec.localIP"
	msgAckMax    = "spec.conflictAck cannot exceed the number of conflicts in status"
	msgWriter    = "status.writerIncarnation must be the incarnation of an owner"
	msgLocalIP   = "localIP must be a canonical IPv4 address other than 0.0.0.0"
	msgFixed     = "realm, localIP and ipFamily cannot change"
	msgBlocks    = "blocks can only be appended, and a block can only become retired"
	msgSetIDs    = "no two blocks may have the same kamailioSetID"
	msgGatePorts = "no two blocks may have the same gateIngress.port"
	msgOwners    = "owners can only be appended"
	msgFenced    = "an owner added on another machine has a fencingRef"
	msgUnretire  = "retired cannot be undone"
	msgAckDown   = "conflictAck cannot decrease"
	msgClaims    = "the owners hold at most 4096 retiredClaimUIDs in all"
	msgOwnerList = "owners must start with enroll or reenroll and never go down in incarnation; " +
		"a transfer adds 1 to the incarnation and has a fencingRef; a reenroll at the same incarnation keeps the machine and node"
)

// ruleFailed reports whether a rule with message msg evaluated to false.
// An evaluation error has a different detail and does not count.
func ruleFailed(errs field.ErrorList, msg string) bool {
	for _, e := range errs {
		if e.Type == field.ErrorTypeInvalid && e.Detail == msg {
			return true
		}
	}
	return false
}

// noRuleErrors fails t if a rule could not be evaluated, as when it reads a
// field the object leaves out: the API server refuses such a write.
func noRuleErrors(t *testing.T, errs field.ErrorList) {
	t.Helper()
	for _, e := range errs {
		if strings.Contains(e.Detail, "evaluating rule") || strings.Contains(e.Detail, "for rule:") {
			t.Errorf("rule not evaluated: %v", e)
		}
	}
}

type ruleCase[T any] struct {
	name string
	old  func(*T) // nil: a create
	obj  func(*T)
	msg  string
	fail bool
}

// runRules validates base() changed by old and then obj, as an update from
// base() changed by old when old is not nil, and checks whether the rule
// with message msg failed.
func runRules[T any](t *testing.T, file string, base func() T, cases []ruleCase[T]) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var old map[string]any
			if c.old != nil {
				o := base()
				c.old(&o)
				old = toMap(t, &o)
			}
			n := base()
			if c.old != nil {
				c.old(&n)
			}
			c.obj(&n)
			errs := validate(t, file, toMap(t, &n), old)
			if ruleFailed(errs, c.msg) != c.fail {
				t.Errorf("rule %q failed: want %v, got %v", c.msg, c.fail, errs)
			}
			noRuleErrors(t, errs)
		})
	}
}

func retire(e *EndpointOwnership) {
	e.Spec.Blocks[0].Retired = true
	e.Status.RetiredBlocks = []RetiredBlock{{Name: e.Spec.Blocks[0].Name, Clean: true}}
}

func addOwner(o Owner) func(*EndpointOwnership) {
	return func(e *EndpointOwnership) { e.Spec.Owners = append(e.Spec.Owners, o) }
}

func transfer(incarnation int64, ref string) Owner {
	o := owner(incarnation, "transfer")
	o.MachineUUID, o.NodeName, o.FencingRef = uid, "worker-b", ref
	return o
}

// retire256 appends n transfers, each with 256 retired claims.
func retire256(n int) func(*EndpointOwnership) {
	return func(e *EndpointOwnership) {
		for range n {
			o := transfer(int64(len(e.Spec.Owners))+1, "case-1")
			o.RetiredClaimUIDs = slices.Repeat([]string{uid}, 256)
			e.Spec.Owners = append(e.Spec.Owners, o)
		}
	}
}

func TestEORootRules(t *testing.T) {
	none := func(*EndpointOwnership) {}
	runRules(t, eoCRD, lab, []ruleCase[EndpointOwnership]{
		{"name of realm and localIP", nil, none, msgName, false},
		{"other name", nil, func(e *EndpointOwnership) { e.Name = "lab.10.77.0.12" }, msgName, true},
		{"status kept", none, none, msgKeep, false},
		{"status removed", none, func(e *EndpointOwnership) { e.Status = EndpointOwnershipStatus{} }, msgKeep, true},
		{"no status before or after", func(e *EndpointOwnership) { e.Status = EndpointOwnershipStatus{} }, none, msgKeep, false},
		{"retired block in status", nil, retire, msgRetired, false},
		{"block of a retired record in status", nil, func(e *EndpointOwnership) {
			retire(e)
			e.Spec.Retired, e.Spec.Blocks[0].Retired = true, false
		}, msgRetired, false},
		{"active block in status", nil, func(e *EndpointOwnership) {
			e.Status.RetiredBlocks = []RetiredBlock{{Name: e.Spec.Blocks[0].Name, Clean: true}}
		}, msgRetired, true},
		{"unknown block in status", nil, func(e *EndpointOwnership) {
			retire(e)
			e.Status.RetiredBlocks[0].Name = labBlock(1).Name
		}, msgRetired, true},
		{"no retired blocks", nil, none, msgRetired, false},
		{"gate on localIP", nil, none, msgBind, false},
		{"gate on another IP", nil, func(e *EndpointOwnership) { e.Spec.Blocks[0].GateIngress.BindIP = "10.77.0.12" }, msgBind, true},
		{"no blocks", nil, func(e *EndpointOwnership) { e.Spec.Blocks = nil }, msgBind, false},
		{"ack of every conflict", nil, func(e *EndpointOwnership) { e.Spec.ConflictAck = 1 }, msgAckMax, false},
		{"ack above conflicts", nil, func(e *EndpointOwnership) { e.Spec.ConflictAck = 2 }, msgAckMax, true},
		{"ack without conflicts", nil, func(e *EndpointOwnership) {
			e.Spec.ConflictAck, e.Status.Conflicts = 1, nil
		}, msgAckMax, true},
		{"ack 0 without status", nil, func(e *EndpointOwnership) { e.Status = EndpointOwnershipStatus{} }, msgAckMax, false},
		{"writer is an owner", nil, func(e *EndpointOwnership) {
			e.Spec.Owners = append(e.Spec.Owners, transfer(2, "case-1"))
			e.Status.WriterIncarnation = 2
		}, msgWriter, false},
		{"writer is no owner", nil, func(e *EndpointOwnership) { e.Status.WriterIncarnation = 5 }, msgWriter, true},
		{"no writer", nil, func(e *EndpointOwnership) { e.Status.WriterIncarnation, e.Status.Generation = 0, 0 }, msgWriter, false},
	})
}

func TestEOSpecRules(t *testing.T) {
	twoSetIDs := func(e *EndpointOwnership) {
		b := labBlock(1)
		b.KamailioSetID = e.Spec.Blocks[0].KamailioSetID
		e.Spec.Blocks = append(e.Spec.Blocks, b)
	}
	twoGatePorts := func(e *EndpointOwnership) {
		b := labBlock(1)
		b.GateIngress.Port = e.Spec.Blocks[0].GateIngress.Port
		e.Spec.Blocks = append(e.Spec.Blocks, b)
	}
	addBlock := func(e *EndpointOwnership) { e.Spec.Blocks = append(e.Spec.Blocks, labBlock(2)) }
	retireAll := func(e *EndpointOwnership) { e.Spec.Retired = true }
	onB := func(incarnation int64, ref string) Owner {
		o := transfer(incarnation, ref)
		o.Reason = "reenroll"
		return o
	}
	none := func(*EndpointOwnership) {}
	runRules(t, eoCRD, lab, []ruleCase[EndpointOwnership]{
		{"canonical localIP", nil, none, msgLocalIP, false},
		{"IPv6 localIP", nil, func(e *EndpointOwnership) { e.Spec.LocalIP = "2001:db8::1" }, msgLocalIP, true},
		{"localIP not an IP", nil, func(e *EndpointOwnership) { e.Spec.LocalIP = "10.77.0.011" }, msgLocalIP, true},
		{"same realm and IP", none, none, msgFixed, false},
		{"realm changed", none, func(e *EndpointOwnership) { e.Spec.Realm = "other" }, msgFixed, true},
		{"localIP changed", none, func(e *EndpointOwnership) { e.Spec.LocalIP = "10.77.0.12" }, msgFixed, true},
		{"block appended", none, func(e *EndpointOwnership) { e.Spec.Blocks = append(e.Spec.Blocks, labBlock(1)) }, msgBlocks, false},
		{"block retired", none, retire, msgBlocks, false},
		{"first block appended", func(e *EndpointOwnership) { e.Spec.Blocks = nil }, func(e *EndpointOwnership) {
			e.Spec.Blocks = []BlockEntry{labBlock(0)}
		}, msgBlocks, false},
		{"advertisedIP changed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].AdvertisedIP = "192.0.2.11" }, msgBlocks, true},
		{"block no longer retired", retire, func(e *EndpointOwnership) { e.Spec.Blocks[0].Retired = false }, msgBlocks, true},
		{"block removed", none, func(e *EndpointOwnership) { e.Spec.Blocks = nil }, msgBlocks, true},
		{"block replaced", none, func(e *EndpointOwnership) { e.Spec.Blocks[0] = labBlock(1) }, msgBlocks, true},
		{"block renamed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].Name = labBlock(1).Name }, msgBlocks, true},
		{"block media start changed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].MediaFirst = 20004 }, msgBlocks, true},
		{"block media end changed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].MediaLast = 20251 }, msgBlocks, true},
		{"block gate port changed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].GateIngress.Port = 25009 }, msgBlocks, true},
		{"block backend port changed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].RelayBackend.Port = 26009 }, msgBlocks, true},
		{"block set id changed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].KamailioSetID = 9 }, msgBlocks, true},
		{"block authority changed", none, func(e *EndpointOwnership) { e.Spec.Blocks[0].Authority = "baseline" }, msgBlocks, true},
		{"block with a set id of its own", none, func(e *EndpointOwnership) { e.Spec.Blocks = append(e.Spec.Blocks, labBlock(1)) }, msgSetIDs, false},
		{"block with a retired block's set id", retire, func(e *EndpointOwnership) {
			b := labBlock(1)
			b.KamailioSetID = e.Spec.Blocks[0].KamailioSetID
			e.Spec.Blocks = append(e.Spec.Blocks, b)
		}, msgSetIDs, true},
		{"block with a gate port of its own", none, func(e *EndpointOwnership) { e.Spec.Blocks = append(e.Spec.Blocks, labBlock(1)) }, msgGatePorts, false},
		{"block with a retired block's gate port", retire, func(e *EndpointOwnership) {
			b := labBlock(1)
			b.GateIngress.Port = e.Spec.Blocks[0].GateIngress.Port
			e.Spec.Blocks = append(e.Spec.Blocks, b)
		}, msgGatePorts, true},
		// A record stored before the rules still takes a transfer and the
		// retirement of its address, but no change of its blocks.
		{"transfer of a record with a set id twice", twoSetIDs, addOwner(transfer(2, "case-1")), msgSetIDs, false},
		{"record with a set id twice retired", twoSetIDs, retireAll, msgSetIDs, false},
		{"block added to a record with a set id twice", twoSetIDs, addBlock, msgSetIDs, true},
		{"block retired in a record with a set id twice", twoSetIDs, retire, msgSetIDs, true},
		{"transfer of a record with a gate port twice", twoGatePorts, addOwner(transfer(2, "case-1")), msgGatePorts, false},
		{"record with a gate port twice retired", twoGatePorts, retireAll, msgGatePorts, false},
		{"block added to a record with a gate port twice", twoGatePorts, addBlock, msgGatePorts, true},
		{"block retired in a record with a gate port twice", twoGatePorts, retire, msgGatePorts, true},
		{"owner appended", none, addOwner(transfer(2, "case-1")), msgOwners, false},
		{"owner changed", none, func(e *EndpointOwnership) { e.Spec.Owners[0].At = "2026-12-07T09:00:00Z" }, msgOwners, true},
		{"owner removed", addOwner(transfer(2, "case-1")), func(e *EndpointOwnership) { e.Spec.Owners = e.Spec.Owners[:1] }, msgOwners, true},
		{"reenroll on another machine", none, addOwner(onB(5, "")), msgFenced, true},
		{"reenroll on another machine, fenced", none, addOwner(onB(5, "case-1")), msgFenced, false},
		{"reenroll on the same machine", none, addOwner(owner(5, "reenroll")), msgFenced, false},
		// An owner that the record had before is not checked.
		{"transfer of a record with such a reenroll", addOwner(onB(5, "")), addOwner(transfer(6, "case-1")), msgFenced, false},
		{"record retired", none, func(e *EndpointOwnership) { e.Spec.Retired = true }, msgUnretire, false},
		{"record unretired", func(e *EndpointOwnership) { e.Spec.Retired = true }, func(e *EndpointOwnership) { e.Spec.Retired = false }, msgUnretire, true},
		{"ack raised", none, func(e *EndpointOwnership) { e.Spec.ConflictAck = 1 }, msgAckDown, false},
		{"ack lowered", func(e *EndpointOwnership) { e.Spec.ConflictAck = 1 }, func(e *EndpointOwnership) { e.Spec.ConflictAck = 0 }, msgAckDown, true},
		{"no retired claims", nil, none, msgClaims, false},
		{"4096 retired claims in all", retire256(15), retire256(1), msgClaims, false},
		{"more than 4096 retired claims in all", retire256(16), func(e *EndpointOwnership) {
			o := transfer(18, "case-1")
			o.RetiredClaimUIDs = []string{uid}
			e.Spec.Owners = append(e.Spec.Owners, o)
		}, msgClaims, true},
		{"enroll", nil, none, msgOwnerList, false},
		{"transfer", nil, addOwner(transfer(2, "case-1")), msgOwnerList, false},
		{"transfer skips one", nil, addOwner(transfer(3, "case-1")), msgOwnerList, true},
		{"transfer without fencingRef", nil, addOwner(transfer(2, "")), msgOwnerList, true},
		{"first owner a transfer", nil, func(e *EndpointOwnership) { e.Spec.Owners[0] = transfer(1, "case-1") }, msgOwnerList, true},
		{"second enroll", nil, addOwner(owner(2, "enroll")), msgOwnerList, true},
		{"incarnation goes down", nil, func(e *EndpointOwnership) {
			e.Spec.Owners = []Owner{owner(3, "enroll"), owner(2, "reenroll")}
		}, msgOwnerList, true},
		{"reenroll skips", nil, addOwner(owner(5, "reenroll")), msgOwnerList, false},
		{"reenroll skips to another machine", nil, func(e *EndpointOwnership) {
			o := owner(5, "reenroll")
			o.MachineUUID, o.NodeName = uid, "worker-b"
			e.Spec.Owners = append(e.Spec.Owners, o)
		}, msgOwnerList, false},
		{"first owner reenrolls at 3", nil, func(e *EndpointOwnership) { e.Spec.Owners[0] = owner(3, "reenroll") }, msgOwnerList, false},
		{"reenroll at the same incarnation", nil, addOwner(owner(1, "reenroll")), msgOwnerList, false},
		{"reenroll swaps the machine", nil, func(e *EndpointOwnership) {
			o := owner(1, "reenroll")
			o.MachineUUID = uid
			e.Spec.Owners = append(e.Spec.Owners, o)
		}, msgOwnerList, true},
		{"reenroll swaps the node", nil, func(e *EndpointOwnership) {
			o := owner(1, "reenroll")
			o.NodeName = "worker-b"
			e.Spec.Owners = append(e.Spec.Owners, o)
		}, msgOwnerList, true},
	})
}

// TestEOOwnersAppendAfterRoundTrip appends an owner to a record that a
// client other than Go wrote, after reading it into the Go types: the old
// owners must come back unchanged, or the append is refused.
func TestEOOwnersAppendAfterRoundTrip(t *testing.T) {
	l := lab()
	o := owner(1, "enroll")
	o.RetiredClaimUIDs = []string{uid}
	l.Spec.Owners = []Owner{o}
	old := toMap(t, &l)
	var e EndpointOwnership
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(old, &e); err != nil {
		t.Fatal(err)
	}
	e.Spec.Owners = append(e.Spec.Owners, transfer(2, "case-1"))
	if errs := validate(t, eoCRD, toMap(t, &e), old); len(errs) > 0 {
		t.Errorf("append after a round trip: %v", errs)
	}
	// Empty values have one spelling, omitted, so a round trip cannot drop them.
	for _, c := range []struct {
		path  string
		empty any
		typ   field.ErrorType
	}{
		{"spec.owners.0.retiredClaimUIDs", []any{}, field.ErrorTypeTooFew},
		{"spec.owners.0.fencingRef", "", field.ErrorTypeTooShort},
	} {
		obj := toMap(t, &l)
		set(obj, c.path, c.empty)
		if errs := validate(t, eoCRD, obj, nil); !errorAt(errs, c.typ, index.ReplaceAllString(c.path, "[$1]")) {
			t.Errorf("%s %v accepted: %v", c.path, c.empty, errs)
		}
	}
}

// TestEOStoredEmptyOwner updates a record that was stored with an empty
// nodeName or machineUUID: it takes a write that leaves the owners alone,
// but no new owner.
func TestEOStoredEmptyOwner(t *testing.T) {
	for _, f := range []string{"nodeName", "machineUUID"} {
		path := "spec.owners.0." + f
		stored := lab()
		old := toMap(t, &stored)
		set(old, path, "")

		ack := lab()
		ack.Spec.ConflictAck++
		obj := toMap(t, &ack)
		set(obj, path, "")
		if errs := validate(t, eoCRD, obj, old); len(errs) > 0 {
			t.Errorf("empty %s: conflictAck refused: %v", f, errs)
		}

		moved := lab()
		addOwner(transfer(2, "case-1"))(&moved)
		obj = toMap(t, &moved)
		set(obj, path, "")
		if errs := validate(t, eoCRD, obj, old); !errorAt(errs, field.ErrorTypeTooShort, "spec.owners[0]."+f) {
			t.Errorf("empty %s: new owner not refused: %v", f, errs)
		}
	}
}

// TestEOCreateWithoutStatus creates a record as enroll does, without a
// status, so every rule that reads the status must allow it to be absent.
func TestEOCreateWithoutStatus(t *testing.T) {
	l := lab()
	l.Status = EndpointOwnershipStatus{}
	if errs := validate(t, eoCRD, toMap(t, &l), nil); len(errs) > 0 {
		t.Errorf("create without status: %v", errs)
	}
}
