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
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const recA, recB = "lab.10.77.0.11", "lab.10.77.0.12"

// labCluster returns base-lab's plan and a cluster in which recA and recB
// are enrolled on worker-a and worker-b, without blocks.
func labCluster(t *testing.T) (*Output, *fakeClient) {
	t.Helper()
	out, err := planLab(t, func(_, _ map[string]any) {})
	if err != nil {
		t.Fatal(err)
	}
	f := newFake()
	for _, r := range out.Records {
		f.put(&Record{Name: r.Name, Realm: r.Realm, LocalIP: r.LocalIP, IPFamily: "IPv4",
			Owners: []Owner{{MachineUUID: uuidA, NodeName: r.NodeName, Incarnation: 1, Reason: "enroll"}}})
	}
	return out, f
}

// A record that lacks its last block, with one retired since its last plan,
// gets the block back with a plan that has that one retired too.
func TestAddBlockPutsBack(t *testing.T) {
	out, f := labCluster(t)
	planned := out.Records[0].Blocks
	last := len(planned) - 1
	f.records[recA].Blocks = slices.Clone(planned[:last])
	if did, err := Retire(t.Context(), f, recA, planned[0].Name); !did || err != nil {
		t.Fatalf("Retire = %t, %v", did, err)
	}
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err == nil || len(added) != 0 {
		t.Errorf("the last plan: added %+v, %v; want an error", added, err)
	}
	out, err := planLab(t, func(_, b0 map[string]any) { b0["retired"] = true })
	if err != nil {
		t.Fatal(err)
	}
	want := out.Records[0].Blocks
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err != nil || !slices.Equal(added, want[last:]) {
		t.Errorf("the new plan: added %+v, %v; want %+v", added, err, want[last:])
	}
	if got := f.records[recA].Blocks; !slices.Equal(got, want) || !got[0].Retired {
		t.Errorf("record has %+v, want %+v", got, want)
	}
}

// No block is added while a relay runs on a block that neither a record nor
// the plan has.
func TestAddBlockRelayUnlisted(t *testing.T) {
	for _, c := range []struct {
		name   string
		block  string // of the relay, "" for the last block of recB's plan
		phase  string
		edit   func(*fakeClient, *Output)
		refuse string
	}{
		{"in no plan", "ep-gone", "Registrable", nil, "node worker-b has a relay on block ep-gone"},
		{"in no plan, without a phase", "ep-gone", "", nil, "ep-gone"},
		{"in no plan, ended", "ep-gone", "Ended", nil, ""},
		{"in the plan", "", "Registrable", nil, ""},
		{"in a record only", "", "Registrable", func(f *fakeClient, out *Output) {
			f.records[recB].Blocks, out.Records[1].Blocks = out.Records[1].Blocks, nil
		}, ""},
		{"not read", "", "Registrable", func(f *fakeClient, _ *Output) { f.down, f.downAt = "Relays", 1 }, errDown.Error()},
	} {
		out, f := labCluster(t)
		b := out.Records[1].Blocks
		re := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Node: "worker-b", Block: cmp.Or(c.block, b[len(b)-1].Name)}}
		re.Status.Node.Phase = c.phase
		f.relays = []v1alpha1.RelayEpoch{re}
		if c.edit != nil {
			c.edit(f, out)
		}
		added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
		if c.refuse == "" && (err != nil || len(added) == 0) || c.refuse != "" && (err == nil || !strings.Contains(err.Error(), c.refuse) || f.updates != 0) {
			t.Errorf("%s: added %d blocks, %v, %d updates; want the error %q", c.name, len(added), err, f.updates, c.refuse)
		}
	}
}

