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
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// RelayDrains is what the controller uses of the RelayDrain API;
// *kube.RelayDrains is one.
type RelayDrains interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayDrainList, error)
	UpdateStatus(ctx context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error)
}

// EpochDrains writes the spec.drain of a RelayEpoch; *kube.EpochDrains is
// one.
type EpochDrains interface {
	Patch(ctx context.Context, re *v1alpha1.RelayEpoch, d v1alpha1.Drain) (*v1alpha1.RelayEpoch, error)
}

var (
	_ RelayDrains = (*kube.RelayDrains)(nil)
	_ EpochDrains = (*kube.EpochDrains)(nil)
)

// The call limit of g2.cfg, which counts from the ACK, and what a drain
// needs besides: ringing 180 s, the wait for the ACK 32, the BYE's
// transaction 32, RTPengine's delete delay 30 and 60 to spare.
const (
	CallLimit   = 4 * time.Hour
	drainMargin = 334 * time.Second
)

// The conditions of a RelayDrain.
const (
	condAccepted         = "Accepted"
	condCandidateRemoved = "CandidateRemoved"
	condDraining         = "Draining"
	condCompleted        = "Completed"
	condRefused          = "Refused"
	condNotCordoned      = "NodeNotCordoned"
	condCallsEnded       = "CallsEnded"
	condDeadlineReached  = "DeadlineReached"
)

// Drainer carries out the RelayDrain requests for relays in Namespaces
// and for nodes, and refuses the others. It drains the relay of a retired
// block without a request. It takes the relay's set out of
// the candidates, marked drained, waits until the executor applied that,
// and only then writes the RelayEpoch's spec.drain, so that no new call
// is sent to a draining relay. For a relay of a block its node does not
// own it changes no set, and waits until the executor applied that the
// set is no candidate for it. A forced drain waits only until the set is
// no candidate, not for the executor. It reports in each request's
// conditions.
// Deleting a request does not cancel a drain that began.
type Drainer struct {
	Requests   RelayDrains
	Owners     Ownerships
	Epochs     RelayEpochs
	Sets       SetAuthorities
	Drains     EpochDrains
	Pods       typedcorev1.PodsGetter
	Nodes      typedcorev1.NodesGetter
	Namespaces []string
	// CallLimit is how long Kamailio lets a call last. A drain's deadline
	// is drainMargin longer.
	CallLimit time.Duration
	Log       *slog.Logger
	// Note records a Normal Event about the controller's Pod.
	Note func(ctx context.Context, reason, message string) error
	// WarnEpoch records a Warning Event about a RelayEpoch.
	WarnEpoch func(ctx context.Context, re *v1alpha1.RelayEpoch, reason, message string) error

	// The error of each request and RelayEpoch in the last pass.
	failed map[string]string
	// The Pods of ended epochs that are deleted or gone.
	cleared map[nodePod]bool
	// The EndpointOwnerships and RelayEpochs of this pass.
	records []v1alpha1.EndpointOwnership
	epochs  []v1alpha1.RelayEpoch
	// When this process wrote the spec.drain of each RelayEpoch, by name.
	asked map[string]time.Time
	// The RelayEpochs, by name, seen past their drain deadline.
	late map[string]bool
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

// sync takes each open request one step further, also one completed while
// its calls were being ended, and each drain that has no request: one that
// began, or that of a retired block's relay.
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
	d.observeDrains(epochs.Items)
	maps.DeleteFunc(d.late, func(name string, _ bool) bool {
		return !slices.ContainsFunc(epochs.Items, func(re v1alpha1.RelayEpoch) bool { return re.Name == name })
	})
	// Read after the epochs: a node writes its record before it creates a
	// RelayEpoch.
	records, err := d.Owners.List(ctx, metav1.ListOptions{})
	if err != nil {
		d.Log.Warn("EndpointOwnerships not listed", "err", err)
		return
	}
	d.records, d.epochs = records.Items, epochs.Items
	failed := map[string]string{}
	// The relay Pods and the nodes that an open request names.
	named, nodes := map[nodePod]bool{}, map[string]bool{}
	for _, rd := range l.Items {
		completed := meta.FindStatusCondition(rd.Status.Conditions, condCompleted) != nil
		ending := meta.IsStatusConditionPresentAndEqual(rd.Status.Conditions, condCallsEnded, metav1.ConditionUnknown)
		if completed && !ending || meta.IsStatusConditionTrue(rd.Status.Conditions, condRefused) {
			continue
		}
		step := d.step
		if node := rd.Spec.Target.Node; node != "" {
			nodes[node], step = true, d.stepNode
		}
		if completed {
			step = d.lastReport
		}
		conds := slices.Clone(rd.Status.Conditions)
		set := func(typ string, status metav1.ConditionStatus, reason, format string, args ...any) bool {
			return meta.SetStatusCondition(&conds, metav1.Condition{Type: typ, Status: status, Reason: reason,
				Message: fmt.Sprintf(format, args...), ObservedGeneration: rd.Generation})
		}
		changed, err := step(ctx, term, &rd, epochs.Items, set)
		if !completed {
			named[nodePod{rd.Status.RelayNode, rd.Spec.Target.Relay.UID}] = true
		}
		if changed {
			rd.Status.Conditions = conds
			got, uerr := d.Requests.UpdateStatus(ctx, &rd)
			if uerr == nil && got.Status.RelayNode != rd.Status.RelayNode {
				uerr = errors.New("status.relayNode was not kept: apply the CRDs of this release")
			}
			err = errors.Join(err, uerr)
		}
		d.note(failed, "relayDrain", rd.Name, err)
	}
	sets, err := d.Sets.List(ctx, metav1.ListOptions{})
	if err != nil {
		d.Log.Warn("SetAuthorities not listed", "err", err)
		sets = &v1alpha1.SetAuthorityList{}
	}
	for i := range epochs.Items {
		re := &epochs.Items[i]
		// Without a request, a drain shows in spec.drain or in a set
		// marked drained for the epoch.
		if named[nodePod{re.Spec.Node, re.Spec.PodUID}] || nodes[re.Spec.Node] || !retired(d.records, re) && !slices.ContainsFunc(sets.Items, func(sa v1alpha1.SetAuthority) bool {
			return (sa.Spec.Drained || sa.Spec.Candidate && re.Spec.Drain.Requested) && d.setOf(&sa, re)
		}) {
			continue
		}
		_, err := d.drainEpoch(ctx, term, nil, re, noCondition)
		d.note(failed, "relayEpoch", re.Name, err)
	}
	d.note(failed, "relayPods", "ended", d.deleteEnded(ctx, epochs.Items))
	d.failed = failed
}

