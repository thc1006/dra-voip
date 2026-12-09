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

package reconcile

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestHeartbeatWritesWriteIDOnly(t *testing.T) {
	r, l, a := withAPI()
	before := a.latest().Status
	var sent ids.WriteID
	a.onUpdate = func(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
		w, err := ids.ParseWriteID(eo.Status.WriteID)
		if err != nil || !slices.Contains(l.record().writeIDs, w) {
			t.Errorf("writeID %q sent before it is stored", eo.Status.WriteID)
		}
		sent = w
		return nil
	}
	if err := r.heartbeat(t.Context()); err != nil {
		t.Fatal(err)
	}
	after := a.latest().Status
	after.WriteID = before.WriteID
	if !reflect.DeepEqual(after, before) || a.latest().Status.WriteID != sent.String() || sent == lastWrite {
		t.Errorf("status %+v after a heartbeat of %v, want %+v with a new writeID", a.latest().Status, sent, before)
	}
}

func TestHeartbeatConditions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeLedger, *fakeAPI)
		want  error
	}{
		{"API down", func(_ *fakeLedger, a *fakeAPI) { a.down = true }, ErrRetry},
		{"tightening not synced", func(l *fakeLedger, _ *fakeAPI) { l.rec.local = 6 }, ErrRetry},
		{"intent open", func(l *fakeLedger, _ *fakeAPI) { l.rec.intents = []Intent{{Kind: Grant}} }, ErrRetry},
		{"another writer", func(_ *fakeLedger, a *fakeAPI) {
			st := a.latest().Status
			st.WriteID = ids.WriteID{9}.String()
			a.put(st)
		}, ErrTable},
	} {
		r, l, a := withAPI()
		tc.setup(l, a)
		writes, taken := len(a.history), len(l.record().writeIDs)
		err := r.heartbeat(t.Context())
		writes, taken = len(a.history)-writes, len(l.record().writeIDs)-taken
		if !errors.Is(err, tc.want) || writes > 0 || taken > 0 {
			t.Errorf("%s: %v, %d writes and %d writeIDs taken; want %v and none", tc.name, err, writes, taken, tc.want)
		}
	}
}