// add-block refuses a missing block with a relay on any node but the owner's.
// Once the record has the block, only one on a node that never owned it fails.
func TestAddBlockRelayElsewhere(t *testing.T) {
	for _, c := range []struct {
		name, node, phase string
		has               int // blocks of the plan in the record before
		refuse            bool
	}{
		{"on the owner", "worker-a", "Serving", 0, false},
		{"on another node", "worker-c", "Serving", 0, true},
		{"on another node, quarantined", "worker-c", "Quarantined", 0, true},
		{"on another node, without a phase", "worker-c", "", 0, true},
		{"on another node, ended", "worker-c", "Ended", 0, false},
		{"on an earlier owner", "worker-b", "Serving", 0, true},
		{"on an earlier owner, block in the record", "worker-b", "Serving", 1, false},
		{"on an earlier owner, no block missing", "worker-b", "Serving", 4, false},
		{"on another node, no block missing", "worker-c", "Serving", 4, true},
	} {
		out, f := labCluster(t)
		planned := out.Records[0].Blocks
		r := f.records[recA]
		r.Owners = []Owner{{MachineUUID: uuidB, NodeName: "worker-b", Incarnation: 1, Reason: "enroll"},
			{MachineUUID: uuidA, NodeName: "worker-a", Incarnation: 2, Reason: "transfer", FencingRef: "t-1"}}
		r.Blocks = slices.Clone(planned[:c.has])
		re := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Node: c.node, Block: planned[0].Name}}
		re.Status.Node.Phase = c.phase
		f.relays = []v1alpha1.RelayEpoch{re}
		added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
		if want := "node " + c.node + ", which does not own the record"; c.refuse && (err == nil || !strings.Contains(err.Error(), want) || f.updates != 0) {
			t.Errorf("%s: %v, %d updates; want nothing written and an error with %q", c.name, err, f.updates, want)
		}
		if !c.refuse && (err != nil || len(added) != len(planned)-c.has) {
			t.Errorf("%s: added %d blocks, %v; want %d", c.name, len(added), err, len(planned)-c.has)
		}
	}
}

// On the owner's node, add-block refuses a missing block with a relay of an
// incarnation at which another machine owned the record, or of a later one
// than the last owner's.
func TestAddBlockRelayEarlierMachine(t *testing.T) {
	for _, c := range []struct {
		name, earlier string // the machine at incarnation 1
		incarnation   int64
		has           int    // blocks of the plan in the record before
		want          string // in the error, "" for none
	}{
		{"of the last owner", uuidB, 2, 0, ""},
		{"of an earlier machine", uuidB, 1, 0, "machine " + uuidB + " of node worker-a, which does not own the record"},
		{"of the same machine before", uuidA, 1, 0, ""},
		{"of an earlier machine, no block missing", uuidB, 1, 4, ""},
		{"of a later incarnation", uuidB, 3, 0, "at incarnation 3, later than the last owner's: reenroll the record first"},
	} {
		out, f := labCluster(t)
		planned := out.Records[0].Blocks
		r := f.records[recA]
		r.Owners = []Owner{{MachineUUID: c.earlier, NodeName: "worker-a", Incarnation: 1, Reason: "enroll"},
			{MachineUUID: uuidA, NodeName: "worker-a", Incarnation: 2, Reason: "transfer", FencingRef: "t-1"}}
		r.Blocks = slices.Clone(planned[:c.has])
		f.relays = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: planned[0].Name, Incarnation: c.incarnation}}}
		added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || f.updates != 0) {
			t.Errorf("%s: %v, %d updates; want nothing written and an error with %q", c.name, err, f.updates, c.want)
		}
		if c.want == "" && (err != nil || len(added) != len(planned)-c.has) {
			t.Errorf("%s: added %d blocks, %v; want %d", c.name, len(added), err, len(planned)-c.has)
		}
	}
}

// add-block fails on a relay of a later incarnation than the last owner's, on
// any node and also with no block missing, until the record is reenrolled.
func TestAddBlockLaterRelay(t *testing.T) {
	const uuidC = "11111111-2222-4333-8444-555555555555"
	for node, uuid := range map[string]string{"worker-a": uuidA, "worker-b": uuidB, "worker-c": uuidC} {
		for _, has := range []int{0, 4} { // blocks of the plan in the record before
			out, f := labCluster(t)
			delete(f.records, recB) // worker-b may own recA
			planned, r := out.Records[0].Blocks, f.records[recA]
			r.Blocks = slices.Clone(planned[:has])
			r.Owners = []Owner{{MachineUUID: uuidB, NodeName: "worker-b", Incarnation: 1, Reason: "enroll"},
				{MachineUUID: uuidA, NodeName: "worker-a", Incarnation: 2, Reason: "transfer", FencingRef: "t-1"}}
			f.relays = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Node: node, Block: planned[0].Name, Incarnation: 3}}}
			want := "node " + node + " has a relay on block " + planned[0].Name + " at incarnation 3, later than the last owner's"
			if _, err := AddBlock(t.Context(), f, nil, nil, out, recA); err == nil || !strings.Contains(err.Error(), want) || f.updates != 0 {
				t.Errorf("%d blocks, before the reenroll: %v, %d updates; want nothing written and an error with %q", has, err, f.updates, want)
			}
			o := ReenrollOptions{Realm: r.Realm, LocalIP: r.LocalIP, Node: node, MachineUUID: uuid, Incarnation: 3, FencingRef: "t-2"}
			f.system[node] = uuid
			f.report(o)
			if _, err := Reenroll(t.Context(), f, o); err != nil {
				t.Fatal(err)
			}
			out.Records[0].NodeName = node
			if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err != nil || len(added) != len(planned)-has {
				t.Errorf("%d blocks, after the reenroll on %s: added %d, %v; want %d", has, node, len(added), err, len(planned)-has)
			}
		}
	}
}