// nodePod is a Pod's node and UID.
type nodePod struct{ node, uid string }

// deleteEnded deletes the relay Pods whose epochs ended as planned, each
// only on its epoch's node. After any other end the Pod stays, with its
// log and exit status.
func (d *Drainer) deleteEnded(ctx context.Context, epochs []v1alpha1.RelayEpoch) error {
	ended := map[nodePod]bool{}
	for _, re := range epochs {
		k := nodePod{re.Spec.Node, re.Spec.PodUID}
		if n := re.Status.Node; n.Phase == "Ended" && n.EndReason == "PlannedEnd" && !d.cleared[k] {
			ended[k] = true
		}
	}
	if len(ended) == 0 {
		return nil
	}
	var errs []error
	unread := false
	for _, ns := range d.Namespaces {
		l, err := d.Pods.Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			unread = true
			errs = append(errs, fmt.Errorf("relay Pods in %s: %w", ns, err))
			continue
		}
		for _, p := range l.Items {
			k := nodePod{p.Spec.NodeName, string(p.UID)}
			if !ended[k] || p.DeletionTimestamp != nil {
				continue
			}
			err := d.Pods.Pods(ns).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(p.UID))})
			if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
				continue
			}
			if err != nil {
				// The next pass tries it again.
				delete(ended, k)
				errs = append(errs, fmt.Errorf("relay Pod %s/%s: %w", ns, p.Name, err))
				continue
			}
			d.Log.Info("relay Pod of an ended epoch deleted", "namespace", ns, "pod", p.Name, "uid", p.UID)
		}
	}
	// A Pod may be in a namespace that was not read.
	if unread {
		return errors.Join(errs...)
	}
	if d.cleared == nil {
		d.cleared = map[nodePod]bool{}
	}
	maps.Copy(d.cleared, ended)
	return errors.Join(errs...)
}

// observeDrains observes the drain time of each RelayEpoch in asked that
// ended, and forgets it and one that was quarantined or is gone.
func (d *Drainer) observeDrains(epochs []v1alpha1.RelayEpoch) {
	for name, asked := range d.asked {
		i := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool { return re.Name == name })
		switch {
		case i >= 0 && epochs[i].Status.Node.Phase == "Ended":
			metrics.DrainSeconds.Observe(time.Since(asked).Seconds())
		case i >= 0 && epochs[i].Status.Node.Phase != "Quarantined":
			continue
		}
		delete(d.asked, name)
	}
}

// note logs the error of the named object once, and again only when it
// changes.
func (d *Drainer) note(failed map[string]string, kind, name string, err error) {
	if err == nil {
		return
	}
	failed[kind+"/"+name] = err.Error()
	if d.failed[kind+"/"+name] != err.Error() {
		d.Log.Warn("drain not carried out", kind, name, "err", err)
	}
}

// conditionFunc sets a condition and reports whether it changed.
type conditionFunc func(typ string, status metav1.ConditionStatus, reason, format string, args ...any) bool

// noCondition is the conditionFunc of a relay that reports in no request.
func noCondition(string, metav1.ConditionStatus, string, string, ...any) bool { return false }

