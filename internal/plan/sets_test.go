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
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeSets keeps SetAuthorities in memory and answers as kube-apiserver
// does. read, when set, runs on the stored object at each Get, as the
// Kamailio executor would between two reads; meddle runs on it before
// each update, as voip-controller would.
type fakeSets struct {
	items   map[string]*v1alpha1.SetAuthority
	creates int
	updates int
	read    func(*v1alpha1.SetAuthority)
	meddle  func(*v1alpha1.SetAuthority)
	fail    int   // this many Gets of a set that exists fail
	failErr error // with failErr, a timeout when nil
}

var saResource = schema.GroupResource{Group: "dra.voip", Resource: "setauthorities"}

func (f *fakeSets) Get(_ context.Context, name string) (*v1alpha1.SetAuthority, error) {
	sa, ok := f.items[name]
	if !ok {
		return nil, apierrors.NewNotFound(saResource, name)
	}
	if f.fail > 0 {
		f.fail--
		if f.failErr != nil {
			return nil, f.failErr
		}
		return nil, apierrors.NewTimeoutError("etcd", 1)
	}
	if f.read != nil {
		f.read(sa)
	}
	return sa.DeepCopy(), nil
}

func (f *fakeSets) Create(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	f.creates++
	if _, ok := f.items[sa.Name]; ok {
		return nil, apierrors.NewAlreadyExists(saResource, sa.Name)
	}
	f.items[sa.Name] = sa.DeepCopy()
	return sa.DeepCopy(), nil
}

func (f *fakeSets) Update(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	f.updates++
	old := f.items[sa.Name]
	if f.meddle != nil {
		f.meddle(old)
		old.ResourceVersion += "+"
	}
	if old.ResourceVersion != sa.ResourceVersion {
		return nil, apierrors.NewConflict(saResource, sa.Name, errors.New("changed"))
	}
	f.items[sa.Name] = sa.DeepCopy()
	f.items[sa.Name].ResourceVersion += "+"
	return sa.DeepCopy(), nil
}

func (f *fakeSets) List(context.Context, metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	l := &v1alpha1.SetAuthorityList{}
	for _, sa := range f.items {
		l.Items = append(l.Items, *sa.DeepCopy())
	}
	return l, nil
}

// ackOnRead returns a read that acknowledges a set's revision, Matched, at
// the third read of that revision.
func ackOnRead() func(*v1alpha1.SetAuthority) {
	reads := map[string]int{}
	return func(sa *v1alpha1.SetAuthority) {
		k := fmt.Sprintf("%s/%d", sa.Name, sa.Spec.Revision)
		if reads[k]++; reads[k] == 3 {
			sa.Status = v1alpha1.SetAuthorityStatus{Revision: sa.Spec.Revision, ReadBack: "Matched"}
		}
	}
}

func TestAddBlockWaitsForSets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		ack := ackOnRead()
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
		sets.read = func(sa *v1alpha1.SetAuthority) {
			if len(f.records[recA].Blocks) > 0 && sa.Status.ReadBack != "Matched" {
				t.Errorf("%s read without an acknowledgement after the blocks were added", sa.Name)
			}
			ack(sa)
		}
		planned := out.Records[0].Blocks
		added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
		if err != nil || len(added) != len(planned) {
			t.Fatalf("AddBlock = %d blocks, %v; want the plan's %d", len(added), err, len(planned))
		}
		for _, e := range planned {
			name := fmt.Sprintf("set-%d", e.KamailioSetID)
			want := v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID,
				Member: fmt.Sprintf("udp:%s:%d", e.GateIngress.BindIP, e.GateIngress.Port), Revision: 1}
			if sa := sets.items[name]; sa == nil || sa.Spec != want {
				t.Errorf("%s: %+v, want %+v", name, sa, want)
			}
		}

		// Run again, it finds every set and writes nothing.
		updates := f.updates
		if added, err := AddBlock(t.Context(), f, sets, nil, out, recA); added != nil || err != nil ||
			sets.creates != len(planned) || f.updates != updates {
			t.Errorf("again: added %v, %v, %d creates, %d updates; want nothing written", added, err, sets.creates, f.updates)
		}
	})
}