// After a restore, add-block puts back the blocks of a node's own relays once
// the record has the owner that the node reports.
func TestAddBlockAfterRestore(t *testing.T) {
	for _, gone := range []bool{false, true} {
		for _, started := range []int64{3, 5} { // incarnation of the relay
			out, f := labCluster(t)
			planned, r := out.Records[0].Blocks, f.records[recA]
			node := r.Owners[0].NodeName
			f.system[node] = uuidA
			f.relays = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Node: node, Block: planned[0].Name, Incarnation: started}}}
			var err error
			if gone {
				delete(f.records, recA)
				f.reports = map[string][]string{node: {endpoint.EnrollReport(recA, uuidA, 5)}}
				err = Enroll(t.Context(), f, EnrollOptions{Realm: r.Realm, LocalIP: r.LocalIP, Node: node, MachineUUID: uuidA, Incarnation: 5})
			} else {
				if _, err := AddBlock(t.Context(), f, nil, nil, out, recA); err == nil {
					t.Errorf("relay at %d, before the reenroll: no error", started)
				}
				o := ReenrollOptions{Realm: r.Realm, LocalIP: r.LocalIP, Node: node, MachineUUID: uuidA, Incarnation: 5}
				f.report(o)
				_, err = Reenroll(t.Context(), f, o)
			}
			if err != nil {
				t.Fatal(err)
			}
			if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err != nil || len(added) != len(planned) {
				t.Errorf("record gone %t, relay at %d: added %d blocks, %v; want %d", gone, started, len(added), err, len(planned))
			}
		}
	}
}

// add-block returns the error of each call that fails, and writes no block
// after one that fails before the write.
func TestAddBlockCallFails(t *testing.T) {
	for _, tc := range []struct {
		method        string
		calls, before int // how many there are, and before the write
	}{{"Get", 1, 1}, {"List", 8, 5}, {"Update", 1, 1}} {
		for n := 1; n <= tc.calls; n++ {
			out, f := sharedCluster(t)
			f.down, f.downAt = tc.method, n
			_, err := AddBlock(t.Context(), f, nil, &Claimer{Partitions: newPartitions()}, out, recA)
			if !errors.Is(err, errDown) || (f.updates == 0) != (n <= tc.before) {
				t.Errorf("%s %d fails: %v, %d updates; want %v, and a write only after %d", tc.method, n, err, f.updates, errDown, tc.before)
			}
		}
	}
}

// A record with an older owner than its plan takes the plan once the owner
// its node reports is back.
func TestAddBlockAfterReenroll(t *testing.T) {
	out, f := labCluster(t)
	planned := out.Records[0].Blocks
	r := f.records[recA]
	node, last := r.Owners[0].NodeName, len(planned)-1
	r.Owners[0].NodeName, r.Blocks = "w2", slices.Clone(planned[:last])
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err == nil || len(added) != 0 {
		t.Errorf("the older owner: added %+v, %v; want an error", added, err)
	}
	o := ReenrollOptions{Realm: r.Realm, LocalIP: r.LocalIP, Node: node, MachineUUID: uuidB, Incarnation: 2, FencingRef: "t-1"}
	f.system[node] = uuidB
	f.report(o)
	if a, err := Reenroll(t.Context(), f, o); err != nil || !a.Appended {
		t.Fatalf("Reenroll = %+v, %v", a, err)
	}
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err != nil || !slices.Equal(added, planned[last:]) {
		t.Errorf("after the reenroll: added %+v, %v; want %+v", added, err, planned[last:])
	}
}