// step takes the drain that rd asks for one step further, records with
// set what it found and reports whether a condition changed.
func (d *Drainer) step(ctx context.Context, term int64, rd *v1alpha1.RelayDrain, epochs []v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	relay := rd.Spec.Target.Relay
	if !slices.Contains(d.Namespaces, relay.Namespace) {
		return set(condRefused, metav1.ConditionTrue, "NotManaged", "namespace %s is not managed by dra-voip", relay.Namespace), nil
	}
	node, found, err := d.relayNode(ctx, rd)
	if err != nil {
		return false, err
	}
	// Only the epoch of the Pod's own node is the relay's.
	i := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool { return re.Spec.Node == node && re.Spec.PodUID == relay.UID })
	accepted := meta.IsStatusConditionTrue(rd.Status.Conditions, condAccepted)
	switch {
	case !found && accepted:
		return set(condCompleted, metav1.ConditionUnknown, "RelayNodeUnknown", "Pod %s/%s is gone and its node was not recorded: "+
			"check the calls on the node it ran on, then ask to drain that node, which drains every relay on it", relay.Namespace, relay.Name), nil
	case !found:
		return set(condRefused, metav1.ConditionTrue, "TargetGone", "no Pod %s/%s of UID %s", relay.Namespace, relay.Name, relay.UID), nil
	case i < 0 && accepted:
		// How the relay ended went with its RelayEpoch.
		return set(condCompleted, metav1.ConditionUnknown, "RelayEpochGone", "the RelayEpoch of the relay was deleted before its end was seen"), nil
	case i < 0:
		return set(condAccepted, metav1.ConditionFalse, "NoRelayEpoch", "Pod %s/%s has no RelayEpoch on its node yet", relay.Namespace, relay.Name), nil
	}
	re := &epochs[i]
	changed := set(condAccepted, metav1.ConditionTrue, "RelayEpochFound", "RelayEpoch %s of set %d", re.Name, re.Spec.SetID)
	if node != rd.Status.RelayNode {
		rd.Status.RelayNode, changed = node, true
	}
	if !over(re) {
		err = d.recordAsk(ctx, rd, []*v1alpha1.RelayEpoch{re})
	}
	c, derr := d.drainEpoch(ctx, term, rd, re, set)
	return c || changed, errors.Join(err, derr)
}

// over reports whether the relay of re has ended.
func over(re *v1alpha1.RelayEpoch) bool {
	return re.Status.Node.Phase == "Ended" || re.Status.Node.Phase == "Quarantined"
}

// recordAsk records in rd's status that each increase of rd's endCalls,
// and the force of a node's request, is meant for relays, and for none
// that starts later, before it goes to a set or a RelayEpoch.
func (d *Drainer) recordAsk(ctx context.Context, rd *v1alpha1.RelayDrain, relays []*v1alpha1.RelayEpoch) error {
	more := rd.Spec.EndCalls > rd.Status.EndCalls
	force := rd.Spec.Force && !rd.Status.Force && rd.Spec.Target.Node != ""
	if !more && !force {
		return nil
	}
	next := rd.DeepCopy()
	st := &next.Status
	st.EndCalls, st.Force = rd.Spec.EndCalls, st.Force || force
	if more {
		// Those that ended have no part in this end of calls.
		st.Relays = slices.DeleteFunc(st.Relays, func(r v1alpha1.AskedRelay) bool {
			return !slices.ContainsFunc(relays, func(re *v1alpha1.RelayEpoch) bool { return re.Name == r.RelayEpoch })
		})
	}
	for _, re := range relays {
		i := slices.IndexFunc(st.Relays, func(r v1alpha1.AskedRelay) bool { return r.RelayEpoch == re.Name })
		if i < 0 {
			i = len(st.Relays)
			st.Relays = append(st.Relays, v1alpha1.AskedRelay{RelayEpoch: re.Name})
		}
		ask := &st.Relays[i]
		ask.Force = ask.Force || force
		if more {
			n, err := d.nextEndCalls(ctx, re)
			if err != nil {
				return err
			}
			ask.EndCalls, ask.Report = n, v1alpha1.EndCallsStatus{}
		}
	}
	got, err := d.Requests.UpdateStatus(ctx, next)
	if err != nil {
		return err
	}
	rd.ResourceVersion = got.ResourceVersion
	if got.Status.EndCalls != st.EndCalls || got.Status.Force != st.Force {
		return errors.New("status.relays was not kept: apply the CRDs of this release")
	}
	rd.Status = *st
	return nil
}

// nextEndCalls returns one more than the endCalls of re's set, which other
// requests raise too. A set of another epoch starts again from 0 for re.
func (d *Drainer) nextEndCalls(ctx context.Context, re *v1alpha1.RelayEpoch) (int64, error) {
	sa, err := d.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if apierrors.IsNotFound(err) || err == nil && (sa.Spec.ClaimUID != re.Spec.ClaimUID || sa.Spec.Epoch != re.Spec.Epoch) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	return sa.Spec.EndCalls + 1, nil
}

