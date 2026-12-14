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

package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// RelayDrains is what the controller uses of the RelayDrain API;
// *kube.RelayDrains is one.
type RelayDrains interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayDrainList, error)
	UpdateStatus(ctx context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error)
}

var _ RelayDrains = (*kube.RelayDrains)(nil)

// The conditions of a RelayDrain.
const condAccepted = "Accepted"

// Drainer carries out the RelayDrain requests for relays. It takes the
// relay's set out of the candidates, marked drained, so that no new call
// is sent to the relay, and reports in each request's conditions.
type Drainer struct {
	Requests RelayDrains
	Epochs   RelayEpochs
	Sets     SetAuthorities
	Log      *slog.Logger

	// The error of each request in the last pass, by name.
	failed map[string]string
}

// Run carries out the requests with term until ctx ends.
func (d *Drainer) Run(ctx context.Context, term int64) error {
	for {
		d.sync(ctx, term)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(registerPoll):
		}
	}
}

// sync takes each request for a relay one step further. It logs the
// error of a request once, and again only when it changes.
func (d *Drainer) sync(ctx context.Context, term int64) {
	l, err := d.Requests.List(ctx, metav1.ListOptions{})
	if err != nil {
		d.Log.Warn("RelayDrains not listed", "err", err)
		return
	}
	epochs, err := d.Epochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		d.Log.Warn("RelayEpochs not listed", "err", err)
		return
	}
	failed := map[string]string{}
	for _, rd := range l.Items {
		if rd.Spec.Target.Node != "" {
			continue
		}
		conds := slices.Clone(rd.Status.Conditions)
		set := func(typ string, status metav1.ConditionStatus, reason, format string, args ...any) bool {
			return meta.SetStatusCondition(&conds, metav1.Condition{Type: typ, Status: status, Reason: reason,
				Message: fmt.Sprintf(format, args...), ObservedGeneration: rd.Generation})
		}
		changed, err := d.step(ctx, term, &rd, epochs.Items, set)
		if changed {
			rd.Status.Conditions = conds
			_, uerr := d.Requests.UpdateStatus(ctx, &rd)
			err = errors.Join(err, uerr)
		}
		if err == nil {
			continue
		}
		failed[rd.Name] = err.Error()
		if d.failed[rd.Name] != err.Error() {
			d.Log.Warn("drain not carried out", "relayDrain", rd.Name, "err", err)
		}
	}
	d.failed = failed
}

// conditionFunc sets a condition and reports whether it changed.
type conditionFunc func(typ string, status metav1.ConditionStatus, reason, format string, args ...any) bool

// step takes the drain that rd asks for one step further, records with
// set what it found and reports whether a condition changed.
func (d *Drainer) step(ctx context.Context, term int64, rd *v1alpha1.RelayDrain, epochs []v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	relay := rd.Spec.Target.Relay
	i := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool { return re.Spec.PodUID == relay.UID })
	if i < 0 {
		return false, fmt.Errorf("no RelayEpoch of Pod %s/%s, UID %s", relay.Namespace, relay.Name, relay.UID)
	}
	re := &epochs[i]
	changed := set(condAccepted, metav1.ConditionTrue, "RelayEpochFound", "RelayEpoch %s of set %d", re.Name, re.Spec.SetID)
	return changed, d.drainEpoch(ctx, term, re)
}

// drainEpoch writes the set of re as no candidate and drained, with
// term.
func (d *Drainer) drainEpoch(ctx context.Context, term int64, re *v1alpha1.RelayEpoch) error {
	sa, err := d.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if err != nil {
		return err
	}
	switch s := sa.Spec; {
	// Only a registered set can be a candidate. The Registrar registers
	// a Registrable epoch, so until then the drain waits.
	case s.ClaimUID != re.Spec.ClaimUID || s.Epoch != re.Spec.Epoch:
		return nil
	// The executor refuses the term of a deposed leader.
	case s.Candidate || !s.Drained || s.Term != term:
		sa.Spec.Candidate, sa.Spec.Drained, sa.Spec.Term = false, true, term
		sa.Spec.Revision++
		_, err = d.Sets.Update(ctx, sa)
	}
	return err
}