func TestAddBlockAppends(t *testing.T) {
	out, f := labCluster(t)
	f.meddle = func(f *fakeClient) {
		f.put(f.records[recA]) // another writer, as a node writing status
		f.meddle = nil
	}
	added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
	if err != nil {
		t.Fatal(err)
	}
	if want := out.Records[0].Blocks; !reflect.DeepEqual(added, want) || !reflect.DeepEqual(f.records[recA].Blocks, want) {
		t.Errorf("added %d blocks, the record has %d; want the plan's %d", len(added), len(f.records[recA].Blocks), len(want))
	}
	if f.updates != 2 {
		t.Errorf("%d updates, want 2: one refused for the conflict, one written", f.updates)
	}
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); added != nil || err != nil || f.updates != 2 {
		t.Errorf("run again: added %v, %v, %d updates; want nothing written", added, err, f.updates)
	}
}

// sharedList returns the same slice from every List, as a cache might.
type sharedList struct {
	*fakeClient
	rs []*Record
}

func (s *sharedList) List(context.Context) ([]*Record, error) { return s.rs, nil }

func TestAddBlockKeepsListedSlice(t *testing.T) {
	out, f := labCluster(t)
	rs, _ := f.List(t.Context())
	c := &sharedList{f, rs}
	want := slices.Clone(rs)
	if _, err := AddBlock(t.Context(), c, nil, nil, out, recA); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.rs, want) {
		t.Errorf("AddBlock changed the slice List returned to %v, want %v", c.rs, want)
	}
}

func TestAddBlockRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(out *Output, f *fakeClient)
		want string
	}{
		"collision": {func(out *Output, f *fakeClient) {
			// recB moved to worker-a: its backend shares 127.0.0.1:26001.
			b := f.records[recB]
			b.Owners[0].NodeName, b.Blocks = "worker-a", out.Records[1].Blocks[:1]
		}, "bindTuple: relayBackend: " + labA1},
		"the port of /readyz": {func(out *Output, _ *fakeClient) {
			r := out.Records[0]
			r.Blocks[0].RelayBackend.Port = endpoint.NodeReadyzPort
			r.Blocks[0].Name = nameOf(r.Realm, r.LocalIP, r.Blocks[0])
		}, "with dra-voip-node /readyz"},
		"another record's block does not parse": {func(out *Output, f *fakeClient) {
			b := f.records[recB]
			b.Blocks = out.Records[1].Blocks[:1]
			b.Blocks[0].AdvertisedIP = "x"
		}, recB + " block "},
		"unplanned block": {func(_ *Output, f *fakeClient) {
			f.records[recA].Blocks = []v1alpha1.BlockEntry{{Name: "ep-0"}}
		}, "its 1 blocks are not the first of the 4"},
		"other node": {func(_ *Output, f *fakeClient) { f.records[recA].Owners[0].NodeName = "worker-b" }, "not on node worker-a"},
		"no record":  {func(out *Output, _ *fakeClient) { out.Records[0].Name = "lab.10.77.0.99" }, "the plan has no record " + recA},
	} {
		out, f := labCluster(t)
		tc.edit(out, f)
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead()}
		added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
		if err == nil || !strings.Contains(err.Error(), tc.want) || added != nil || f.updates != 0 || sets.creates != 0 {
			t.Errorf("%s: added %d, %d updates, %d sets created, %v; want nothing written and an error with %q",
				name, len(added), f.updates, sets.creates, err, tc.want)
		}
	}
}

// Of two add-blocks at once that give their records the same public ports,
// the one that writes last fails.
func TestAddBlockLooksAfterWrite(t *testing.T) {
	out, f := sharedCluster(t)
	a, b := out.Records[0].Blocks[0], out.Records[1].Blocks[0]
	f.meddle = func(f *fakeClient) {
		f.meddle = nil
		if _, err := AddBlock(t.Context(), f, nil, nil, out, recB); err != nil {
			t.Errorf("recB, which writes first: %v", err)
		}
	}
	added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
	if want := "publicTuple: media: " + a.Name + " with " + b.Name + " media"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("recA, which writes last: %v, want %q", err, want)
	}
	if want := out.Records[0].Blocks; !slices.Equal(added, want) || !slices.Equal(f.records[recA].Blocks, want) {
		t.Errorf("added %+v, record has %+v; want %+v", added, f.records[recA].Blocks, want)
	}
}