// askOf returns what rd asked of re, as recordAsk recorded it, empty if
// nothing.
func askOf(rd *v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch) v1alpha1.AskedRelay {
	for _, r := range rd.Status.Relays {
		if r.RelayEpoch == re.Name {
			return r
		}
	}
	return v1alpha1.AskedRelay{}
}

// forced reports whether rd asks to stop the relay of re: the one it names,
// or one that was on its node when it asked.
func forced(rd *v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch) bool {
	return rd.Spec.Force && (rd.Spec.Target.Node == "" || askOf(rd, re).Force)
}

// relayNode returns the node of the relay Pod that rd names: the one
// recorded in rd's status or, before that, the Pod's own. It reports
// false once the Pod is gone with no node recorded.
func (d *Drainer) relayNode(ctx context.Context, rd *v1alpha1.RelayDrain) (string, bool, error) {
	if rd.Status.RelayNode != "" {
		return rd.Status.RelayNode, true, nil
	}
	relay := rd.Spec.Target.Relay
	pod, err := d.Pods.Pods(relay.Namespace).Get(ctx, relay.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || err == nil && string(pod.UID) != relay.UID {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return pod.Spec.NodeName, true, nil
}

// lastReport records with set what the executor reports of the calls it
// was still ending when rd completed.
func (d *Drainer) lastReport(ctx context.Context, _ int64, rd *v1alpha1.RelayDrain, epochs []v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	i := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool {
		return re.Spec.Node == rd.Status.RelayNode && re.Spec.PodUID == rd.Spec.Target.Relay.UID
	})
	if i < 0 {
		return false, nil
	}
	return d.endedReport(ctx, rd, &epochs[i], set)
}

// endedReport records with set the report on the end of calls that rd asks
// of re, which ended, and reports whether the condition changed.
func (d *Drainer) endedReport(ctx context.Context, rd *v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	// A request of the release before has only the condition, no record.
	old := rd.Status.EndCalls == 0 && meta.IsStatusConditionPresentAndEqual(rd.Status.Conditions, condCallsEnded, metav1.ConditionUnknown)
	if askOf(rd, re).EndCalls == 0 && !old {
		return false, nil
	}
	// A deleted set has no report, and none is read once the node lost the block.
	noReport := func() bool {
		return meta.IsStatusConditionPresentAndEqual(rd.Status.Conditions, condCallsEnded, metav1.ConditionUnknown) &&
			set(condCallsEnded, metav1.ConditionFalse, "NotReported", "RelayEpoch %s ended without a result of its end of calls", re.Name)
	}
	if kube.EpochOwned(d.records, re) != nil {
		return noReport(), nil
	}
	sa, err := d.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if apierrors.IsNotFound(err) {
		return noReport(), nil
	}
	if err != nil {
		return false, err
	}
	return d.callsEnded(ctx, rd, re, sa, set), nil
}

// callsEnded records with set what the executor reported in sa, the set of
// re, of the end of calls rd asks of re, and records an Event once it
// finished. It reports whether the condition changed.
func (d *Drainer) callsEnded(ctx context.Context, rd *v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch, sa *v1alpha1.SetAuthority, set conditionFunc) bool {
	want := cmp.Or(askOf(rd, re).EndCalls, rd.Spec.EndCalls)
	prev := meta.FindStatusCondition(rd.Status.Conditions, condCallsEnded)
	s, st := sa.Spec, sa.Status.EndCalls
	if st.Epoch != re.Spec.Epoch {
		st = v1alpha1.EndCallsStatus{}
	}
	switch {
	// The executor reports this one no more. A result that rd has of it
	// stays.
	case st.EndCalls > want:
		if prev != nil && prev.Status != metav1.ConditionUnknown && strings.HasPrefix(prev.Message, fmt.Sprintf("end of calls %d:", want)) {
			return false
		}
		return set(condCallsEnded, metav1.ConditionFalse, "Superseded",
			"RelayEpoch %s: another request's later end of calls came before the result of end of calls %d", re.Name, want)
	// No report can come: the set never got this one, or has another relay now.
	case st.EndCalls < want && over(re) && (s.ClaimUID != re.Spec.ClaimUID || s.Epoch != re.Spec.Epoch || s.EndCalls < want):
		return set(condCallsEnded, metav1.ConditionFalse, "NotReported", "RelayEpoch %s ended without a report of end of calls %d", re.Name, want)
	case st.EndCalls < want:
		return set(condCallsEnded, metav1.ConditionUnknown, "NotReported", "RelayEpoch %s: no report yet of end of calls %d, the last was %d",
			re.Name, want, st.EndCalls)
	}
	status := metav1.ConditionFalse
	switch st.Result {
	case "Done":
		status = metav1.ConditionTrue
	case "InProgress":
		status = metav1.ConditionUnknown
	}
	reason := cmp.Or(st.Reason, st.Result)
	msg := fmt.Sprintf("end of calls %d: %d calls of RelayEpoch %s ended, %d up, %d callers not told",
		st.EndCalls, st.Ended, re.Name, st.Accepted+st.Establishing+st.Established+st.Early, st.CallerNotTold)
	// A spec edit changes the condition's generation only.
	again := prev != nil && prev.Status == status && prev.Reason == reason && prev.Message == msg
	changed := set(condCallsEnded, status, reason, "%s", msg)
	if changed && !again && status != metav1.ConditionUnknown {
		d.noteEnded(ctx, re, st)
	}
	return changed
}

// noteEnded records an Event about an end of calls of re that finished
// with st.
func (d *Drainer) noteEnded(ctx context.Context, re *v1alpha1.RelayEpoch, st v1alpha1.EndCallsStatus) {
	note := fmt.Sprintf("RelayEpoch %s: the administrator's end of calls is %s, %d calls ended", re.Name, cmp.Or(st.Reason, st.Result), st.Ended)
	if err := d.Note(ctx, "CallsEnded", note); err != nil {
		d.Log.Warn("event not recorded", "reason", "CallsEnded", "err", err)
	}
}

// nodeCallsEnded records in the status of rd, a node's request, what the
// executor last reported of the end of calls rd asks of each relay, with
// an Event once one finished, and their totals with set. It reports
// whether any of that changed.
func (d *Drainer) nodeCallsEnded(ctx context.Context, rd *v1alpha1.RelayDrain, epochs []v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	finished := func(r v1alpha1.AskedRelay) bool { return r.Report.Result != "" && r.Report.Result != "InProgress" }
	sets := &v1alpha1.SetAuthorityList{}
	if slices.ContainsFunc(rd.Status.Relays, func(r v1alpha1.AskedRelay) bool { return r.EndCalls > 0 && !finished(r) }) {
		var err error
		if sets, err = d.Sets.List(ctx, metav1.ListOptions{}); err != nil {
			return false, err
		}
	}
	changed := false
	var relays, done, waits, ended, up, notTold int64
	for i := range rd.Status.Relays {
		r := &rd.Status.Relays[i]
		if r.EndCalls == 0 {
			continue
		}
		j := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool { return re.Name == r.RelayEpoch })
		if j >= 0 && !finished(*r) {
			re := &epochs[j]
			// Nothing ends the calls of a relay whose node lost the block.
			if kube.EpochOwned(d.records, re) != nil {
				continue
			}
			switch st := reportOf(sets.Items, re); {
			case st.EndCalls == r.EndCalls && st != r.Report:
				r.Report, changed = st, true
				if finished(*r) {
					d.noteEnded(ctx, re, st)
				}
			// Another request's, which took its place.
			case st.EndCalls > r.EndCalls:
				rep := &r.Report
				rep.EndCalls, rep.Epoch, rep.Result, rep.Time = r.EndCalls, st.Epoch, "Superseded", st.Time
				changed = true
			}
			if !finished(*r) && (!over(re) || r.Report.Result != "") {
				waits++
			}
		}
		relays++
		if r.Report.Result == "Done" {
			done++
		}
		ended += r.Report.Ended
		up += r.Report.Accepted + r.Report.Establishing + r.Report.Established + r.Report.Early
		notTold += r.Report.CallerNotTold
	}
	status, reason := metav1.ConditionFalse, "Incomplete"
	switch {
	case relays == 0 && meta.FindStatusCondition(rd.Status.Conditions, condCallsEnded) == nil:
		return changed, nil
	// The condition is of an earlier end of calls.
	case relays == 0:
		reason = "NoRelays"
	case waits > 0:
		status, reason = metav1.ConditionUnknown, "InProgress"
	case done == relays:
		status, reason = metav1.ConditionTrue, "Done"
	}
	return set(condCallsEnded, status, reason, "end of calls of %d relays on node %s: %d done, %d in progress; %d calls ended, %d up, %d callers not told",
		relays, rd.Spec.Target.Node, done, waits, ended, up, notTold) || changed, nil
}

