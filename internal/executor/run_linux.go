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
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/controller"
)

// tick is how often Run brings Kamailio to the wanted state.
const tick = time.Second

// Run answers, until ctx ends, the witness request of each record that
// comes on records with a nonce its witness lacks, and reconciles
// Kamailio every tick. A witness that is not written is logged; the
// record comes again at the watch's next resync.
func (e *Executor) Run(ctx context.Context, records <-chan controller.Ownership, log *slog.Logger) error {
	t := time.NewTicker(tick)
	defer t.Stop()
	var failed string // the errors of the last reconcile
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			// Logged once: a new record fails each tick the same way
			// until the leader fences it.
			switch err := e.reconcile(ctx); {
			case err == nil:
				failed = ""
			case err.Error() != failed:
				log.Warn("kamailio not reconciled", "err", err)
				failed = err.Error()
			}
		case o, ok := <-records:
			if !ok {
				return errors.New("the watch of EndpointOwnerships ended")
			}
			if o.RequestNonce == "" || o.RequestNonce == o.WitnessNonce {
				continue
			}
			if err := e.Witness(ctx, o.Name); err != nil {
				log.Warn("witness not written", "record", o.Name, "err", err)
			}
		}
	}
}

// reconcile recovers, fences and reopens Kamailio, applies each set whose
// status does not acknowledge its spec in this incarnation, and enables
// again the members that Kamailio disabled for a while. A step that fails
// stops none of the others.
func (e *Executor) reconcile(ctx context.Context) error {
	errs := []error{e.Recover(ctx), e.Fence(ctx), e.Reopen(ctx)}
	r, err := e.Load()
	l, lerr := e.kube.SetAuthorities.List(ctx, metav1.ListOptions{})
	errs = append(errs, err, lerr)
	if err == nil && lerr == nil {
		for _, sa := range l.Items {
			st := sa.Status
			if st.Term == sa.Spec.Term && st.Revision == sa.Spec.Revision && st.Incarnation == r.Incarnation && st.ReadBack == "Matched" {
				continue
			}
			errs = append(errs, e.Apply(ctx, sa.Spec.SetID))
		}
	}
	return errors.Join(append(errs, e.Reenable(ctx))...)
}