// A relay that is found only after the write fails add-block too, beside a
// collision, and again when it is run again.
func TestAddBlockRelayAfterWrite(t *testing.T) {
	t.Run("on a new block", func(t *testing.T) {
		out, f := labCluster(t)
		f.meddle = func(f *fakeClient) {
			f.relays = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Node: "worker-b", Block: labA1}}}
		}
		added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
		if want := "run again, add-block does not report a relay of an earlier owner: RelayEpoch"; err == nil || !strings.Contains(err.Error(), want) || len(added) == 0 {
			t.Errorf("added %d blocks, %v; want them added and an error with %q", len(added), err, want)
		}
	})
	for _, collides := range []bool{false, true} {
		out, f := sharedCluster(t)
		f.meddle = func(f *fakeClient) {
			f.meddle = nil
			if collides {
				if _, err := AddBlock(t.Context(), f, nil, nil, out, recB); err != nil {
					t.Error(err)
				}
			}
			f.relays = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Node: "worker-b", Block: "ep-gone"}}}
		}
		added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
		if err == nil || !strings.Contains(err.Error(), "the check for relays after the write failed; ") || !strings.Contains(err.Error(), "ep-gone") {
			t.Errorf("collides %t: %v, want an error with ep-gone", collides, err)
		}
		if err != nil && strings.Contains(err.Error(), "the check for collisions after the write failed: ") != collides {
			t.Errorf("collides %t: %v", collides, err)
		}
		if want := out.Records[0].Blocks; !slices.Equal(added, want) {
			t.Errorf("collides %t: added %+v, want %+v", collides, added, want)
		}
		if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err == nil || !strings.Contains(err.Error(), "ep-gone") || added != nil {
			t.Errorf("collides %t, run again: added %+v, %v; want an error with ep-gone", collides, added, err)
		}
	}
}

// add-block run again names the collisions of the blocks that the record
// has in service, and claims their ports unless another record has some.
func TestAddBlockAgainNamesCollisions(t *testing.T) {
	retire := func(r *Record, clean ...bool) {
		r.Blocks[0].Retired = true
		if len(clean) > 0 {
			r.RetiredClean = map[string]bool{r.Blocks[0].Name: clean[0]}
		}
	}
	for _, tc := range []struct {
		name    string
		edit    func(a, b *Record)
		want    string
		claimed bool
	}{
		{"both in service", func(_, _ *Record) {}, "publicTuple: media: ", false},
		{"recB's retired, not reported", func(_, b *Record) { retire(b) }, "retiredUnclean: media: ", false},
		{"recB's retired clean", func(_, b *Record) { retire(b, true) }, "", true},
		{"recA's retired", func(a, _ *Record) { retire(a) }, "", true},
		{"recA's second on the first's ports, not clean", func(a, b *Record) {
			retire(a, false)
			b.Blocks = nil
			e := &a.Blocks[1]
			e.MediaFirst, e.MediaLast = a.Blocks[0].MediaFirst, a.Blocks[0].MediaLast
			e.Name = nameOf(a.Realm, a.LocalIP, *e)
		}, "retiredUnclean: media: ", true},
	} {
		out, f := sharedCluster(t)
		a, b := f.records[recA], f.records[recB]
		// recA's blocks are the plan's, so an edit is in both.
		a.Blocks, b.Blocks = out.Records[0].Blocks, slices.Clone(out.Records[1].Blocks[:1])
		tc.edit(a, b)
		parts := newPartitions()
		for _, claims := range []*Claimer{nil, {Partitions: parts, RevocationRef: "ref"}} {
			added, err := AddBlock(t.Context(), f, nil, claims, out, recA)
			if len(added) != 0 || (err != nil) != (tc.want != "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s, claims %t: added %+v, %v; want nothing added and an error with %q", tc.name, claims != nil, added, err, tc.want)
			}
		}
		ap, e := parts.items["lab."+sharedIP], a.Blocks[1]
		if got := ap != nil && ap.Spec.Has(recA, e.MediaFirst, e.MediaLast); got != tc.claimed {
			t.Errorf("%s: recA's second block has a range %t, want %t", tc.name, got, tc.claimed)
		}
	}
}