// Blocks a record has without their sets, as added without witness
// source kamailio, get them when add-block runs again.
func TestAddBlockAddsMissingSets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		if _, err := AddBlock(t.Context(), f, nil, nil, out, recA); err != nil {
			t.Fatal(err)
		}
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead()}
		if added, err := AddBlock(t.Context(), f, sets, nil, out, recA); added != nil || err != nil {
			t.Fatalf("AddBlock = %v, %v; want nothing added", added, err)
		}
		if n := len(out.Records[0].Blocks); len(sets.items) != n {
			t.Errorf("%d sets, want one for each of the %d blocks", len(sets.items), n)
		}
	})
}

// They get them too when a block collides, and the retired block's set is
// disabled. add-block reports the collision also when the executor does not
// acknowledge the sets.
func TestAddBlockSetsDespiteCollision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, read := range []func(*v1alpha1.SetAuthority){ackOnRead(), nil} {
			out, f := sharedCluster(t)
			n := len(out.Records[0].Blocks)
			f.records[recA].Blocks, f.records[recB].Blocks = out.Records[0].Blocks, out.Records[1].Blocks
			second := &out.Records[0].Blocks[1]
			second.Retired = true
			f.records[recA].RetiredClean = map[string]bool{second.Name: true}
			sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: read}
			if _, err := AddBlock(t.Context(), f, sets, nil, out, recA); err == nil || !strings.Contains(err.Error(), "publicTuple") || len(sets.items) != n {
				t.Errorf("acknowledged %t: %v and %d sets; want the collision and a set for each of the %d blocks", read != nil, err, len(sets.items), n)
			}
			for name, sa := range sets.items {
				if want := read != nil && name == setName(second.KamailioSetID); sa.Spec.Disabled != want {
					t.Errorf("acknowledged %t: %s disabled %t, want %t", read != nil, name, sa.Spec.Disabled, want)
				}
			}
		}
	})
}

func TestAddBlockRefusesSet(t *testing.T) {
	for name, tc := range map[string]struct {
		have func(e v1alpha1.BlockEntry) v1alpha1.SetAuthoritySpec
		want string
	}{
		"other member": {func(e v1alpha1.BlockEntry) v1alpha1.SetAuthoritySpec {
			return v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: "udp:10.77.0.99:25001", Revision: 1}
		}, "has member udp:10.77.0.99:25001"},
		"retired": {func(e v1alpha1.BlockEntry) v1alpha1.SetAuthoritySpec {
			return v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: member(e), Disabled: true, Revision: 2}
		}, "is retired"},
	} {
		synctest.Test(t, func(t *testing.T) {
			out, f := labCluster(t)
			e := out.Records[0].Blocks[0]
			n := fmt.Sprintf("set-%d", e.KamailioSetID)
			sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{n: {Spec: tc.have(e)}}, read: ackOnRead()}
			sets.items[n].Name = n
			added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
			if err == nil || !strings.Contains(err.Error(), tc.want) || added != nil || f.updates != 0 {
				t.Errorf("%s: added %d, %d updates, %v; want nothing written and an error with %q", name, len(added), f.updates, err, tc.want)
			}
		})
	}
}

// A block's member may be in no other set, such as the set of an
// earlier plan that gave the block another set id.
func TestAddBlockRefusesMemberOfOtherSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, f := labCluster(t)
		out, err := planLab(t, func(_, b0 map[string]any) { b0["kamailioSetID"] = 50 })
		if err != nil {
			t.Fatal(err)
		}
		e := out.Records[0].Blocks[0]
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{"set-1": {ObjectMeta: metav1.ObjectMeta{Name: "set-1"},
			Spec: v1alpha1.SetAuthoritySpec{SetID: 1, Member: member(e), Revision: 1}}}, read: ackOnRead()}
		added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
		want := "block " + e.Name + "'s member " + member(e) + " is in set-1 already"
		if err == nil || !strings.Contains(err.Error(), want) || added != nil || f.updates != 0 || sets.creates != 0 {
			t.Errorf("added %d, %d updates, %d sets created, %v; want nothing written and an error with %q",
				len(added), f.updates, sets.creates, err, want)
		}
	})
}

