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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

var errAway = errors.New("connection refused")

// failingAPI fails the call that comes after left others. A watch that
// fails ends at once if ends is set.
type failingAPI struct {
	*fakeAPI
	left   int
	failed bool
	ends   bool
}

func (a *failingAPI) next() error {
	a.left--
	if a.left != -1 {
		return nil
	}
	a.failed = true
	return errAway
}

func (a *failingAPI) Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, time.Time, error) {
	if err := a.next(); err != nil {
		return nil, time.Time{}, err
	}
	return a.fakeAPI.Get(ctx, name)
}

func (a *failingAPI) UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership, rv string) (*v1alpha1.EndpointOwnership, error) {
	if err := a.next(); err != nil {
		return nil, err
	}
	return a.fakeAPI.UpdateStatus(ctx, eo, rv)
}

func (a *failingAPI) Watch(ctx context.Context, name, rv string) (<-chan *v1alpha1.EndpointOwnership, error) {
	if err := a.next(); err != nil {
		ch := make(chan *v1alpha1.EndpointOwnership)
		close(ch)
		if a.ends {
			return ch, nil
		}
		return nil, err
	}
	return a.fakeAPI.Watch(ctx, name, rv)
}

// Each call to the API server fails in turn. The step asks for a retry,
// and the same step without the failure then ends the work. Only a CAS
// that went out, or its retry, leaves the intent open.
func TestEachAPICallFails(t *testing.T) {
	for name, step := range map[string]struct {
		prepare func(*testing.T, *Reconciler, *fakeAPI)
		run     func(context.Context, *Reconciler, *fakeLedger) error
		gen     int64
	}{
		"relax": {nil, func(ctx context.Context, r *Reconciler, l *fakeLedger) error {
			if in := l.record().intents; len(in) > 0 && !in[len(in)-1].Abandoned {
				_, err := r.RetryCAS(ctx, in[len(in)-1].TxnID)
				return err
			}
			_, err := r.Relax(ctx, Grant, Body{Block: "b"}, nil)
			return err
		}, 6},
		"retry": {func(t *testing.T, r *Reconciler, a *fakeAPI) {
			a.loseReply = isCAS
			if _, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil); !errors.Is(err, ErrUnknown) {
				t.Fatal(err)
			}
			a.loseReply = nil
		}, func(ctx context.Context, r *Reconciler, l *fakeLedger) error {
			_, err := r.RetryCAS(ctx, l.record().intents[0].TxnID)
			return err
		}, 6},
		"sync": {func(t *testing.T, r *Reconciler, _ *fakeAPI) {
			if err := r.Ledger.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
				t.Fatal(err)
			}
		}, func(ctx context.Context, r *Reconciler, _ *fakeLedger) error { return r.SyncTightenings(ctx) }, 6},
		"heartbeat": {nil, func(ctx context.Context, r *Reconciler, _ *fakeLedger) error { return r.heartbeat(ctx) }, 5},
	} {
		for _, ends := range []bool{false, true} {
			for n := 0; ; n++ {
				r, l, fa := withAPI()
				if step.prepare != nil {
					step.prepare(t, r, fa)
				}
				a := &failingAPI{fakeAPI: fa, left: n, ends: ends}
				r.External = a
				err := step.run(t.Context(), r, l)
				if !a.failed {
					if n == 0 || err != nil {
						t.Errorf("%s: no failure at call %d: %v", name, n, err)
					}
					break
				}
				if !errors.Is(err, ErrRetry) {
					t.Errorf("%s: call %d failed: %v, want ErrRetry", name, n, err)
				}
				want := step.gen
				for _, in := range l.record().intents {
					// An abandoned intent has used its generation.
					if in.Abandoned {
						want++
					}
					if in.Abandoned == errors.Is(err, ErrUnknown) {
						t.Errorf("%s: call %d: intent %+v, %v", name, n, in, err)
					}
				}
				if err := step.run(t.Context(), r, l); err != nil || fa.latest().Status.Generation != want {
					t.Errorf("%s again after call %d: %v, generation %d, want %d", name, n, err, fa.latest().Status.Generation, want)
				}
			}
		}
	}
}
