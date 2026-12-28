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
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Mark marks, once after the executor's start, the RelayEpoch of each
// relay of sets or of the record that is registrable, drains or has ended
// and is not registered, unless the record shows that it was never a
// candidate. While the ControlTerm is behind the record, or without whole,
// which says that sets has every SetAuthority, it marks the relays of the
// record alone and is not done.
func (e *Executor) Mark(ctx context.Context, sets []v1alpha1.SetAuthority, whole bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	// The first steps report a record that does not load or is lost.
	r, err := e.load()
	if e.marked || err != nil || r.Lost {
		return nil
	}
	if whole = whole && !r.TermBehind; !whole {
		sets = nil
	}
	l, err := e.kube.RelayEpochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var errs []error
	for _, re := range l.Items {
		// A set can be a candidate from Registrable on. A Quarantined
		// block stays so.
		if k := re.Status.Kamailio; k.Registered || k.Candidate || !slices.Contains([]string{"Registrable", "Draining", "DrainComplete", "Ended"}, re.Status.Node.Phase) {
			continue
		}
		id, relay := re.Spec.SetID, relayOf(v1alpha1.SetAuthoritySpec{ClaimUID: re.Spec.ClaimUID, Epoch: re.Spec.Epoch})
		// The SetAuthority of a relay in the record may be gone.
		recorded := r.Past[id] == relay || relayOf(applied(r, id)) == relay && !r.Sets[id].Unregistered
		if !recorded && !slices.ContainsFunc(sets, func(sa v1alpha1.SetAuthority) bool {
			return sa.Spec.SetID == id && relayOf(sa.Spec) == relay && !neverCandidate(&sa, r)
		}) {
			continue
		}
		re.Status.Kamailio.Candidate = true
		if _, err := e.kube.RelayEpochs.UpdateStatus(ctx, &re); err != nil {
			errs = append(errs, fmt.Errorf("mark of RelayEpoch %s: %w", re.Name, err))
		}
	}
	e.marked = whole && len(errs) == 0
	return errors.Join(errs...)
}

// Register registers the RelayEpoch of each of sets whose tuple Kamailio
// holds and never had as a candidate. Without such a set it reads nothing
// but the record.
func (e *Executor) Register(ctx context.Context, sets []v1alpha1.SetAuthority) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	// The first steps report a record that does not load or is lost.
	r, err := e.load()
	if err != nil || r.Lost || r.TermBehind {
		return nil
	}
	var ids []int32
	created := map[int32]metav1.Time{}
	for _, sa := range sets {
		// At a later revision the set may have been a candidate on another
		// node. Of another UID, sa is not the one that the record is of.
		if a := r.Sets[sa.Spec.SetID]; a.UID == sa.UID && a.Unregistered && !a.Pending && sa.Status.Revision <= a.Revision {
			ids = append(ids, sa.Spec.SetID)
			created[sa.Spec.SetID] = sa.CreationTimestamp
		}
	}
	if len(ids) == 0 {
		return nil
	}
	l, err := e.kube.RelayEpochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		a := r.Sets[id]
		var s v1alpha1.SetAuthoritySpec
		if err := json.Unmarshal([]byte(a.Content), &s); err != nil {
			errs = append(errs, err)
			continue
		}
		// Those of other nodes too: registrable leaves them out.
		epochs := slices.DeleteFunc(slices.Clone(l.Items), func(re v1alpha1.RelayEpoch) bool {
			return re.Spec.SetID != id || re.Spec.ClaimUID != s.ClaimUID || re.Spec.Epoch != s.Epoch
		})
		registered := func(re v1alpha1.RelayEpoch) bool { return re.Status.Kamailio.Registered }
		if !slices.ContainsFunc(epochs, registered) {
			// One that is gone may come back: its node creates it again.
			if !slices.ContainsFunc(epochs, func(re v1alpha1.RelayEpoch) bool {
				return re.Status.Node.Phase == "Registrable" && re.Status.Node.EvidenceRequest == ""
			}) {
				continue
			}
			re, err := e.registrable(ctx, s)
			if err == nil {
				err = e.register(ctx, r.Incarnation, re, s, created[id])
			}
			// After a conflict with the node's write the next tick registers.
			if apierrors.IsConflict(err) {
				continue
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("registration of set %d: %w", id, err))
				continue
			}
		}
		a.Unregistered = false
		r.Sets[id] = a
		errs = append(errs, e.save(r))
	}
	return errors.Join(errs...)
}

// register writes to re, the RelayEpoch of s, that it is registered under
// incarnation inc of Kamailio, once Kamailio has the evidence keys of s
// and still is inc: the node asks for evidence from then on, and only a
// Kamailio with the keys can answer. A registered re stays as it is, and so
// does one that is not newer than its SetAuthority, created at set.
func (e *Executor) register(ctx context.Context, inc string, re *v1alpha1.RelayEpoch, s v1alpha1.SetAuthoritySpec, set metav1.Time) error {
	if re.Status.Kamailio.Registered || !set.Before(&re.CreationTimestamp) {
		return nil
	}
	if err := e.addEvidence(ctx, s); err != nil {
		return err
	}
	now, err := e.incarnation(ctx)
	if err != nil {
		return err
	}
	if now != inc {
		return fmt.Errorf("kamailio restarted: its token is %q, not %q", now, inc)
	}
	re.Status.Kamailio.Registered, re.Status.Kamailio.Token = true, inc
	_, err = e.kube.RelayEpochs.UpdateStatus(ctx, re)
	return err
}