// add-block waits for 60 new sets that are acknowledged one each 11 s, the
// last one first, and no longer for the sets that are there already.
func TestAddSetsOneByOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var blocks []v1alpha1.BlockEntry
		for id := range int32(60) {
			blocks = append(blocks, v1alpha1.BlockEntry{KamailioSetID: id + 1, GateIngress: v1alpha1.ListenerSpec{BindIP: "10.0.0.1", Port: 2000 + id}})
		}
		start := time.Now()
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: func(sa *v1alpha1.SetAuthority) {
			if time.Since(start) >= time.Duration(61-sa.Spec.SetID)*11*time.Second {
				sa.Status = v1alpha1.SetAuthorityStatus{Revision: 1, ReadBack: "Matched"}
			}
		}}
		if err := addSets(t.Context(), sets, blocks); err != nil {
			t.Errorf("addSets = %v after %v", err, time.Since(start))
		}

		sets.read = nil
		delete(sets.items, "set-60")
		start = time.Now()
		err := addSets(t.Context(), sets, blocks)
		if waited := time.Since(start); err == nil || waited != ackWait+setWait {
			t.Errorf("one set without an acknowledgement: %v after %v, want an error after %v", err, waited, ackWait+setWait)
		}
	})
}

// Without an acknowledgement, add-block names the executor's last status,
// also when the reads that the end of the wait cut off failed.
func TestAddBlockWithoutAck(t *testing.T) {
	for _, c := range []struct {
		name     string
		cut      bool // reads after the first fail as the end of the wait does
		revision int64
	}{{"reads", false, 0}, {"reads cut off", true, 0}, {"written but mismatched", false, 1}} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				out, f := labCluster(t)
				sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
				sets.read = func(sa *v1alpha1.SetAuthority) {
					sa.Status = v1alpha1.SetAuthorityStatus{Revision: c.revision, ReadBack: "Mismatched"}
					if c.cut {
						sets.fail, sets.failErr = 1<<20, context.DeadlineExceeded
					}
				}
				start := time.Now()
				added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
				want := fmt.Sprintf(`set-1: no acknowledgement of revision 1 from the Kamailio executor, which wrote revision %d read back "Mismatched"`, c.revision)
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), want) || added != nil || f.updates != 0 {
					t.Errorf("added %d, %d updates, %v; want nothing written and %q", len(added), f.updates, err, want)
				}
				want4 := ackWait + 4*setWait
				if waited := time.Since(start); waited != want4 {
					t.Errorf("waited %v for four sets, want %v", waited, want4)
				}
			})
		})
	}
}

// A failed read of a set during the wait is read again until the wait
// ends, but a set that is gone ends it at its next read.
func TestAddBlockAckAfterFailedRead(t *testing.T) {
	for _, c := range []struct {
		name   string
		fail   int
		gone   bool
		want   string // in the error; none when empty
		waited time.Duration
	}{
		{name: "one failed read", fail: 1},
		{name: "every read fails", fail: 1 << 20, want: "set-1: no acknowledgement of revision 1 from the Kamailio executor, the last read failed: Timeout",
			waited: ackWait + 4*setWait},
		{name: "gone", gone: true, want: "set-1: setauthorities.dra.voip \"set-1\" not found", waited: ackPoll},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				out, f := labCluster(t)
				sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead(), fail: c.fail}
				if c.gone {
					sets.read = func(sa *v1alpha1.SetAuthority) { delete(sets.items, sa.Name) }
				}
				start := time.Now()
				added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
				waited := time.Since(start)
				if c.want == "" && (err != nil || len(added) != len(out.Records[0].Blocks)) {
					t.Errorf("added %d, %v; want the plan's %d blocks", len(added), err, len(out.Records[0].Blocks))
				}
				if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || added != nil || f.updates != 0) {
					t.Errorf("added %d, %d updates, %v; want nothing written and an error with %q", len(added), f.updates, err, c.want)
				}
				if c.want != "" && waited != c.waited {
					t.Errorf("waited %v, want %v", waited, c.waited)
				}
			})
		})
	}
}

