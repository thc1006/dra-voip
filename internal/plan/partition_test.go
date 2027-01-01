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
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// fakePartitions keeps AddressPartitions with the API server's conflicts.
// meddle runs before each write.
type fakePartitions struct {
	items  map[string]*v1alpha1.AddressPartition
	rv     int
	writes int
	meddle func(*fakePartitions)
	down   string // the next call of this method fails with errDown
}

var apResource = schema.GroupResource{Group: "dra.voip", Resource: "addresspartitions"}

func (f *fakePartitions) put(ap *v1alpha1.AddressPartition) {
	f.rv++
	ap = ap.DeepCopy()
	ap.ResourceVersion = strconv.Itoa(f.rv)
	f.items[ap.Name] = ap
}

func (f *fakePartitions) fails(method string) bool {
	if method != f.down {
		return false
	}
	f.down = ""
	return true
}

func (f *fakePartitions) Get(_ context.Context, name string) (*v1alpha1.AddressPartition, error) {
	if f.fails("Get") {
		return nil, errDown
	}
	if ap, ok := f.items[name]; ok {
		return ap.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(apResource, name)
}

func (f *fakePartitions) Create(_ context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error) {
	if f.fails("Create") {
		return nil, errDown
	}
	f.write()
	if f.items[ap.Name] != nil {
		return nil, apierrors.NewAlreadyExists(apResource, ap.Name)
	}
	f.put(ap)
	return ap, nil
}

func (f *fakePartitions) Update(_ context.Context, ap *v1alpha1.AddressPartition) (*v1alpha1.AddressPartition, error) {
	if f.fails("Update") {
		return nil, errDown
	}
	f.write()
	if f.items[ap.Name].ResourceVersion != ap.ResourceVersion {
		return nil, apierrors.NewConflict(apResource, ap.Name, nil)
	}
	f.put(ap)
	return ap, nil
}

func (f *fakePartitions) write() {
	f.writes++
	if m := f.meddle; m != nil {
		f.meddle = nil
		m(f)
	}
}

func newPartitions(ranges ...v1alpha1.AddressRange) *fakePartitions {
	f := &fakePartitions{items: map[string]*v1alpha1.AddressPartition{}}
	if ranges != nil {
		ap := &v1alpha1.AddressPartition{Spec: v1alpha1.AddressPartitionSpec{Realm: "lab", AdvertisedIP: sharedIP, Ranges: ranges}}
		ap.Name = "lab." + sharedIP
		f.put(ap)
	}
	return f
}

const sharedIP = "192.0.2.10"

// sharedCluster is labCluster with every block of the plan at sharedIP,
// where recB's first block has the ports of recA's.
func sharedCluster(t *testing.T) (*Output, *fakeClient) {
	t.Helper()
	out, f := labCluster(t)
	a, b := &out.Records[0].Blocks[0], &out.Records[1].Blocks[0]
	b.MediaFirst, b.MediaLast = a.MediaFirst, a.MediaLast
	for _, r := range out.Records {
		for i := range r.Blocks {
			e := &r.Blocks[i]
			e.AdvertisedIP = sharedIP
			e.Name = nameOf(r.Realm, r.LocalIP, *e)
		}
	}
	return out, f
}

// nameOf returns the name of a block with the fields of e.
func nameOf(realm, localIP string, e v1alpha1.BlockEntry) string {
	b, _ := endpoint.ParseBlockEntry(v1alpha1.EndpointOwnershipSpec{Realm: realm, LocalIP: localIP}, e)
	return endpoint.DeviceName(b)
}

func rangeOf(e v1alpha1.BlockEntry, record string) v1alpha1.AddressRange {
	return v1alpha1.AddressRange{First: e.MediaFirst, Last: e.MediaLast, Record: record}
}

func TestAddBlockClaimsRanges(t *testing.T) {
	out, f := sharedCluster(t)
	parts := newPartitions()
	claims := &Claimer{Partitions: parts}
	if _, err := AddBlock(t.Context(), f, nil, claims, out, recA); err != nil {
		t.Fatal(err)
	}
	var want []v1alpha1.AddressRange
	for _, e := range out.Records[0].Blocks {
		want = append(want, rangeOf(e, recA))
	}
	ap := parts.items["lab."+sharedIP]
	if !reflect.DeepEqual(ap.Spec.Ranges, want) || !reflect.DeepEqual(ap.Finalizers, []string{PartitionFinalizer}) {
		t.Errorf("AddressPartition %+v, want the ranges %+v and its finalizer", ap, want)
	}
	if _, err := AddBlock(t.Context(), f, nil, claims, out, recA); err != nil || parts.writes != 1 {
		t.Errorf("run again: %v, %d writes, want 1", err, parts.writes)
	}
	// A record that has blocks already gets the ranges they lack.
	for _, n := range []int{len(want), 1} {
		f.records[recA].Blocks = slices.Clone(out.Records[0].Blocks[:n])
		parts = newPartitions()
		if added, err := AddBlock(t.Context(), f, nil, &Claimer{Partitions: parts}, out, recA); len(added) != len(want)-n || err != nil ||
			!reflect.DeepEqual(parts.items["lab."+sharedIP].Spec.Ranges, want) {
			t.Errorf("record with %d blocks: added %v, %v, %+v; want the ranges %+v", n, added, err, parts.items, want)
		}
	}
}

func TestAddBlockClaimsAtEachAddress(t *testing.T) {
	out, f := sharedCluster(t)
	r := &out.Records[0]
	r.Blocks[1].AdvertisedIP = "192.0.2.11"
	parts := newPartitions()
	if err := (&Claimer{Partitions: parts}).claim(t.Context(), f, f.records[recA], r.Blocks); err != nil {
		t.Fatal(err)
	}
	for ip, n := range map[string]int{sharedIP: len(r.Blocks) - 1, "192.0.2.11": 1} {
		if ap := parts.items["lab."+ip]; ap == nil || len(ap.Spec.Ranges) != n {
			t.Errorf("AddressPartition of %s: %+v, want %d ranges", ip, ap, n)
		}
	}
}

// recA gains a block on the ports after recB's add-block read the records
// and before it writes its range.
func TestAddBlockChecksAfterClaim(t *testing.T) {
	out, f := sharedCluster(t)
	parts := newPartitions()
	parts.meddle = func(*fakePartitions) { f.records[recA].Blocks = slices.Clone(out.Records[0].Blocks[:1]) }
	added, err := AddBlock(t.Context(), f, nil, &Claimer{Partitions: parts}, out, recB)
	if added != nil || err == nil || !strings.Contains(err.Error(), "publicTuple") || parts.writes != 1 || f.updates != 0 {
		t.Errorf("added %d blocks, %v, %d claims, %d record updates; want recA's block found after the claim", len(added), err, parts.writes, f.updates)
	}
}

// TestAddBlockRace has recB's block added after recA's add-block read the
// records and before it writes its own: only the claim can see it.
func TestAddBlockRace(t *testing.T) {
	out, f := sharedCluster(t)
	block := out.Records[1].Blocks[0]
	first := func(f *fakePartitions) {
		ap := newPartitions(rangeOf(block, recB)).items["lab."+sharedIP]
		f.put(ap)
	}
	for name, parts := range map[string]*fakePartitions{
		"create": newPartitions(),
		"update": newPartitions(v1alpha1.AddressRange{First: 40000, Last: 40003, Record: recB}),
	} {
		parts.meddle = first
		added, err := AddBlock(t.Context(), f, nil, &Claimer{Partitions: parts}, out, recA)
		if added != nil || err == nil || !strings.Contains(err.Error(), "of "+recB) || f.updates != 0 {
			t.Errorf("%s: added %d blocks, %v, %d record updates; want recB's range named and nothing written", name, len(added), err, f.updates)
		}
	}
}

// Without the claim of its ports no block is added, and add-block run again
// on a record that has its blocks fails too.
func TestAddBlockClaimFails(t *testing.T) {
	other := v1alpha1.AddressRange{First: 40000, Last: 40003, Record: recB}
	for method, ranges := range map[string][]v1alpha1.AddressRange{"Get": nil, "Create": nil, "Update": {other}} {
		for _, again := range []bool{false, true} {
			out, f := sharedCluster(t)
			if again {
				f.records[recA].Blocks = slices.Clone(out.Records[0].Blocks)
			}
			parts := newPartitions(ranges...)
			parts.down = method
			added, err := AddBlock(t.Context(), f, nil, &Claimer{Partitions: parts}, out, recA)
			if added != nil || !errors.Is(err, errDown) || f.updates != 0 {
				t.Errorf("%s fails, run again %t: added %d, %v, %d updates; want nothing written and %v", method, again, len(added), err, f.updates, errDown)
			}
		}
	}
}

func TestClaimAfterAnotherRecord(t *testing.T) {
	out, f := sharedCluster(t)
	e := out.Records[1].Blocks[0]
	old := rangeOf(e, recA)
	old.Retired = true
	r := &Record{Name: recB, Realm: "lab"}
	parts := newPartitions(old)
	c := &Claimer{Partitions: parts}
	if err := c.claim(t.Context(), f, r, out.Records[1].Blocks[:1]); err == nil || !strings.Contains(err.Error(), "-revocation-ref") || parts.writes != 0 {
		t.Errorf("without a reference: %v, %d writes; want an error that asks for it", err, parts.writes)
	}
	c.RevocationRef = "ingress-1"
	if err := c.claim(t.Context(), f, r, out.Records[1].Blocks[:2]); err != nil {
		t.Fatal(err)
	}
	moved, fresh := rangeOf(e, recB), rangeOf(out.Records[1].Blocks[1], recB)
	moved.RevocationRef = "ingress-1"
	if got, want := parts.items["lab."+sharedIP].Spec.Ranges, []v1alpha1.AddressRange{old, moved, fresh}; !reflect.DeepEqual(got, want) {
		t.Errorf("ranges %+v, want %+v", got, want)
	}
	// A range on a part of a block does not do.
	part := rangeOf(out.Records[1].Blocks[2], recB)
	part.Last = part.First + 3
	ap := parts.items["lab."+sharedIP]
	ap.Spec.Ranges = append(ap.Spec.Ranges, part)
	if err := c.claim(t.Context(), f, r, out.Records[1].Blocks[2:3]); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Errorf("range on a part of the block: %v, want an error", err)
	}
	// A retired block needs no range.
	retired := out.Records[1].Blocks[2]
	retired.Retired = true
	if err := c.claim(t.Context(), f, r, []v1alpha1.BlockEntry{retired}); err != nil || parts.writes != 1 {
		t.Errorf("retired block: %v, %d writes, want 1", err, parts.writes)
	}
}