// A record restored without a retired block and without the one that has its
// ports since gets those before the latter first, and the rest once its node
// reports the retired one clean. One that has the retired one's gate gets neither.
func TestAddBlockReusedPorts(t *testing.T) {
	out, f := sharedCluster(t)
	blocks := out.Records[0].Blocks
	blocks[0].Retired = true
	e := &blocks[2] // blocks[1] is unrelated
	named := func() { e.Name = nameOf(out.Records[0].Realm, out.Records[0].LocalIP, *e) }
	gate := e.GateIngress
	e.GateIngress = blocks[0].GateIngress
	named()
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err == nil || !strings.Contains(err.Error(), "gateReuse") || added != nil || f.updates != 0 {
		t.Errorf("the retired block's gate: added %+v, %v, %d updates; want nothing written", added, err, f.updates)
	}
	e.GateIngress, e.MediaFirst, e.MediaLast = gate, blocks[0].MediaFirst, blocks[0].MediaLast
	named()
	f.relays = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Node: "worker-b", Block: "ep-gone"}}}
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); err == nil || !strings.Contains(err.Error(), "ep-gone") || added != nil || f.updates != 0 {
		t.Errorf("a relay on another block: added %+v, %v, %d updates; want nothing written", added, err, f.updates)
	}
	f.relays = nil
	added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
	if want := "until status.retiredBlocks names " + blocks[0].Name + " with clean true"; err == nil || !strings.Contains(err.Error(), want) || !slices.Equal(added, blocks[:2]) {
		t.Errorf("added %+v, %v; want the first two blocks and %q", added, err, want)
	}
	for _, clean := range []bool{false, true} {
		f.records[recA].RetiredClean = map[string]bool{blocks[0].Name: clean}
		added, err := AddBlock(t.Context(), f, nil, nil, out, recA)
		if clean != (err == nil && slices.Equal(added, blocks[2:])) || !clean && !strings.Contains(err.Error(), "retiredUnclean") {
			t.Errorf("reported clean %t: added %+v, %v", clean, added, err)
		}
	}
	if got := f.records[recA].Blocks; !slices.Equal(got, blocks) {
		t.Errorf("record has %+v, want %+v", got, blocks)
	}
}

func TestRetireSetsFlag(t *testing.T) {
	out, f := labCluster(t)
	f.records[recA].Blocks = out.Records[0].Blocks
	f.meddle = func(f *fakeClient) {
		f.put(f.records[recA])
		f.meddle = nil
	}
	if did, err := Retire(t.Context(), f, recA, labA1); !did || err != nil {
		t.Fatalf("Retire = %v, %v; want true", did, err)
	}
	want := slices.Clone(out.Records[0].Blocks)
	want[0].Retired = true
	if got := f.records[recA].Blocks; !reflect.DeepEqual(got, want) || f.updates != 2 {
		t.Errorf("blocks after %d updates:\n%+v\nwant\n%+v", f.updates, got, want)
	}
	if did, err := Retire(t.Context(), f, recA, labA1); did || err != nil || f.updates != 2 {
		t.Errorf("again: %v, %v, %d updates; want nothing written", did, err, f.updates)
	}
	if _, err := Retire(t.Context(), f, recA, "ep-0"); err == nil || f.updates != 2 {
		t.Errorf("unknown block: %v, %d updates; want an error and nothing written", err, f.updates)
	}
}

func TestAckOnlyConflictAck(t *testing.T) {
	_, f := labCluster(t)
	r := f.records[recA]
	r.ConflictAck, r.Conflicts = 1, 3
	before := clone(r)
	a, err := AckConflicts(t.Context(), f, recA)
	if err != nil || a != (Ack{From: 1, To: 3}) {
		t.Fatalf("AckConflicts = %+v, %v; want 1 to 3", a, err)
	}
	before.ConflictAck, before.ResourceVersion = 3, f.records[recA].ResourceVersion
	if got := f.records[recA]; !reflect.DeepEqual(got, before) {
		t.Errorf("record:\n%+v\nwant only conflictAck changed:\n%+v", got, before)
	}
	if _, err := AckConflicts(t.Context(), f, recA); err != nil || f.updates != 1 {
		t.Errorf("again: %v, %d updates; want nothing written", err, f.updates)
	}
	f.records[recA].Conflicts = 4
	f.meddle = func(f *fakeClient) {
		f.records[recA].Conflicts = 5
		f.put(f.records[recA])
	}
	if _, err := AckConflicts(t.Context(), f, recA); err == nil || !strings.Contains(err.Error(), "1 more conflicts") {
		t.Errorf("a conflict while writing: %v, want an error", err)
	}
}