// A record that gains a colliding block while add-block waits for the
// sets is seen before the record is written.
func TestAddBlockCollisionDuringAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		ack := ackOnRead()
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
		sets.read = func(sa *v1alpha1.SetAuthority) {
			// recB moves to worker-a: its backend shares 127.0.0.1:26001.
			if b := f.records[recB]; b.Owners[0].NodeName != "worker-a" {
				b.Owners[0].NodeName, b.Blocks = "worker-a", out.Records[1].Blocks[:1]
				f.put(b)
			}
			ack(sa)
		}
		added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
		want := "bindTuple: relayBackend: " + labA1
		if err == nil || !strings.Contains(err.Error(), want) || added != nil || f.updates != 0 {
			t.Errorf("added %d, %d updates, %v; want no record written and an error with %q", len(added), f.updates, err, want)
		}
	})
}

// A relay that add-block refuses is also found when its RelayEpoch comes while
// add-block waits for the sets. One that is there before leaves no set behind.
func TestAddBlockRelayDuringAck(t *testing.T) {
	for _, before := range []bool{false, true} {
		for _, block := range []string{"ep-gone", labA1} {
			synctest.Test(t, func(t *testing.T) {
				out, f := labCluster(t)
				relays := []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Node: "worker-b", Block: block}}}
				if before {
					f.relays = relays
				}
				ack := ackOnRead()
				sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
				sets.read = func(sa *v1alpha1.SetAuthority) {
					f.relays = relays
					ack(sa)
				}
				added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
				if err == nil || !strings.Contains(err.Error(), block) || added != nil || f.updates != 0 {
					t.Errorf("before %t: added %d, %d updates, %v; want no record written and an error with %s", before, len(added), f.updates, err, block)
				}
				if before && len(sets.items) != 0 {
					t.Errorf("relay on %s: %d SetAuthorities, want none", block, len(sets.items))
				}
			})
		}
	}
}

// A block added without its set, as with witness source none, gets it
// when add-block appends the next blocks.
func TestAddBlockAppendsWithMissingSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		planned := out.Records[0].Blocks
		f.records[recA].Blocks = planned[:1]
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead()}
		if added, err := AddBlock(t.Context(), f, sets, nil, out, recA); len(added) != len(planned)-1 || err != nil {
			t.Fatalf("AddBlock = %d blocks, %v; want %d", len(added), err, len(planned)-1)
		}
		if n := setName(planned[0].KamailioSetID); sets.items[n] == nil {
			t.Errorf("no %s for block %s, which the record had", n, planned[0].Name)
		}
	})
}

// add-block waits for the sets of the blocks it adds, not for
// voip-controller's later writes to a set the executor acknowledged.
func TestAddBlockSkipsAcknowledgedSets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		planned := out.Records[0].Blocks
		f.records[recA].Blocks = planned[:2]
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
		for i, e := range planned[:2] {
			n := setName(e.KamailioSetID)
			sets.items[n] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: n},
				Spec:   v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: member(e), Revision: int64(2 - i)},
				Status: v1alpha1.SetAuthorityStatus{Revision: 1, ReadBack: "Matched"}}
		}
		ack := ackOnRead()
		first := setName(planned[0].KamailioSetID)
		sets.read = func(sa *v1alpha1.SetAuthority) {
			if sa.Name != first {
				ack(sa)
			}
		}
		if added, err := AddBlock(t.Context(), f, sets, nil, out, recA); len(added) != 2 || err != nil {
			t.Errorf("AddBlock = %d blocks, %v; want 2 without waiting for revision 2 of %s", len(added), err, first)
		}
	})
}