// reportOf returns what the executor last reported, in one of sets, of an
// end of re's calls, empty if nothing.
func reportOf(sets []v1alpha1.SetAuthority, re *v1alpha1.RelayEpoch) v1alpha1.EndCallsStatus {
	for _, sa := range sets {
		if st := sa.Status.EndCalls; sa.Spec.SetID == re.Spec.SetID && st.Epoch == re.Spec.Epoch {
			return st
		}
	}
	return v1alpha1.EndCallsStatus{}
}

// deadlineReached records with set that re did not drain by its
// deadline, and an Event unless the condition said so already.
func (d *Drainer) deadlineReached(ctx context.Context, rd *v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch, set conditionFunc) bool {
	msg := lateMessage(re)
	said := false
	if rd != nil {
		prev := meta.FindStatusCondition(rd.Status.Conditions, condDeadlineReached)
		said = prev != nil && prev.Status == metav1.ConditionTrue && prev.Message == msg
	}
	d.warnLate(ctx, re, said)
	return set(condDeadlineReached, metav1.ConditionTrue, "DeadlinePassed", "%s", msg)
}

func lateMessage(re *v1alpha1.RelayEpoch) string {
	return fmt.Sprintf("RelayEpoch %s did not drain by %s", re.Name, re.Spec.Drain.Deadline)
}

