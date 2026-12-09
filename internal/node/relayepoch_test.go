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
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeRelayEpochs keeps RelayEpochs by name. onCreate runs first and may
// fail the Create.
type fakeRelayEpochs struct {
	mu       sync.Mutex
	objs     map[string]*v1alpha1.RelayEpoch
	onCreate func() error
	lists    int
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if re := f.objs[name]; re != nil {
		return re.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, name)
}

func (f *fakeRelayEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	l := &v1alpha1.RelayEpochList{}
	for _, re := range f.objs {
		l.Items = append(l.Items, *re.DeepCopy())
	}
	return l, nil
}

func (f *fakeRelayEpochs) Delete(_ context.Context, name string, _ metav1.DeleteOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.objs[name] == nil {
		return apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, name)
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
		if err := tn.relayEpoch(context.Background(), epoch); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		want := map[string]string{"short": short, "long": long}[c.want]
		if got := tn.recorded(t, epoch); got != want || len(tn.res.objs) != c.objects {
			t.Errorf("%s: recorded %q with %d objects, want %q with %d", c.name, got, len(tn.res.objs), want, c.objects)
		}
	}
}