// recA has a block on the ports and no range.
func TestClaimAfterAnotherBlock(t *testing.T) {
	out, f := sharedCluster(t)
	e := out.Records[0].Blocks[0]
	r := &Record{Name: recB, Realm: "lab"}
	blocks := out.Records[1].Blocks[:2]
	// The second block's ports are used only at another address or realm.
	elsewhere := blocks[1]
	elsewhere.AdvertisedIP = "192.0.2.11"
	f.records[recA].Blocks = []v1alpha1.BlockEntry{e, elsewhere}
	f.put(&Record{Name: "other.10.77.0.11", Realm: "other", Blocks: blocks[1:]})
	parts := newPartitions()
	c := &Claimer{Partitions: parts, RevocationRef: "ingress-1"}
	a := f.records[recA]
	for _, retired := range []bool{false, true} {
		a.Blocks[0].Retired = retired
		if err := c.claim(t.Context(), f, r, blocks); err == nil || !strings.Contains(err.Error(), "of "+recA) || parts.writes != 0 {
			t.Errorf("block retired %v, not clean: %v, %d writes; want an error that names %s", retired, err, parts.writes, recA)
		}
	}
	a.RetiredClean = map[string]bool{e.Name: true}
	c.RevocationRef = ""
	if err := c.claim(t.Context(), f, r, blocks); err == nil || !strings.Contains(err.Error(), "-revocation-ref") || parts.writes != 0 {
		t.Errorf("without a reference: %v, %d writes; want an error that asks for it", err, parts.writes)
	}
	c.RevocationRef = "ingress-1"
	if err := c.claim(t.Context(), f, r, blocks); err != nil {
		t.Fatal(err)
	}
	moved, fresh := rangeOf(blocks[0], recB), rangeOf(blocks[1], recB)
	moved.RevocationRef = "ingress-1"
	if got, want := parts.items["lab."+sharedIP].Spec.Ranges, []v1alpha1.AddressRange{moved, fresh}; !reflect.DeepEqual(got, want) {
		t.Errorf("ranges %+v, want %+v", got, want)
	}
}

