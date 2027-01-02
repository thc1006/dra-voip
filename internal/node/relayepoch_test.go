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
	"strconv"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeRelayEpochs keeps RelayEpochs by name. onCreate runs first and may
// fail the Create; onGet runs after a Get has read; List fails with
// listErr and Delete with deleteErr.
type fakeRelayEpochs struct {
	mu        sync.Mutex
	objs      map[string]*v1alpha1.RelayEpoch
	onCreate  func() error
	onGet     func()
	onDelete  func()
	getErr    error // of the next Get
	listErr   error
	deleteErr error
	lists     int
	updates   int
	late      bool // the next status write takes effect and returns an error
}

func (f *fakeRelayEpochs) Create(_ context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	if f.onCreate != nil {
		if err := f.onCreate(); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.objs[re.Name] != nil {
		return nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, re.Name)
	}
	if f.objs == nil {
		f.objs = map[string]*v1alpha1.RelayEpoch{}
	}
	f.objs[re.Name] = re.DeepCopy()
	return re, nil
}

func (f *fakeRelayEpochs) Get(_ context.Context, name string) (*v1alpha1.RelayEpoch, error) {
	if f.onGet != nil {
		defer f.onGet()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.getErr; err != nil {
		f.getErr = nil
		return nil, err
	}
	if re := f.objs[name]; re != nil {
		return re.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, name)
}

// UpdateStatus writes the status of re at its resourceVersion, as the
// status subresource does, and counts it.
func (f *fakeRelayEpochs) UpdateStatus(_ context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates++
	got := f.objs[re.Name]
	switch {
	case got == nil:
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, re.Name)
	case got.ResourceVersion != re.ResourceVersion:
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, re.Name, errors.New("stale"))
	}
	got.Status = re.Status
	got.ResourceVersion = strconv.Itoa(f.updates)
	if f.late {
		f.late = false
		return nil, context.DeadlineExceeded
	}
	return got.DeepCopy(), nil
}

func (f *fakeRelayEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	if f.listErr != nil {
		return nil, f.listErr
	}
	l := &v1alpha1.RelayEpochList{}
	for _, re := range f.objs {
		l.Items = append(l.Items, *re.DeepCopy())
	}
	return l, nil
}

func (f *fakeRelayEpochs) Delete(_ context.Context, name string, _ metav1.DeleteOptions) error {
	if f.onDelete != nil {
		f.onDelete()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.objs[name] == nil {
		return apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, name)
	}
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.objs, name)
	return nil
}

// recorded returns the RelayEpoch name state.db keeps for epoch.
func (tn *testNode) recorded(t *testing.T, epoch ids.EpochID) string {
	t.Helper()
	var e state.Epoch
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
		e, _, err = tx.Epoch(testRecord, epoch)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return e.RelayEpoch
}

// The RelayEpoch comes after the local commit; when it cannot be created,
// the relay asks again and gets it with the same epoch.
func TestRelayEpochAfterLocalCommit(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.res.onCreate = func() error {
		if s := tn.block(t).State; s != "Starting" {
			t.Errorf("RelayEpoch created with the block %s", s)
		}
		return errors.New("API down")
	}
	if r := tn.authorize(t); r.Result != authority.Unavailable || len(tn.res.objs) != 0 {
		t.Fatalf("reply %+v with %d RelayEpochs, want Unavailable and none", r, len(tn.res.objs))
	}
	tn.res.onCreate = nil
	r := tn.authorize(t)
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil {
		t.Fatalf("again: reply %+v, %v", r, err)
	}
	name := v1alpha1.RelayEpochName("worker-a", testBlock, r.Epoch, false)
	want := v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock, ClaimUID: testUID, PodUID: testPod, Epoch: r.Epoch, SetID: 1, Incarnation: 1}
	if re := tn.res.objs[name]; re == nil || re.Spec != want {
		t.Errorf("RelayEpoch %s: %+v, want spec %+v", name, re, want)
	}
	if got := tn.recorded(t, epoch); got != name {
		t.Errorf("recorded name %q, want %s", got, name)
	}
}

// The RelayEpoch names the Pod the start was authorized for, on the first
// request and on one that settles an earlier request's CAS.
func TestRelayEpochNamesPod(t *testing.T) {
	for _, lost := range []int{0, 1} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		tn.api.lostCAS = lost
		r := tn.authorize(t)
		if lost > 0 {
			r = tn.authorize(t)
		}
		re := tn.res.objs[v1alpha1.RelayEpochName("worker-a", testBlock, r.Epoch, false)]
		if r.Result != authority.OK || re == nil || re.Spec.PodUID != testPod {
			t.Errorf("%d CAS answers lost: reply %+v, RelayEpoch %+v; want OK and Pod %s", lost, r, re, testPod)
		}
	}
}