// warnLate records an Event about re, which is past its deadline, unless
// one was recorded before: said, or by this process.
func (d *Drainer) warnLate(ctx context.Context, re *v1alpha1.RelayEpoch, said bool) {
	if !said && !d.late[re.Name] {
		if err := d.WarnEpoch(ctx, re, "DrainDeadlineReached", lateMessage(re)); err != nil {
			d.Log.Warn("event not recorded", "reason", "DrainDeadlineReached", "err", err)
		}
	}
	if d.late == nil {
		d.late = map[string]bool{}
	}
	d.late[re.Name] = true
}

// pastDeadline reports whether re was asked to drain and has not by its
// deadline. A drain the node reported complete waits for its end only.
func pastDeadline(re *v1alpha1.RelayEpoch) bool {
	dl, err := time.Parse(time.RFC3339, re.Spec.Drain.Deadline)
	return re.Spec.Drain.Requested && err == nil && !time.Now().Before(dl) && re.Status.Node.Phase != "DrainComplete"
}

// drainEpoch takes the drain of re one step further, records with set
// what it found and reports whether a condition changed. Without rd,
// the request that asks for it, it begins only the drain of a retired
// block's relay.
func (d *Drainer) drainEpoch(ctx context.Context, term int64, rd *v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	asked := rd != nil
	begin := asked || retired(d.records, re)
	owned := kube.EpochOwned(d.records, re) == nil
	switch n := re.Status.Node; n.Phase {
	case "Ended", "Quarantined":
		ended := false
		if asked {
			var err error
			if ended, err = d.endedReport(ctx, rd, re, set); err != nil {
				return false, err
			}
		}
		if n.Phase == "Quarantined" {
			return set(condCompleted, metav1.ConditionFalse, n.Phase, "the block of RelayEpoch %s was quarantined", re.Name) || ended, nil
		}
		// Only a planned end shows that the relay drained.
		done := metav1.ConditionFalse
		if n.EndReason == "PlannedEnd" {
			done = metav1.ConditionTrue
		}
		return set(condCompleted, done, n.EndReason, "RelayEpoch %s ended with %s", re.Name, n.EndReason) || ended, nil
	}
	if re.Spec.Drain.Requested {
		out, err := d.outOfCandidates(ctx, term, re, owned)
		if err != nil {
			return false, err
		}
		if !out {
			return !owned && stillCandidate(re, set), nil
		}
		changed := set(condDraining, metav1.ConditionTrue, "DrainRequested", "RelayEpoch %s drains by %s", re.Name, re.Spec.Drain.Deadline)
		if pastDeadline(re) {
			changed = d.deadlineReached(ctx, rd, re, set) || changed
		}
		if !asked {
			return changed, nil
		}
		ended, err := d.escalate(ctx, term, rd, re, set)
		return changed || ended, err
	}
	// The node stops no relay before its block is Serving.
	force := asked && forced(rd, re) && re.Status.Node.Phase != "" && re.Status.Node.Phase != "Starting"
	sa, err := d.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if (force || !owned) && apierrors.IsNotFound(err) {
		return d.askDrain(ctx, re, force, set)
	}
	if err != nil {
		return false, err
	}
	changed := false
	same := d.setOf(sa, re)
	switch s, st := sa.Spec, sa.Status; {
	// The newer leader carries out the drain, and writes the set.
	case s.Term > term:
		return false, nil
	// Only a registered set can be a candidate. The Registrar registers
	// a Registrable epoch of a block its node owns, so until then a drain
	// without force waits. A Draining epoch whose tuple is not in the set
	// was never registered.
	case owned && !same:
		if !force && (!begin || re.Status.Node.Phase != "Draining") {
			return false, nil
		}
	// Only the drained mark shows that a drain began.
	case !begin && !s.Drained:
		return false, nil
	// The Registrar takes the set out of the candidates.
	case !owned && same && s.Candidate:
		return stillCandidate(re, set), nil
	// The executor refuses the term of a deposed leader.
	case owned && (s.Candidate || !s.Drained || s.Term != term):
		sa.Spec.Candidate, sa.Spec.Drained, sa.Spec.Term = false, true, term
		sa.Spec.Revision++
		if _, err = d.Sets.Update(ctx, sa); err != nil || !force {
			return false, err
		}
		changed = set(condCandidateRemoved, metav1.ConditionFalse, "NotApplied", "the executor has not applied revision %d of set %d", s.Revision+1, s.SetID)
	case st.Term != s.Term || st.Revision != s.Revision:
		changed = set(condCandidateRemoved, metav1.ConditionFalse, "NotApplied", "the executor has not applied revision %d of set %d", s.Revision, s.SetID)
		if !force {
			return changed, nil
		}
	// Only Matched says that Kamailio holds that revision.
	case st.ReadBack != "Matched":
		changed = set(condCandidateRemoved, metav1.ConditionFalse, st.ReadBack, "the read-back of revision %d of set %d is %s", s.Revision, s.SetID, st.ReadBack)
		if !force {
			return changed, nil
		}
	default:
		changed = set(condCandidateRemoved, metav1.ConditionTrue, "Applied", "the executor applied revision %d of set %d", s.Revision, s.SetID)
	}
	drains, err := d.askDrain(ctx, re, force, set)
	return drains || changed, err
}