// Once retire has disabled a block's set, add-block with the plan that
// marks the block retired finds nothing to do.
func TestAddBlockAfterRetire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead()}
		if _, err := AddBlock(t.Context(), f, sets, nil, out, recA); err != nil {
			t.Fatal(err)
		}
		if _, err := Retire(t.Context(), f, recA, labA1); err != nil {
			t.Fatal(err)
		}
		f.records[recA].RetiredClean = map[string]bool{labA1: true}
		if _, err := DisableSet(t.Context(), f, sets, recA, labA1); err != nil {
			t.Fatal(err)
		}
		out.Records[0].Blocks[0].Retired = true
		if added, err := AddBlock(t.Context(), f, sets, nil, out, recA); added != nil || err != nil {
			t.Errorf("AddBlock = %v, %v; want nothing added and no error", added, err)
		}
	})
}

// add-block run again with the plan that marks a block retired disables
// its set once the node reports the block Retired, and not before.
func TestAddBlockDisablesRetiredSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead()}
		if _, err := AddBlock(t.Context(), f, sets, nil, out, recA); err != nil {
			t.Fatal(err)
		}
		if _, err := Retire(t.Context(), f, recA, labA1); err != nil {
			t.Fatal(err)
		}
		out.Records[0].Blocks[0].Retired = true
		name := setName(out.Records[0].Blocks[0].KamailioSetID)
		for _, retired := range []bool{false, true} {
			if retired {
				f.records[recA].RetiredClean = map[string]bool{labA1: true}
			}
			if added, err := AddBlock(t.Context(), f, sets, nil, out, recA); added != nil || err != nil {
				t.Fatalf("AddBlock = %v, %v; want nothing added and no error", added, err)
			}
			sa := sets.items[name]
			if sa.Spec.Disabled != retired || sa.Status.Revision != sa.Spec.Revision {
				t.Errorf("reported Retired %v: %s spec %+v, status %+v", retired, name, sa.Spec, sa.Status)
			}
		}
	})
}

// Without sets, add-block run again with the retired block writes nothing.
func TestAddBlockRetiredWithoutSets(t *testing.T) {
	out, f := labCluster(t)
	if _, err := AddBlock(t.Context(), f, nil, nil, out, recA); err != nil {
		t.Fatal(err)
	}
	if _, err := Retire(t.Context(), f, recA, labA1); err != nil {
		t.Fatal(err)
	}
	out.Records[0].Blocks[0].Retired = true
	f.records[recA].RetiredClean = map[string]bool{labA1: true}
	updates := f.updates
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); added != nil || err != nil || f.updates != updates {
		t.Errorf("AddBlock = %v, %v, %d more updates; want nothing", added, err, f.updates-updates)
	}
}

// add-block fails when the executor never acknowledges the disabled set.
func TestAddBlockRetiredSetWithoutAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead()}
		if _, err := AddBlock(t.Context(), f, sets, nil, out, recA); err != nil {
			t.Fatal(err)
		}
		if _, err := Retire(t.Context(), f, recA, labA1); err != nil {
			t.Fatal(err)
		}
		out.Records[0].Blocks[0].Retired = true
		f.records[recA].RetiredClean = map[string]bool{labA1: true}
		sets.read = func(*v1alpha1.SetAuthority) {}
		name := setName(out.Records[0].Blocks[0].KamailioSetID)
		added, err := AddBlock(t.Context(), f, sets, nil, out, recA)
		if added != nil || err == nil || !strings.Contains(err.Error(), "no acknowledgement") {
			t.Errorf("AddBlock = %v, %v; want an error that names the missing acknowledgement", added, err)
		}
		if sa := sets.items[name]; !sa.Spec.Disabled || sa.Status.Revision == sa.Spec.Revision {
			t.Errorf("%s spec %+v, status %+v; want it disabled and not acknowledged", name, sa.Spec, sa.Status)
		}
	})
}

