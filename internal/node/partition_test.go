//go:build linux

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

package node

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// fakePartitions answers with the ranges of the one AddressPartition name,
// after onGet, or with NotFound without ranges.
type fakePartitions struct {
	name   string
	ranges []v1alpha1.AddressRange
	err    error
	onGet  func()
}

func (f *fakePartitions) Get(ctx context.Context, name string) (*v1alpha1.AddressPartition, error) {
	locks.NoAPI(ctx)
	if f.onGet != nil {
		f.onGet()
	}
	if f.err != nil {
		return nil, f.err
	}
	if name != f.name || f.ranges == nil {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "addresspartitions"}, name)
	}
	return &v1alpha1.AddressPartition{Spec: v1alpha1.AddressPartitionSpec{Ranges: slices.Clone(f.ranges)}}, nil
}

// partitioned returns a testNode whose record gains the returned block, and
// the AddressPartition with the ranges of both blocks.
func partitioned(t *testing.T) (*testNode, *fakePartitions, string) {
	t.Helper()
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	f := &fakePartitions{name: "lab.10.77.0.11", ranges: []v1alpha1.AddressRange{
		{First: 20000, Last: 20255, Record: testRecord}, {First: 20256, Last: 20511, Record: testRecord}}}
	tn.AddressPartitions = f
	return tn, f, endpoint.DeviceName(b)
}

func TestAddBlocksNeedsRange(t *testing.T) {
	const other = "lab.10.77.0.12"
	for name, tc := range map[string]struct {
		edit func(f *fakePartitions)
		want error
	}{
		"in effect":        {func(*fakePartitions) {}, nil},
		"another record's": {func(f *fakePartitions) { f.ranges[1].Record = other }, errNoRange},
		"on a part of it":  {func(f *fakePartitions) { f.ranges[1].Last = 20259 }, errNoRange},
		"retired":          {func(f *fakePartitions) { f.ranges[1].Retired = true }, errNoRange},
		"no partition":     {func(f *fakePartitions) { f.ranges = nil }, errNoRange},
		"not read":         {func(f *fakePartitions) { f.err = errors.New("no answer") }, reconcile.ErrRetry},
	} {
		t.Run(name, func(t *testing.T) {
			tn, f, block := partitioned(t)
			tc.edit(f)
			err := tn.AddBlocks(t.Context())
			if !errors.Is(err, tc.want) {
				t.Errorf("AddBlocks: %v, want %v", err, tc.want)
			}
			if _, ok := tn.stored(t, block); ok != (tc.want == nil) {
				t.Errorf("block stored %v, want %v", ok, tc.want == nil)
			}
			events := strings.Join(tn.nodeEvents(t, "BlockNotPublished"), "\n")
			if strings.Contains(events, block) != errors.Is(tc.want, errNoRange) {
				t.Errorf("BlockNotPublished Events %q", events)
			}
		})
	}
}

// partitionsByName answers from the fakePartitions of the name.
type partitionsByName map[string]*fakePartitions

func (p partitionsByName) Get(ctx context.Context, name string) (*v1alpha1.AddressPartition, error) {
	return p[name].Get(ctx, name)
}

// twoAddresses is partitioned with the second block at an advertised address
// of its own, whose AddressPartition it returns too.
func twoAddresses(t *testing.T) (*testNode, *fakePartitions, string) {
	t.Helper()
	tn, f, _ := partitioned(t)
	e := &tn.api.eo.Spec.Blocks[1]
	e.AdvertisedIP = "192.0.2.10"
	b, _ := endpoint.ParseBlockEntry(tn.api.eo.Spec, *e)
	e.Name = endpoint.DeviceName(b)
	second := &fakePartitions{name: "lab.192.0.2.10", ranges: f.ranges[1:]}
	f.ranges = f.ranges[:1]
	tn.AddressPartitions = partitionsByName{f.name: f, second.name: second}
	return tn, second, e.Name
}