// A planned block is compared with every block of every other record.
func TestEveryBlockCompared(t *testing.T) {
	out, f := sharedCluster(t)
	mine, theirs := out.Records[0].Blocks[:1], out.Records[1].Blocks
	f.put(&Record{Name: "lab.10.77.0.10", Realm: "lab", LocalIP: "10.77.0.10"}) // listed first
	f.records[recB].Blocks = []v1alpha1.BlockEntry{theirs[1], theirs[0]}
	want := "publicTuple: media: " + mine[0].Name + " with " + theirs[0].Name + " media"
	if added, err := AddBlock(t.Context(), f, nil, nil, out, recA); added != nil || err == nil || !strings.Contains(err.Error(), want) || f.updates != 0 {
		t.Errorf("add-block: added %d, %v, %d updates; want nothing written and %q", len(added), err, f.updates, want)
	}
	parts := newPartitions()
	if err := (&Claimer{Partitions: parts}).claim(t.Context(), f, f.records[recA], mine); err == nil || !strings.Contains(err.Error(), "of "+recB) || parts.writes != 0 {
		t.Errorf("claim: %v, %d writes; want nothing written and an error that names %s", err, parts.writes, recB)
	}
}

func TestReleaseRange(t *testing.T) {
	out, f := sharedCluster(t)
	e := out.Records[0].Blocks[0]
	rec := f.records[recA]
	elsewhere := e
	elsewhere.Name, elsewhere.AdvertisedIP = "elsewhere", "192.0.2.11"
	rec.Blocks = []v1alpha1.BlockEntry{out.Records[0].Blocks[1], e, elsewhere}
	parts := newPartitions(rangeOf(e, recA))
	release := func() (bool, error) { return ReleaseRange(t.Context(), f, parts, recA, sharedIP, e.MediaFirst) }
	for _, c := range []struct {
		name    string
		retired bool
		clean   map[string]bool
	}{
		{"block in use", false, nil},
		{"in use again after it was clean", false, map[string]bool{e.Name: true}},
		{"retirement not reported", true, nil},
		{"not clean", true, map[string]bool{e.Name: false}},
	} {
		rec.Blocks[1].Retired, rec.RetiredClean = c.retired, c.clean
		if ok, err := release(); ok || err == nil || !strings.Contains(err.Error(), e.Name) || parts.writes != 0 {
			t.Errorf("%s: released %v, %v; want an error that names the block", c.name, ok, err)
		}
	}
	rec.RetiredClean = map[string]bool{e.Name: true}
	parts.meddle = func(f *fakePartitions) { f.put(f.items["lab."+sharedIP]) }
	if ok, err := release(); !ok || err != nil || parts.writes != 2 || !parts.items["lab."+sharedIP].Spec.Ranges[0].Retired {
		t.Errorf("clean: released %v, %v, %d writes; want it retired by the second", ok, err, parts.writes)
	}
	if ok, err := release(); ok || err != nil || parts.writes != 2 {
		t.Errorf("run again: released %v, %v, %d writes; want nothing written", ok, err, parts.writes)
	}
	if _, err := ReleaseRange(t.Context(), f, parts, recA, sharedIP, 1002); err == nil || !strings.Contains(err.Error(), "no range of "+recA) {
		t.Errorf("unknown port: %v", err)
	}
	parts = newPartitions(rangeOf(e, recB))
	if ok, err := release(); ok || err == nil || !strings.Contains(err.Error(), "no range of "+recA) || parts.writes != 0 {
		t.Errorf("recB's range: released %v, %v, %d writes; want an error", ok, err, parts.writes)
	}
}