// retiredSet returns base-lab with block labA1 of recA retired and its set
// written by voip-controller, at revision 5, which the executor acknowledged.
func retiredSet(t *testing.T) (*fakeClient, *fakeSets, v1alpha1.SetAuthoritySpec) {
	t.Helper()
	out, f := labCluster(t)
	f.records[recA].Blocks = out.Records[0].Blocks
	if _, err := Retire(t.Context(), f, recA, labA1); err != nil {
		t.Fatal(err)
	}
	e := out.Records[0].Blocks[0]
	spec := v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: member(e), Revision: 5, Term: 2, ClaimUID: "claim-1", Drained: true}
	sa := &v1alpha1.SetAuthority{Spec: spec, Status: v1alpha1.SetAuthorityStatus{Revision: 5, ReadBack: "Matched"}}
	sa.Name, sa.ResourceVersion = setName(e.KamailioSetID), "1"
	return f, &fakeSets{items: map[string]*v1alpha1.SetAuthority{sa.Name: sa}, read: ackOnRead()}, spec
}

func TestDisableSetWaitsForRetired(t *testing.T) {
	f, sets, _ := retiredSet(t)
	if did, err := DisableSet(t.Context(), f, sets, recA, labA1); did || !errors.Is(err, ErrNotRetired) || sets.updates != 0 {
		t.Errorf("DisableSet = %v, %v, %d updates; want ErrNotRetired and nothing written", did, err, sets.updates)
	}
}

func TestDisableSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, sets, want := retiredSet(t)
		f.records[recA].RetiredClean = map[string]bool{labA1: true}
		// voip-controller writes the set once in between.
		sets.meddle = func(sa *v1alpha1.SetAuthority) {
			sa.Spec.EndCalls++
			sa.Spec.Revision++
			sets.meddle = nil
		}
		if did, err := DisableSet(t.Context(), f, sets, recA, labA1); !did || err != nil {
			t.Fatalf("DisableSet = %v, %v; want true", did, err)
		}
		sa := sets.items[setName(want.SetID)]
		want.Disabled, want.EndCalls, want.Revision = true, 1, 7
		if sa.Spec != want || sa.Status.Revision != 7 || sets.updates != 2 {
			t.Errorf("after %d updates: spec %+v, status %+v; want %+v acknowledged", sets.updates, sa.Spec, sa.Status, want)
		}
		if did, err := DisableSet(t.Context(), f, sets, recA, labA1); did || err != nil || sets.updates != 2 {
			t.Errorf("again: %v, %v, %d updates; want nothing written", did, err, sets.updates)
		}
	})
}

// The executor acknowledges the revision voip-controller wrote after the
// one that disabled the set.
func TestDisableSetLaterAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, sets, _ := retiredSet(t)
		f.records[recA].RetiredClean = map[string]bool{labA1: true}
		ack := ackOnRead()
		sets.read = func(sa *v1alpha1.SetAuthority) {
			if sa.Spec.Disabled && sa.Spec.Revision == 6 {
				sa.Spec.Revision = 7
			}
			ack(sa)
		}
		if did, err := DisableSet(t.Context(), f, sets, recA, labA1); !did || err != nil {
			t.Errorf("DisableSet = %v, %v; want true once revision 7 is acknowledged", did, err)
		}
	})
}

// A block retired after a quarantine is listed with clean false; its set is
// disabled all the same.
func TestDisableSetAfterQuarantine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, sets, want := retiredSet(t)
		f.records[recA].RetiredClean = map[string]bool{labA1: false}
		if did, err := DisableSet(t.Context(), f, sets, recA, labA1); !did || err != nil {
			t.Fatalf("DisableSet = %v, %v; want true", did, err)
		}
		if sa := sets.items[setName(want.SetID)]; !sa.Spec.Disabled {
			t.Errorf("spec %+v, want disabled", sa.Spec)
		}
	})
}

func TestDisableSetRefusesOtherMember(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, sets, want := retiredSet(t)
		f.records[recA].RetiredClean = map[string]bool{labA1: true}
		sets.items[setName(want.SetID)].Spec.Member = "udp:10.77.0.99:25001"
		did, err := DisableSet(t.Context(), f, sets, recA, labA1)
		if did || err == nil || !strings.Contains(err.Error(), "has member udp:10.77.0.99:25001") || sets.updates != 0 {
			t.Errorf("DisableSet = %v, %v, %d updates; want nothing written and an error naming the member", did, err, sets.updates)
		}
	})
}