// A record's blocks can have two advertised addresses. A failed read of one
// adds no block.
func TestAddBlocksReadsEachAddress(t *testing.T) {
	tn, second, block := twoAddresses(t)
	second.err = errors.New("no answer")
	if err := tn.AddBlocks(t.Context()); err == nil {
		t.Error("a failed read is no error")
	}
	if _, ok := tn.stored(t, block); ok {
		t.Error("added a block after a failed read")
	}
	second.err = nil
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := tn.stored(t, block); !ok {
		t.Error("did not add the block at the second address")
	}
}

// The record is read before its AddressPartition: a block that the record
// gains during the read of the partition waits for the next round.
func TestAddBlocksReadsRecordFirst(t *testing.T) {
	tn, f, block := partitioned(t)
	spec := tn.api.eo.Spec
	tn.api.eo.Spec = testEO().Spec
	f.onGet = func() { tn.api.eo.Spec = spec }
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := tn.stored(t, block); ok {
		t.Error("added a block that the record gained after its AddressPartition was asked for")
	}
}

// An Available block without a range is not published; a block with a relay
// is. A failed read changes nothing, and before the first read nothing is
// published.
func TestPublishNeedsRange(t *testing.T) {
	tn, f, _ := partitioned(t)
	tn.api.eo.Spec = testEO().Spec
	plugin := &devicesPlugin{}
	pb, kube := publisher(t, tn, plugin)
	round := func() error {
		return errors.Join(tn.AddBlocks(t.Context()), pb.publish(t.Context(), kube, tn.Node, tn.NodeName))
	}
	f.err = errors.New("no answer")
	if err := round(); err == nil || len(plugin.published) != 1 {
		t.Errorf("before the first read: %v, published %q; want an error and one publication", err, plugin.published)
	}
	if got := tn.publishedDevices(t); len(got) != 1 || len(got[0].Taints) != 1 || got[0].Taints[0].Value != "Frozen" {
		t.Errorf("before the first read: devices %+v, want one with the taint Frozen", got)
	}
	f.err = nil
	if err := round(); err != nil {
		t.Fatal(err)
	}
	f.err = errors.New("no answer")
	if err := tn.AddBlocks(t.Context()); err == nil {
		t.Error("a failed read is no error")
	}
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Errorf("publish after a failed read: %v, want the ranges as last read", err)
	}
	f.err, f.ranges = nil, nil
	if err := round(); err != nil {
		t.Fatal(err)
	}
	if got := tn.nodeEvents(t, "BlockNotPublished"); len(got) != 1 || !strings.Contains(got[0], testBlock) {
		t.Errorf("BlockNotPublished Events %q, want one naming %s", got, testBlock)
	}
	if err := tn.commitBlockState(t.Context(), testBlock, to("Prepared")); err != nil {
		t.Fatal(err)
	}
	if err := round(); err != nil {
		t.Fatal(err)
	}
	if want := []string{testBlock, testBlock, "", testBlock}; !slices.Equal(plugin.published, want) {
		t.Errorf("published devices %q, want %q", plugin.published, want)
	}
}

// After a restart, an AddressPartition that cannot be read freezes the
// Available block at its address. The other blocks are published with
// their own taints.
func TestPublishUnreadPartition(t *testing.T) {
	tn, second, block := twoAddresses(t)
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := tn.commitBlockState(t.Context(), testBlock, to("Quarantined")); err != nil {
		t.Fatal(err)
	}
	tn.ranges.Store(nil)
	plugin := &devicesPlugin{}
	pb, kube := publisher(t, tn, plugin)
	for i, c := range []struct {
		read error
		want map[string]string // the taint of each block
	}{
		{errors.New("no answer"), map[string]string{testBlock: "Quarantined", block: "Frozen"}},
		{nil, map[string]string{testBlock: "Quarantined", block: ""}},
	} {
		second.err = c.read
		if err := tn.AddBlocks(t.Context()); (err != nil) != (c.read != nil) {
			t.Errorf("read %v: AddBlocks: %v", c.read, err)
		}
		if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil || len(plugin.published) != i+1 {
			t.Errorf("read %v: publish: %v, published %q; want %d publications", c.read, err, plugin.published, i+1)
		}
		got := map[string]string{}
		for _, d := range tn.publishedDevices(t) {
			got[d.Name] = ""
			for _, taint := range d.Taints {
				got[d.Name] = taint.Value
			}
		}
		if !maps.Equal(got, c.want) {
			t.Errorf("read %v: taints %v, want %v", c.read, got, c.want)
		}
	}
}

