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

package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The ticks of 10 s read the dialogs once. The RelayEpochs whose relay may
// have calls get their own count, 0 included, and the time of the read.
func TestSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		re := api.epochs[0]
		re.Status.Kamailio = v1alpha1.RelayKamailioStatus{Registered: true, Token: "tok-1"}
		api.epochs = nil
		for _, c := range []struct {
			name, phase string
			set         int32
			edit        func(*v1alpha1.RelayKamailioStatus)
		}{
			{"registered", "Registrable", 7, func(*v1alpha1.RelayKamailioStatus) {}},
			{"draining", "Draining", 8, func(k *v1alpha1.RelayKamailioStatus) { k.Registered, k.Candidate = false, true }},
			{"idle", "Registrable", 9, func(k *v1alpha1.RelayKamailioStatus) { k.Dialogs = 4 }},
			{"unregistered", "Serving", 7, func(k *v1alpha1.RelayKamailioStatus) { k.Registered = false }},
			{"ended", "Ended", 7, func(*v1alpha1.RelayKamailioStatus) {}},
			{"quarantined", "Quarantined", 7, func(*v1alpha1.RelayKamailioStatus) {}},
		} {
			re.Name, re.Spec.SetID, re.Status.Node.Phase = c.name, c.set, c.phase
			api.epochs = append(api.epochs, re)
			c.edit(&api.epochs[len(api.epochs)-1].Status.Kamailio)
		}
		ctl.reply["dlg.list"] = []binrpc.Value{dialog(4, "dra", call(7)), dialog(2, "dra", call(7)), dialog(5, "dra", call(7)), dialog(4, "dra", call(8))}
		at := time.Now().UTC().Format(time.RFC3339Nano)
		for range 10 {
			if err := e.Snapshot(t.Context()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
		}
		if !slices.Equal(ctl.calls, []string{"dlg.list"}) || api.answers != 3 {
			t.Errorf("10 ticks made calls %q and %d writes, want one dlg.list and 3 writes", ctl.calls, api.answers)
		}
		for i, want := range []v1alpha1.RelayKamailioStatus{
			{Registered: true, Token: "tok-1", Dialogs: 2, SnapshotTime: at},
			{Candidate: true, Token: "tok-1", Dialogs: 1, SnapshotTime: at},
			{Registered: true, Token: "tok-1", SnapshotTime: at},
			{Token: "tok-1"}, {Registered: true, Token: "tok-1"}, {Registered: true, Token: "tok-1"},
		} {
			if got := api.epochs[i].Status.Kamailio; got != want {
				t.Errorf("%s: %+v, want %+v", api.epochs[i].Name, got, want)
			}
		}
		if err := e.Snapshot(t.Context()); err != nil || len(ctl.calls) != 2 {
			t.Errorf("the tick after 10 s: %v, calls %q; want a second dlg.list", err, ctl.calls)
		}
	})
}

// A failed read is the error of each tick until the next read, so that Run
// does not log it at each read. So is a failed write, but not a conflict with
// the node's.
func TestSnapshotError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		api.epochs[0].Status.Kamailio.Registered = true
		ctl.fail["dlg.list"] = &binrpc.Fault{Code: 500, Message: "no memory"}
		first := e.Snapshot(t.Context())
		time.Sleep(time.Second)
		if err := e.Snapshot(t.Context()); first == nil || err != first || len(ctl.calls) != 1 {
			t.Errorf("Snapshot = %v, then %v after calls %q; want the same error from one", first, err, ctl.calls)
		}
		delete(ctl.fail, "dlg.list")
		api.epochErr = apierrors.NewConflict(schema.GroupResource{Resource: "relayepochs"}, "re-1", nil)
		time.Sleep(snapshotEvery)
		if err := e.Snapshot(t.Context()); err != nil {
			t.Errorf("Snapshot with a conflict = %v, want nil", err)
		}
		api.epochErr = errors.New("etcdserver: request timed out")
		time.Sleep(snapshotEvery)
		if err := e.Snapshot(t.Context()); !errors.Is(err, api.epochErr) {
			t.Errorf("Snapshot = %v, want %v", err, api.epochErr)
		}
	})
}

// slowEpochs takes the time write for each write.
type slowEpochs struct {
	RelayEpochs
	write time.Duration
}

func (f slowEpochs) UpdateStatus(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	time.Sleep(f.write)
	return f.RelayEpochs.UpdateStatus(ctx, re)
}

// registered gives api n registered RelayEpochs, re-0 and on.
func registered(api *fakeAPI, n int) {
	re := api.epochs[0]
	re.Status.Kamailio.Registered = true
	api.epochs = nil
	for i := range n {
		re.Name = fmt.Sprint("re-", i)
		api.epochs = append(api.epochs, re)
	}
}

// With a slow API server a snapshot begins no write after snapshotWrites and
// says so, and the next ones write the RelayEpochs that it left out.
func TestSnapshotSlowWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _, api := applier(t)
		registered(api, 20)
		e.kube.RelayEpochs = slowEpochs{fakeEpochs{api}, 100 * time.Millisecond}
		for range 4 {
			begun := time.Now()
			if err := e.Snapshot(t.Context()); err == nil || time.Since(begun) > snapshotWrites {
				t.Errorf("Snapshot = %v after %v, want an error within %v", err, time.Since(begun), snapshotWrites)
			}
			time.Sleep(snapshotEvery)
		}
		for _, re := range api.epochs {
			if re.Status.Kamailio.SnapshotTime == "" {
				t.Errorf("%s was not counted in 4 snapshots", re.Name)
			}
		}
	})
}

// A RelayEpoch whose slow write always fails does not keep the others from
// their turn, and its error is returned although the snapshot stops there.
func TestSnapshotSlowError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _, api := applier(t)
		registered(api, 3)
		down := errors.New("etcdserver: request timed out")
		e.kube.RelayEpochs = slowEpochs{oneFails{fakeEpochs{api}, "re-0", down}, snapshotWrites}
		for i := range 4 {
			if err := e.Snapshot(t.Context()); errors.Is(err, down) != (i%3 == 0) {
				t.Errorf("snapshot %d = %v, want the error of re-0 in 0 and 3 only", i, err)
			}
			time.Sleep(snapshotEvery)
		}
		for _, re := range api.epochs[1:] {
			if re.Status.Kamailio.SnapshotTime == "" {
				t.Errorf("%s was not counted in 4 snapshots", re.Name)
			}
		}
	})
}