// ReleaseRange fails if the record has a block on the range it retired,
// and add-block then claims a new range for the block.
func TestReleaseRangeRacesAddBlock(t *testing.T) {
	out, f := sharedCluster(t)
	e := out.Records[0].Blocks[0]
	out.Records[0].Blocks = out.Records[0].Blocks[:1]
	parts := newPartitions(rangeOf(e, recA))
	claims := &Claimer{Partitions: parts}
	add := func() {
		if _, err := AddBlock(t.Context(), f, nil, claims, out, recA); err != nil {
			t.Error(err)
		}
	}
	parts.meddle = func(*fakePartitions) { add() }
	ok, err := ReleaseRange(t.Context(), f, parts, recA, sharedIP, e.MediaFirst)
	if !ok || err == nil || !strings.Contains(err.Error(), e.Name) {
		t.Errorf("released %v, %v; want true and an error that names the block", ok, err)
	}
	if ok, err := ReleaseRange(t.Context(), f, parts, recA, sharedIP, e.MediaFirst); ok || err == nil || !strings.Contains(err.Error(), e.Name) {
		t.Errorf("run again: released %v, %v; want false and an error that names the block", ok, err)
	}
	add()
	if rs := parts.items["lab."+sharedIP].Spec.Ranges; len(rs) != 2 || !rs[0].Retired || rs[1] != rangeOf(e, recA) {
		t.Errorf("ranges %+v, want a second one of %s after add-block ran again", rs, recA)
	}
}

