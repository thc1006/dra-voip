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
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// tick is how often Run brings Kamailio to the wanted state, and
// relog how often it logs a reconcile failure that lasts.
const (
	tick  = time.Second
	relog = time.Minute
)

// witnessWait is how long a node waits for a witness, and witnessRetry
// when Run tries one that was not written again.
const (
	witnessWait  = 3 * time.Second
	witnessRetry = witnessWait / 3
)

// Run answers, until ctx ends, the witness request of each record that
// comes on records with a nonce its witness lacks, and reconciles
// Kamailio every tick. A witness that is not written is logged and tried
// again while the node still waits for it, unless it was refused.
func (e *Executor) Run(ctx context.Context, records <-chan controller.Ownership, log *slog.Logger) error {
	t := time.NewTicker(tick)
	defer t.Stop()
	var failed string    // the errors of the last reconcile
	var logged time.Time // when they were last logged
	var unlogged int     // the ticks that failed since
	// The witnesses to try again, with the time of their first failure.
	unwritten := map[string]time.Time{}
	var retry <-chan time.Time
	witness := func(name string, since time.Time) {
		err := e.Witness(ctx, name)
		if err == nil {
			return
		}
		since = cmp.Or(since, time.Now())
		if _, refused := errors.AsType[*refusal](err); refused || time.Since(since)+witnessRetry >= witnessWait {
			log.Warn("witness not written", "record", name, "err", err)
			return
		}
		log.Info("witness not written, trying again", "record", name, "err", err)
		unwritten[name] = since
		if retry == nil {
			retry = time.After(witnessRetry)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			// Logged when it changes, and then once a minute: a new
			// record fails each tick the same way until the leader
			// fences it.
			switch err := e.reconcile(ctx); {
			case err == nil:
				failed = ""
			case err.Error() != failed:
				log.Warn("kamailio not reconciled", "err", err)
				failed, logged, unlogged = err.Error(), time.Now(), 0
			case time.Since(logged) >= relog:
				log.Warn("kamailio still not reconciled", "err", err, "ticks", unlogged+1)
				logged, unlogged = time.Now(), 0
			default:
				unlogged++
			}
		case <-retry:
			retry = nil
			again := unwritten
			unwritten = map[string]time.Time{}
			for name, since := range again {
				witness(name, since)
			}
		case o, ok := <-records:
			if !ok {
				return errors.New("the watch of EndpointOwnerships ended")
			}
			delete(unwritten, o.Name)
			if o.RequestNonce == "" || o.RequestNonce == o.WitnessNonce {
				continue
			}
			witness(o.Name, time.Time{})
		}
	}
}

// reconcile runs the steps, then says Unknown on the ControlTerm while
// Kamailio's incarnation cannot be read, reloads a changed UA list and reads
// the re-INVITE failures.
func (e *Executor) reconcile(ctx context.Context) error {
	return errors.Join(e.steps(ctx), e.markUnknown(ctx), e.ReloadUAs(ctx), e.countReinvites(ctx))
}

// steps mark the RelayEpochs of the record's relays, recover, fence and
// reopen Kamailio, apply each set whose status does not acknowledge its spec
// in this incarnation, or whose SetAuthority has another UID or an older
// revision than the record, write the set database's rows, remove the
// members that no SetAuthority names, enable again the members that Kamailio
// disabled for a while, disable those of sets that are not available, carry
// the ends of calls on, mark and register the RelayEpochs, answer the
// nodes' evidence requests, ping the relays, and count their dialogs. A step
// that fails stops none of the others, but without the whole list of
// SetAuthorities only the first four and the evidence step run. The steps
// skip the sets Apply can only refuse: all while the record is lost or
// behind, and before the first fence those of more than the inventory's
// fields.
func (e *Executor) steps(ctx context.Context) error {
	// Recover and Apply may take a relay's place in Past.
	errs := []error{e.Mark(ctx, nil, false), e.Recover(ctx), e.Fence(ctx), e.Reopen(ctx)}
	r, err := e.Load()
	l, lerr := e.allSets(ctx)
	errs = append(errs, err, lerr)
	if lerr != nil {
		return errors.Join(append(errs, e.Evidence(ctx))...)
	}
	// The sets to disable come first: an enable may wait for a relay.
	slices.SortStableFunc(l.Items, func(a, b v1alpha1.SetAuthority) int {
		return cmp.Compare(serves(a.Spec), serves(b.Spec))
	})
	if err == nil {
		for _, sa := range l.Items {
			st := sa.Status
			a, ok := r.Sets[sa.Spec.SetID]
			switch {
			case (!ok || a.UID == sa.UID) && a.Revision <= sa.Spec.Revision && st.Term == sa.Spec.Term && st.Revision == sa.Spec.Revision && st.Incarnation == r.Incarnation && st.ReadBack == "Matched":
			case r.Lost || r.TermBehind, r.Term == 0 && !inventory(sa.Spec):
			default:
				errs = append(errs, e.Apply(ctx, sa.Spec.SetID))
			}
		}
	}
	return errors.Join(append(errs, e.Reenable(ctx, l.Items), e.EndCalls(ctx), e.Mark(ctx, l.Items, true), e.Register(ctx, l.Items), e.Evidence(ctx), e.Ping(ctx), e.Snapshot(ctx))...)
}

// serves is 1 for a set that s makes available, and 0 for any other.
func serves(s v1alpha1.SetAuthoritySpec) int {
	if s.Available && !s.Disabled {
		return 1
	}
	return 0
}

// allSets lists the SetAuthorities, or fails when they are not all in the
// list.
func (e *Executor) allSets(ctx context.Context) (*v1alpha1.SetAuthorityList, error) {
	l, err := e.kube.SetAuthorities.List(ctx, metav1.ListOptions{})
	if err == nil && l.Continue != "" {
		err = errors.New("the list of SetAuthorities has more pages")
	}
	return l, err
}
