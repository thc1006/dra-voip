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
	"strconv"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeAPI is one EndpointOwnership on an API server. Every version of it
// stays in history, for Watch. A controller that is set answers each new
// witness request after the write that made it.
type fakeAPI struct {
	mu       sync.Mutex
	history  []*v1alpha1.EndpointOwnership
	watchers []chan *v1alpha1.EndpointOwnership
	date     time.Time // of every response
	// controller is the source of the witnesses it writes; "" writes none.
	// A kamailio controller closes every set of the request.
	controller string
	readTime   time.Time
	counts     []v1alpha1.WitnessCount
	// unattributed is the dialogs the witnesses cannot attribute.
	unattributed int64
	// replace is how many witness requests a restore replaces unanswered.
	replace int
	// replaceAnswered replaces each witness request after its answer.
	replaceAnswered bool
	// noToken leaves out the token of a kamailio witness.
	noToken bool
	// onUpdate sees each status write first; an error fails it.
	onUpdate func(ctx context.Context, eo *v1alpha1.EndpointOwnership) error
	requests int // witness requests written
	// afterGet runs after each Get has read the record.
	afterGet func()
	// loseReply makes a status write take effect and fail all the same.
	loseReply func(eo *v1alpha1.EndpointOwnership) bool
	// down fails every read and write, as an API server out of reach.
	down bool
}

func newFakeAPI(eo *v1alpha1.EndpointOwnership) *fakeAPI {
	return &fakeAPI{history: []*v1alpha1.EndpointOwnership{eo.DeepCopy()}, controller: v1alpha1.WitnessSourceNone}
}

func (a *fakeAPI) latest() *v1alpha1.EndpointOwnership { return a.history[len(a.history)-1] }

func (a *fakeAPI) Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, time.Time, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	eo, err := a.latest().DeepCopy(), ctx.Err()
	if a.down {
		return nil, time.Time{}, errors.New("connection refused")
	}
	if a.afterGet != nil {
		a.afterGet()
	}
	return eo, a.date, err
}

func (a *fakeAPI) UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership, rv string) (*v1alpha1.EndpointOwnership, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.down {
		return nil, errors.New("connection refused")
	}
	if rv != a.latest().ResourceVersion {
		return nil, apierrors.NewConflict(schema.GroupResource{Resource: "endpointownerships"}, eo.Name, nil)
	}
	if a.onUpdate != nil {
		if err := a.onUpdate(ctx, eo); err != nil {
			return nil, err
		}
	}
	req := eo.Status.WitnessRequest.Nonce
	newRequest := req != a.latest().Status.WitnessRequest.Nonce
	a.put(eo.Status)
	if a.loseReply != nil && a.loseReply(eo) {
		return nil, errors.New("connection reset")
	}
	out := a.latest().DeepCopy()
	if !newRequest {
		return out, nil
	}
	a.requests++
	st := out.Status
	switch {
	case a.replace > 0:
		a.replace--
		st.WitnessRequest.Nonce = "0123456789abcdef0123456789abcdef"
		a.put(st)
	case a.controller != "":
		st.Witness = v1alpha1.Witness{Nonce: req, Source: a.controller, ReadTime: a.readTime.Format(time.RFC3339Nano),
			Counts: a.counts, Unattributed: a.unattributed}
		if a.controller == v1alpha1.WitnessSourceKamailio && !a.noToken {
			st.Witness.KamailioToken = "kt"
		}
		if a.controller == v1alpha1.WitnessSourceKamailio {
			st.Witness.ClosedSetIDs = st.WitnessRequest.SetIDs
		}
		a.put(st)
		if a.replaceAnswered {
			st.WitnessRequest.Nonce = "0123456789abcdef0123456789abcdef"
			a.put(st)
		}
	}
	return out, nil
}

// put adds a version with status st and sends it to the watchers.
func (a *fakeAPI) put(st v1alpha1.EndpointOwnershipStatus) {
	eo := a.latest().DeepCopy()
	eo.Status = *st.DeepCopy()
	eo.ResourceVersion = strconv.Itoa(len(a.history) + 40)
	a.history = append(a.history, eo)
	for _, w := range a.watchers {
		w <- eo.DeepCopy()
	}
}

func (a *fakeAPI) Watch(ctx context.Context, name, rv string) (<-chan *v1alpha1.EndpointOwnership, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := make(chan *v1alpha1.EndpointOwnership, 64)
	after := false
	for _, eo := range a.history {
		if after {
			w <- eo.DeepCopy()
		}
		after = after || eo.ResourceVersion == rv
	}
	a.watchers = append(a.watchers, w)
	return w, nil
}