// add-block ends with a range for its new block, or with an error that
// names the record that has the ports.
func TestAddBlockClaimsAgain(t *testing.T) {
	for _, taken := range []bool{false, true} {
		out, f := sharedCluster(t)
		e := out.Records[0].Blocks[0]
		out.Records[0].Blocks = out.Records[0].Blocks[:1]
		parts := newPartitions(rangeOf(e, recA))
		f.meddle = func(f *fakeClient) {
			f.meddle = nil
			if ok, err := ReleaseRange(t.Context(), f, parts, recA, sharedIP, e.MediaFirst); !ok || err != nil {
				t.Errorf("release-range: %v, %v", ok, err)
			}
			if taken {
				ap := parts.items["lab."+sharedIP]
				ap.Spec.Ranges = append(ap.Spec.Ranges, rangeOf(e, recB))
			}
		}
		added, err := AddBlock(t.Context(), f, nil, &Claimer{Partitions: parts}, out, recA)
		has := parts.items["lab."+sharedIP].Spec.Has(recA, e.MediaFirst, e.MediaLast)
		if taken && (err == nil || !strings.Contains(err.Error(), "of "+recB) || has) {
			t.Errorf("recB has the ports: %v, claimed %v; want an error that names it", err, has)
		}
		if !taken && (len(added) != 1 || err != nil || !has) {
			t.Errorf("added %d blocks, %v, claimed %v; want the ports claimed again", len(added), err, has)
		}
	}
}

// getClient runs before with the number of each Get.
type getClient struct {
	*fakeClient
	n      int
	before func(n int) error
}

func (c *getClient) Get(ctx context.Context, name string) (*Record, error) {
	c.n++
	if err := c.before(c.n); err != nil {
		return nil, err
	}
	return c.fakeClient.Get(ctx, name)
}

func TestReleaseRangeWriteFails(t *testing.T) {
	out, f := sharedCluster(t)
	e := out.Records[0].Blocks[0]
	parts := newPartitions(rangeOf(e, recA))
	parts.down = "Update"
	if ok, err := ReleaseRange(t.Context(), f, parts, recA, sharedIP, e.MediaFirst); ok || !errors.Is(err, errDown) {
		t.Errorf("released %v, %v; want false and the write's error", ok, err)
	}
}