// A start whose claim does not hold the block gets Revoked and no RelayEpoch,
// and the block goes to Cleaning once the relay ends.
func TestRelayEpochNeedsHolder(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	epoch := tn.addEpoch(t, testUID)
	tn.setBlock(t, "Starting", false)
	tn.setHolder(t, "")
	if r := tn.Node.started(t.Context(), epoch, testPod); r.Result != authority.Revoked {
		t.Errorf("reply %+v, want %s", r, authority.Revoked)
	}
	for name, re := range tn.res.objs {
		t.Errorf("RelayEpoch %s created: %+v", name, re.Spec)
	}
	tn.watch(testBlock, epoch, proc.Identity{PID: 1})
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.block(t).State != "Cleaning" {
		t.Errorf("relay ended: %v, block %s, want Cleaning", err, tn.block(t).State)
	}
}

// An object whose name is not recorded goes to Ended as well once the
// relay has ended. Another epoch's object is left alone.
func TestEpochStatusWithoutName(t *testing.T) {
	for _, long := range []bool{false, true} {
		tn := newTestNode(t)
		tn.prepared(t)
		epoch := tn.addEpoch(t, testUID)
		tn.setBlock(t, "Starting", false)
		tn.setHolder(t, "")
		object := func(epoch string, long bool) *v1alpha1.RelayEpoch {
			return &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.RelayEpochName("worker-a", testBlock, epoch, long)},
				Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock, ClaimUID: testUID, PodUID: testPod, Epoch: epoch, SetID: 1, Incarnation: 1}}
		}
		own, other := object(epoch.String(), long), object(epoch.String(), !long)
		other.Spec.Epoch = "0123456789abcdef0123456789abcdef"
		tn.res.objs = map[string]*v1alpha1.RelayEpoch{own.Name: own, other.Name: other}
		tn.watch(testBlock, epoch, proc.Identity{PID: 1})
		tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
		if err := errors.Join(tn.WatchEpochs(t.Context()), tn.SyncEpochStatus(t.Context())); err != nil {
			t.Fatal(err)
		}
		if got := tn.res.objs[own.Name].Status.Node.Phase; got != "Ended" {
			t.Errorf("long %v: phase %q, want Ended", long, got)
		}
		if got := tn.res.objs[other.Name].Status.Node.Phase; got != "" {
			t.Errorf("long %v: phase %q of another epoch, want none", long, got)
		}
	}
}

// A name taken for the same node, block and epoch is reused; for another
// the long name is used, and a second collision leaves no name recorded.
func TestRelayEpochNameCollision(t *testing.T) {
	const other = "0123456789abcdef0123456789abcdef"
	for _, c := range []struct {
		name        string
		short, long string // the epoch of an object there already
		want        string // the name recorded
		objects     int    // there after
	}{
		{"same epoch, other fields", "this", "", "short", 1},
		{"other epoch", other, "", "long", 2},
		{"both taken", other, other, "", 2},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		epoch := tn.addEpoch(t, testUID)
		short := v1alpha1.RelayEpochName("worker-a", testBlock, epoch.String(), false)
		long := v1alpha1.RelayEpochName("worker-a", testBlock, epoch.String(), true)
		tn.res.objs = map[string]*v1alpha1.RelayEpoch{}
		for name, e := range map[string]string{short: c.short, long: c.long} {
			if e == "this" {
				e = epoch.String()
			}
			if e != "" {
				// A default the API server filled in, say.
				spec := v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock, ClaimUID: testUID, PodUID: testPod, Epoch: e, SetID: 7, Incarnation: 1}
				tn.res.objs[name] = &v1alpha1.RelayEpoch{Spec: spec}
			}
		}
		if err := tn.relayEpoch(context.Background(), epoch, testPod); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		want := map[string]string{"short": short, "long": long}[c.want]
		if got := tn.recorded(t, epoch); got != want || len(tn.res.objs) != c.objects {
			t.Errorf("%s: recorded %q with %d objects, want %q with %d", c.name, got, len(tn.res.objs), want, c.objects)
		}
	}
}