// A record that became another machine's waits for no AddressPartition.
func TestUnreadNotMine(t *testing.T) {
	tn, _, _ := partitioned(t)
	for _, notMine := range []bool{false, true} {
		tn.notMine.Store(notMine)
		tn.publishedDevices(t)
		if got := tn.unread.Load(); got == notMine {
			t.Errorf("another machine's record %v: unread %v, want %v", notMine, got, !notMine)
		}
	}
}

// /readyz answers 503 while an Available block's AddressPartition is not
// read yet, though its slices are published.
func TestRunNotReadyUnreadPartition(t *testing.T) {
	t.Parallel()
	tn, f, _ := partitioned(t)
	tn.api.eo.Spec = testEO().Spec
	var answers atomic.Bool
	f.err = errors.New("no answer")
	f.onGet = func() {
		if answers.Load() {
			f.err = nil
		}
	}
	r := startRun(t, tn)
	if d := r.devices(t, 1); len(d[0].Taints) != 1 || d[0].Taints[0].Value != "Frozen" {
		t.Errorf("device %+v, want it Frozen", d[0])
	}
	why := ""
	for deadline := time.Now().Add(publishWait); !strings.Contains(why, "AddressPartition"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("/readyz says %q after %s, want an AddressPartition not read yet", why, publishWait)
		}
		resp, err := http.Get(r.readyz)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		why = string(b)
	}
	answers.Store(true)
	r.waitReadyz(t, http.StatusOK, publishWait)
}

// The error of a block without a range names the CRDs only while the API
// server does not serve AddressPartitions.
func TestPartitionWithoutCRD(t *testing.T) {
	tn, f, block := partitioned(t)
	ranges := f.ranges
	missing := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusNotFound,
		Reason: metav1.StatusReasonNotFound, Message: "404 page not found"}}
	plain := apierrors.NewGenericServerResponse(http.StatusNotFound, "GET", schema.GroupResource{Group: "dra.voip", Resource: "addresspartitions"},
		f.name, "404 page not found", 0, true)
	for _, c := range []struct {
		name   string
		err    error
		ranges []v1alpha1.AddressRange
		hint   bool
	}{
		{"no CRD", missing, nil, true},
		{"no object", nil, nil, false},
		{"no CRD, a plain 404", plain, nil, true},
		{"another range", nil, ranges[:1], false},
	} {
		f.err, f.ranges = c.err, c.ranges
		if err := tn.AddBlocks(t.Context()); !errors.Is(err, errNoRange) || strings.Contains(err.Error(), "apply the CRDs") != c.hint {
			t.Errorf("%s: AddBlocks: %v, want %v, with the CRDs named: %v", c.name, err, errNoRange, c.hint)
		}
		if _, ok := tn.stored(t, block); ok {
			t.Errorf("%s: added a block without a range", c.name)
		}
	}
	if events := strings.Join(tn.nodeEvents(t, "BlockNotPublished"), "\n"); !strings.Contains(events, "apply the CRDs") {
		t.Errorf("BlockNotPublished Events %q, want one that names the CRDs", events)
	}
}

// A claim can be allocated before its block is withdrawn.
func TestPrepareNeedsRange(t *testing.T) {
	tn, f, _ := partitioned(t)
	tn.api.eo.Spec = testEO().Spec
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("Prepare before the first read: %v, want ErrRetry", err)
	}
	f.ranges[0].Record = "lab.10.77.0.12"
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := tn.prepare(t); !errors.Is(err, errNoRange) || errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("Prepare in another record's range: %v, want %v", err, errNoRange)
	}
	if b, _ := tn.stored(t, testBlock); b.State != "Available" || b.ClaimUID != "" {
		t.Errorf("block %+v, want it Available", b)
	}
	f.ranges[0].Record = testRecord
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := tn.prepare(t); err != nil {
		t.Errorf("Prepare in its own range: %v", err)
	}
	f.ranges = nil
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := tn.prepare(t); err != nil {
		t.Errorf("Prepare again, without a range, of the claim that holds the block: %v", err)
	}
}