func TestReleaseRangeLooksAgain(t *testing.T) {
	out, f := sharedCluster(t)
	e := out.Records[0].Blocks[0]
	out.Records[0].Blocks = out.Records[0].Blocks[:1]
	parts := newPartitions(rangeOf(e, recA))
	c := &getClient{fakeClient: f, before: func(n int) error {
		if n == 2 {
			return errors.New("no answer")
		}
		return nil
	}}
	if ok, err := ReleaseRange(t.Context(), c, parts, recA, sharedIP, e.MediaFirst); !ok || err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("no second read: released %v, %v; want true and its error", ok, err)
	}
	// The ports are the record's again, for its new block.
	parts = newPartitions(rangeOf(e, recA))
	c.n, c.before = 0, func(n int) error {
		if n == 2 {
			_, err := AddBlock(t.Context(), f, nil, &Claimer{Partitions: parts}, out, recA)
			return err
		}
		return nil
	}
	want := fmt.Sprintf("%s has ports %d to %d in effect", recA, e.MediaFirst, e.MediaLast)
	if ok, err := ReleaseRange(t.Context(), c, parts, recA, sharedIP, e.MediaFirst); !ok || err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("claimed again: released %v, %v; want true and %q", ok, err, want)
	}
	if ap := parts.items["lab."+sharedIP]; !ap.Spec.Ranges[0].Retired || !ap.Spec.Has(recA, e.MediaFirst, e.MediaLast) {
		t.Errorf("ranges %+v, want the first retired and a new one", ap.Spec.Ranges)
	}
}

// release-range run again names the part of the range that the record has
// in effect. Another record may have the ports.
func TestReleaseRangeAgainInEffect(t *testing.T) {
	out, f := sharedCluster(t)
	gone := rangeOf(out.Records[0].Blocks[0], recA)
	gone.Retired = true
	upper := v1alpha1.AddressRange{First: gone.First + 128, Last: gone.Last, Record: recA}
	want := fmt.Sprintf("%s has ports %d to %d in effect", recA, upper.First, upper.Last)
	ok, err := ReleaseRange(t.Context(), f, newPartitions(gone, upper), recA, sharedIP, gone.First)
	if ok || err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("released %v, %v; want false and %q", ok, err, want)
	}
	upper.Record = recB
	if ok, err := ReleaseRange(t.Context(), f, newPartitions(gone, upper), recA, sharedIP, gone.First); ok || err != nil {
		t.Errorf("recB's: released %v, %v; want false and no error", ok, err)
	}
}

// A record can have several ranges that start at one port, of different
// lengths. A block and a range that come after the release count too.
func TestReleaseRangeOlderRanges(t *testing.T) {
	out, f := sharedCluster(t)
	whole := out.Records[0].Blocks[0]
	middle := whole.MediaFirst + 128
	lower, upper := whole, whole
	lower.MediaLast = middle - 1
	upper.Name, upper.MediaFirst = "upper", middle
	retired := func(e v1alpha1.BlockEntry) v1alpha1.AddressRange {
		a := rangeOf(e, recA)
		a.Retired = true
		return a
	}
	for _, tc := range []struct {
		name   string
		ranges []v1alpha1.AddressRange
		later  []v1alpha1.AddressRange
		bare   bool
	}{
		{"the block has a range", []v1alpha1.AddressRange{retired(whole), rangeOf(lower, recA), rangeOf(upper, recA)}, nil, false},
		{"the older range is shorter", []v1alpha1.AddressRange{retired(lower), rangeOf(whole, recA)}, nil, true},
		{"only other ports are claimed again", []v1alpha1.AddressRange{rangeOf(whole, recA)}, []v1alpha1.AddressRange{rangeOf(lower, recA)}, true},
	} {
		f.records[recA].Blocks = nil
		parts := newPartitions(tc.ranges...)
		c := &getClient{fakeClient: f, before: func(n int) error {
			if n == 2 {
				f.records[recA].Blocks = []v1alpha1.BlockEntry{upper}
				ap := parts.items["lab."+sharedIP]
				ap.Spec.Ranges = append(ap.Spec.Ranges, tc.later...)
			}
			return nil
		}}
		ok, err := ReleaseRange(t.Context(), c, parts, recA, sharedIP, whole.MediaFirst)
		if !ok || (err != nil) != tc.bare || tc.bare && !strings.Contains(err.Error(), upper.Name) {
			t.Errorf("%s: released %v, %v; want true and an error %v", tc.name, ok, err, tc.bare)
		}
	}
}