// setOf reports whether sa holds the claim and epoch of re. When the
// RelayEpoch of the block's owner has the same ones, sa is that one's.
func (d *Drainer) setOf(sa *v1alpha1.SetAuthority, re *v1alpha1.RelayEpoch) bool {
	holds := func(o *v1alpha1.RelayEpoch) bool {
		return o.Spec.SetID == sa.Spec.SetID && o.Spec.ClaimUID == sa.Spec.ClaimUID && o.Spec.Epoch == sa.Spec.Epoch
	}
	return holds(re) && (kube.EpochOwned(d.records, re) == nil || !slices.ContainsFunc(d.epochs, func(o v1alpha1.RelayEpoch) bool {
		return holds(&o) && kube.EpochOwned(d.records, &o) == nil
	}))
}

// retired reports whether re is of a block that its node owns and that
// the block's record in records retires, alone or with its whole address.
func retired(records []v1alpha1.EndpointOwnership, re *v1alpha1.RelayEpoch) bool {
	return kube.EpochOwned(records, re) == nil && slices.ContainsFunc(records, func(eo v1alpha1.EndpointOwnership) bool {
		return slices.ContainsFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool {
			return b.Name == re.Spec.Block && (b.Retired || eo.Spec.Retired)
		})
	})
}

// stillCandidate records with set that the drain of re, whose node does not
// own the block, waits for its set, and reports whether the condition changed.
func stillCandidate(re *v1alpha1.RelayEpoch, set conditionFunc) bool {
	return set(condDraining, metav1.ConditionFalse, "StillCandidate", "node %s does not own the block of RelayEpoch %s: waiting until set %d is no candidate",
		re.Spec.Node, re.Name, re.Spec.SetID)
}

// askDrain asks the relay of re to drain by its deadline, or with
// force to stop, records that with set and reports whether the condition
// changed.
func (d *Drainer) askDrain(ctx context.Context, re *v1alpha1.RelayEpoch, force bool, set conditionFunc) (bool, error) {
	now := time.Now()
	drain := v1alpha1.Drain{Requested: true, Deadline: now.Add(d.CallLimit + drainMargin).UTC().Format(time.RFC3339), Force: force}
	// Another request for the relay finds it asked in this pass.
	if err := d.writeDrain(ctx, re, drain); err != nil {
		return false, err
	}
	if d.asked == nil {
		d.asked = map[string]time.Time{}
	}
	d.asked[re.Name] = now
	return set(condDraining, metav1.ConditionTrue, "DrainRequested", "RelayEpoch %s drains by %s", re.Name, drain.Deadline), nil
}

// writeDrain writes drain into the version of re that this pass read, and
// into re. After a conflict the next pass reads re again.
func (d *Drainer) writeDrain(ctx context.Context, re *v1alpha1.RelayEpoch, drain v1alpha1.Drain) error {
	got, err := d.Drains.Patch(ctx, re, drain)
	if err != nil {
		return err
	}
	re.Spec.Drain, re.ResourceVersion = drain, got.ResourceVersion
	return nil
}

