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
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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
		"unplanned block": {func(_ *Output, f *fakeClient) {
			f.records[recA].Blocks = []v1alpha1.BlockEntry{{Name: "ep-0"}}
		}, "its 1 blocks are not the first of the 4"},
		"other node": {func(_ *Output, f *fakeClient) { f.records[recA].Owners[0].NodeName = "worker-b" }, "not on node worker-a"},
		"no record":  {func(out *Output, _ *fakeClient) { out.Records[0].Name = "lab.10.77.0.99" }, "the plan has no record " + recA},
	} {
		out, f := labCluster(t)
		tc.edit(out, f)
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
		added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
		if err == nil || !strings.Contains(err.Error(), tc.want) || added != nil || f.updates != 0 || sets.creates != 0 {
			t.Errorf("%s: added %d, %d updates, %d sets created, %v; want nothing written and an error with %q",
				name, len(added), f.updates, sets.creates, err, tc.want)
		}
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