// setHolder makes uid the claim that holds testBlock.
func (tn *testNode) setHolder(t *testing.T, uid string) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.ClaimUID = uid
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A recorded RelayEpoch of the block's claim that went away is created
// again under its name and spec, also under the long name. An object
// under that name stays; one with another spec than a drain request is
// reported. One of an earlier claim that CollectEpochs deleted is not
// created again.
func TestRelayEpochLost(t *testing.T) {
	const other = "0123456789abcdef0123456789abcdef"
	const earlier = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	logged := captureLog(t)
	for _, c := range []struct {
		name     string
		claim    string
		long     bool                           // the short name is another epoch's
		there    func(*v1alpha1.RelayEpochSpec) // changes the object left under the recorded name
		want     bool                           // the object is created again
		reported bool
	}{
		{"short name", testUID, false, nil, true, false},
		{"long name", testUID, true, nil, true, false},
		{"drain asked", testUID, false, func(s *v1alpha1.RelayEpochSpec) { s.Drain.Requested = true }, false, false},
		{"other spec there", testUID, false, func(s *v1alpha1.RelayEpochSpec) { s.PodUID = earlier }, false, true},
		{"earlier claim", earlier, false, nil, false, false},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		epoch := tn.addEpoch(t, c.claim)
		tn.setHolder(t, c.claim)
		tn.res.objs = map[string]*v1alpha1.RelayEpoch{}
		if c.long {
			taken := v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock, ClaimUID: testUID, PodUID: testPod, Epoch: other, SetID: 1, Incarnation: 1}
			tn.res.objs[v1alpha1.RelayEpochName("worker-a", testBlock, epoch.String(), false)] = &v1alpha1.RelayEpoch{Spec: taken}
		}
		if err := tn.relayEpoch(t.Context(), epoch, testPod); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		tn.setHolder(t, testUID)
		name := tn.recorded(t, epoch)
		created := tn.res.objs[name]
		if want := v1alpha1.RelayEpochName("worker-a", testBlock, epoch.String(), c.long); name != want || created == nil {
			t.Fatalf("%s: recorded %q with %v, want %s created", c.name, name, created, want)
		}
		var there *v1alpha1.RelayEpoch
		switch {
		case c.claim != testUID:
			if err := tn.CollectEpochs(t.Context()); err != nil || tn.res.objs[name] != nil {
				t.Fatalf("%s: CollectEpochs = %v, %s still there", c.name, err, name)
			}
		case c.there != nil:
			there = created.DeepCopy()
			c.there(&there.Spec)
			tn.res.objs[name] = there.DeepCopy()
		default:
			delete(tn.res.objs, name)
		}
		logged.Reset()
		if err := tn.SyncRelayEpochs(t.Context()); err != nil {
			t.Fatalf("%s: sync: %v", c.name, err)
		}
		got := tn.res.objs[name]
		if reported := strings.Contains(logged.String(), "holds another spec"); reported != c.reported {
			t.Errorf("%s: reported another spec %v, want %v", c.name, reported, c.reported)
		}
		switch {
		case c.want && (got == nil || got.Spec != created.Spec):
			t.Errorf("%s: %s is %+v, want spec %+v", c.name, name, got, created.Spec)
		case there != nil && (got == nil || got.Spec != there.Spec):
			t.Errorf("%s: %s is %+v, want spec %+v left", c.name, name, got, there.Spec)
		case !c.want && there == nil && got != nil:
			t.Errorf("%s: %s created again", c.name, name)
		}
	}
}

// Each read and write of a round's RelayEpoch syncs lasts TAPI, not longer,
// while the API server does not answer it.
func TestRelayEpochSyncUnanswered(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	re := tn.res.objs[tn.recorded(t, tn.started(t, &alive))]
	for _, c := range []struct {
		name string
		get  runtime.Object // the answer to a read, if any
		sync func(context.Context) error
	}{
		{"status read", nil, tn.SyncEpochStatus},
		{"status write", re, tn.SyncEpochStatus},
		{"read", nil, tn.SyncRelayEpochs},
		{"create", &metav1.Status{Code: 404}, tn.SyncRelayEpochs},
	} {
		t.Run(c.name, func(t *testing.T) {
			answers := map[string]runtime.Object{}
			if c.get != nil {
				answers["GET"] = c.get
			}
			var err error
			if tn.RelayEpochs, err = kube.NewRelayEpochs(unanswered(t, answers)); err != nil {
				t.Fatal(err)
			}
			lastsTAPI(t, func(ctx context.Context) { _ = c.sync(ctx) })
		})
	}
}