// stepNode takes the drain of every relay on the node that rd names one
// step further, also of relays that start there later. It records with
// set whether the node is cordoned and how many relays were asked to
// drain, and reports whether a condition changed.
func (d *Drainer) stepNode(ctx context.Context, term int64, rd *v1alpha1.RelayDrain, epochs []v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	name := rd.Spec.Target.Node
	node, err := d.Nodes.Nodes().Get(ctx, name, metav1.GetOptions{})
	gone := apierrors.IsNotFound(err)
	switch {
	case gone && !meta.IsStatusConditionTrue(rd.Status.Conditions, condAccepted):
		return set(condRefused, metav1.ConditionTrue, "TargetGone", "no node %s", name), nil
	case err != nil && !gone:
		return false, err
	}
	changed := set(condAccepted, metav1.ConditionTrue, "NodeFound", "the relays on node %s, now and later, are drained", name)
	switch {
	// The relays of a node deleted since still drain.
	case gone:
	case node.Spec.Unschedulable:
		changed = set(condNotCordoned, metav1.ConditionFalse, "Cordoned", "node %s is cordoned", name) || changed
	default:
		changed = set(condNotCordoned, metav1.ConditionTrue, "Schedulable", "node %s is not cordoned: relays that start on it are drained too", name) || changed
	}
	var live []*v1alpha1.RelayEpoch
	for i := range epochs {
		if re := &epochs[i]; re.Spec.Node == name && !over(re) {
			live = append(live, re)
		}
	}
	var errs []error
	if err := d.recordAsk(ctx, rd, live); err != nil {
		errs = append(errs, err)
	}
	asked, late, unread := 0, 0, false
	for _, re := range live {
		// The conditions of a single relay do not apply to a node's
		// request, but Draining counts the relay.
		draining := false
		count := func(typ string, status metav1.ConditionStatus, _, _ string, _ ...any) bool {
			draining = draining || typ == condDraining && status == metav1.ConditionTrue
			return false
		}
		if _, err := d.drainEpoch(ctx, term, rd, re, count); err != nil {
			errs = append(errs, fmt.Errorf("RelayEpoch %s: %w", re.Name, err))
			unread = unread || !draining && re.Spec.Drain.Requested
		}
		if draining {
			asked++
		}
		if pastDeadline(re) {
			late++
			d.warnLate(ctx, re, false)
		}
	}
	ended, err := d.nodeCallsEnded(ctx, rd, epochs, set)
	if err != nil {
		errs = append(errs, err)
	}
	changed = ended || changed
	if late > 0 {
		changed = set(condDeadlineReached, metav1.ConditionTrue, "DeadlinePassed", "%d of the relays on node %s did not drain by their deadline", late, name) || changed
	}
	if len(live) == 0 {
		return set(condDraining, metav1.ConditionFalse, "NoRelays", "no relay runs on node %s", name) || changed, errors.Join(errs...)
	}
	// A relay asked to drain whose set was not read may drain or not: the
	// last count stands.
	if unread && meta.FindStatusCondition(rd.Status.Conditions, condDraining) != nil {
		return changed, errors.Join(errs...)
	}
	status := metav1.ConditionFalse
	if asked == len(live) {
		status = metav1.ConditionTrue
	}
	changed = set(condDraining, status, "DrainRequested", "%d of %d relays on node %s drain", asked, len(live), name) || changed
	return changed, errors.Join(errs...)
}

// outOfCandidates reports whether the set of re, asked to drain, is no
// candidate for re. If it is one, and re's node owns the block, it is
// taken out, marked drained. The executor may not have applied that yet.
func (d *Drainer) outOfCandidates(ctx context.Context, term int64, re *v1alpha1.RelayEpoch, owned bool) (bool, error) {
	sa, err := d.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	s := &sa.Spec
	if !s.Candidate || !d.setOf(sa, re) {
		return true, nil
	}
	// The set is the newer leader's to write.
	if !owned || s.Term > term {
		return false, nil
	}
	s.Candidate, s.Drained, s.Term = false, true, term
	s.Revision++
	_, err = d.Sets.Update(ctx, sa)
	return false, err
}

// newerLeader reports whether the set of re has a term above term, which
// only a newer leader writes.
func (d *Drainer) newerLeader(ctx context.Context, term int64, re *v1alpha1.RelayEpoch) (bool, error) {
	sa, err := d.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil && sa.Spec.Term > term, err
}

// escalate passes on to the draining relay of re what rd asks for
// beyond the drain: force into spec.drain, which stops the relay, and
// each increase of endCalls into its set, which ends the remaining calls
// once more. It records with set what the executor last reported of
// rd's end of calls, and reports whether a condition changed.
func (d *Drainer) escalate(ctx context.Context, term int64, rd *v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch, set conditionFunc) (bool, error) {
	if forced(rd, re) && !re.Spec.Drain.Force {
		drain := re.Spec.Drain
		drain.Force = true
		if newer, err := d.newerLeader(ctx, term, re); newer || err != nil {
			return false, err
		}
		if err := d.writeDrain(ctx, re, drain); err != nil {
			return false, err
		}
	}
	want := askOf(rd, re).EndCalls
	if want == 0 || kube.EpochOwned(d.records, re) != nil {
		return false, nil
	}
	sa, err := d.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if err != nil {
		return false, err
	}
	changed := d.callsEnded(ctx, rd, re, sa, set)
	s := &sa.Spec
	// The executor ends calls only for a registered set that is no candidate.
	if s.ClaimUID != re.Spec.ClaimUID || s.Epoch != re.Spec.Epoch || s.Candidate {
		return changed, nil
	}
	// The set is the newer leader's to write. The executor refuses the
	// term of a deposed one.
	if s.Term > term || s.EndCalls >= want && s.Term == term {
		return changed, nil
	}
	s.EndCalls, s.Term = max(s.EndCalls, want), term
	s.Revision++
	_, err = d.Sets.Update(ctx, sa)
	return changed, err
}
