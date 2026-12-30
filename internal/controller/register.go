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
	"fmt"
	"log/slog"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// SetAuthorities is what the controller uses of the SetAuthority API;
// *kube.SetAuthorities is one.
type SetAuthorities interface {
	Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error)
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.SetAuthorityList, error)
	Update(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error)
}

// RelayEpochs is what the controller uses of the RelayEpoch API;
// *kube.RelayEpochs is one.
type RelayEpochs interface {
	Get(ctx context.Context, name string) (*v1alpha1.RelayEpoch, error)
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayEpochList, error)
}

// Ownerships lists the EndpointOwnerships; *kube.EO is one.
type Ownerships interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error)
}

var (
	_ Ownerships     = (*kube.EO)(nil)
	_ SetAuthorities = (*kube.SetAuthorities)(nil)
	_ RelayEpochs    = (*kube.RelayEpochs)(nil)
)

const registrable = "Registrable"

// Registrar registers, with the leader's term, the set of each Registrable
// RelayEpoch whose relay Pod runs in one of Namespaces, and makes it a
// candidate once that Pod is Ready, unless the block is retired or an open
// request asks to drain the relay. It takes a set out of the candidates
// when its relay drains or has stopped, and makes a set whose relay ended,
// or whose node is lost, unavailable as well. It uses only RelayEpochs of
// blocks their nodes own.
type Registrar struct {
	Requests   RelayDrains
	Owners     Ownerships
	Epochs     RelayEpochs
	Sets       SetAuthorities
	Pods       typedcorev1.PodsGetter
	Nodes      typedcorev1.NodesGetter
	Namespaces []string
	Log        *slog.Logger
	// WarnEpoch records a Warning Event about a RelayEpoch.
	WarnEpoch func(ctx context.Context, re *v1alpha1.RelayEpoch, reason, message string) error

	// The error of each RelayEpoch and set in the last pass, by name.
	failed map[string]string
	// The namespace of each epoch's relay Pod that a pass has listed, by Pod UID.
	podNS map[string]string
}

// registerPoll is how often the Registrar lists the RelayEpochs.
const registerPoll = time.Second

// Run registers sets with term until ctx ends.
func (r *Registrar) Run(ctx context.Context, term int64) error {
	for {
		r.sync(ctx, term)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(registerPoll):
		}
	}
}

// sync registers the sets of the Registrable RelayEpochs of a consistent
// list, and then marks which sets are available. It logs the error of an
// epoch or set once, and again only when it changes.
func (r *Registrar) sync(ctx context.Context, term int64) {
	l, err := r.Epochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		r.Log.Warn("RelayEpochs not listed", "err", err)
		return
	}
	// Read after the epochs: a node writes its record before it
	// creates a RelayEpoch.
	records, err := r.Owners.List(ctx, metav1.ListOptions{})
	if err != nil {
		r.Log.Warn("EndpointOwnerships not listed", "err", err)
		return
	}
	requests, rerr := r.Requests.List(ctx, metav1.ListOptions{})
	if rerr != nil {
		r.Log.Warn("RelayDrains not listed, so no set becomes a candidate", "err", rerr)
	}
	failed := map[string]string{}
	epochs := slices.DeleteFunc(l.Items, func(re v1alpha1.RelayEpoch) bool {
		err := kube.EpochOwned(records.Items, &re)
		if err != nil && running(&re) {
			failed[re.Name] = err.Error()
			r.notOwned(ctx, &re, err)
		}
		return err != nil
	})
	lost, err := r.lostNodes(ctx, epochs)
	if err != nil {
		r.Log.Warn("Nodes not read", "err", err)
		// This pass looks at no set: what failed before stands.
		for name, msg := range r.failed {
			if _, ok := failed[name]; !ok {
				failed[name] = msg
			}
		}
		r.failed = failed
		return
	}
	for _, re := range epochs {
		if re.Status.Node.Phase != registrable || lost[re.Spec.Node] {
			continue
		}
		toDrain := rerr != nil || retired(records.Items, &re) || asksDrain(requests.Items, &re)
		err := r.register(ctx, term, &re, toDrain)
		if err == nil {
			continue
		}
		failed[re.Name] = err.Error()
		if r.failed[re.Name] != err.Error() {
			r.Log.Warn("set not registered", "relayEpoch", re.Name, "setID", re.Spec.SetID, "err", err)
		}
	}
	r.markAvailable(ctx, term, epochs, lost, failed)
	r.failed = failed
}

// asksDrain reports whether one of requests that is neither refused nor
// completed asks to drain the relay of re, or its node.
func asksDrain(requests []v1alpha1.RelayDrain, re *v1alpha1.RelayEpoch) bool {
	return slices.ContainsFunc(requests, func(rd v1alpha1.RelayDrain) bool {
		conds, t := rd.Status.Conditions, rd.Spec.Target
		return !meta.IsStatusConditionTrue(conds, condRefused) && meta.FindStatusCondition(conds, condCompleted) == nil &&
			(t.Node == re.Spec.Node || t.Relay.UID == re.Spec.PodUID)
	})
}

// notOwned logs, and records an Event, that re is not of a block its node
// owns, unless the last pass did.
func (r *Registrar) notOwned(ctx context.Context, re *v1alpha1.RelayEpoch, err error) {
	if r.failed[re.Name] == err.Error() {
		return
	}
	r.Log.Warn("RelayEpoch not used", "relayEpoch", re.Name, "err", err)
	if werr := r.WarnEpoch(ctx, re, "NotBlockOwner", err.Error()); werr != nil {
		r.Log.Warn("event not recorded", "reason", "NotBlockOwner", "err", werr)
	}
}

// lostNodes returns the nodes of the running relays of epochs that are
// lost: the node controller does not hear from the node, or the Node is
// gone.
func (r *Registrar) lostNodes(ctx context.Context, epochs []v1alpha1.RelayEpoch) (map[string]bool, error) {
	lost := map[string]bool{}
	for _, re := range epochs {
		name := re.Spec.Node
		if _, ok := lost[name]; ok || !running(&re) {
			continue
		}
		n, err := r.Nodes.Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, err
		}
		// A kubelet that reports itself not ready is still heard from.
		lost[name] = err != nil || !slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
			return c.Type == corev1.NodeReady && c.Status != corev1.ConditionUnknown
		})
	}
	return lost, nil
}

// running reports whether the relay of re carries calls.
func running(re *v1alpha1.RelayEpoch) bool {
	return re.Status.Node.Phase == registrable || re.Status.Node.Phase == "Draining"
}

// markAvailable writes whether each set that has a claim is available: it
// is while the RelayEpoch in epochs of its claim and epoch is Registrable
// or Draining on a node not in lost. Otherwise its relay ended or cannot
// be reached, and the set is no candidate either, as it is none while
// Draining or once its relay has stopped. The set of a Registrable epoch
// becomes available when register writes it. A set is made available again
// only while a consistent read finds its epoch running and its relay Pod
// runs: the epoch may have ended since epochs were listed, and the node's
// projection lags its state, as register notes.
func (r *Registrar) markAvailable(ctx context.Context, term int64, epochs []v1alpha1.RelayEpoch, lost map[string]bool, failed map[string]string) {
	l, err := r.Sets.List(ctx, metav1.ListOptions{})
	if err != nil {
		r.Log.Warn("SetAuthorities not listed", "err", err)
		return
	}
	notWritten := func(sa *v1alpha1.SetAuthority, err error) {
		failed[sa.Name] = err.Error()
		if r.failed[sa.Name] != err.Error() {
			r.Log.Warn("availability of set not written", "setID", sa.Spec.SetID, "err", err)
		}
	}
	stopped := r.stoppedRelays(ctx, epochs, failed)
	for i := range l.Items {
		sa := &l.Items[i]
		want := sa.Spec
		j := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool {
			return re.Spec.SetID == want.SetID && re.Spec.ClaimUID == want.ClaimUID && re.Spec.Epoch == want.Epoch
		})
		want.Available = j >= 0 && running(&epochs[j]) && !lost[epochs[j].Spec.Node]
		// A Draining relay takes no new call, also when it drains by itself.
		if !want.Available || epochs[j].Status.Node.Phase == "Draining" || stopped[epochs[j].Spec.PodUID] {
			want.Candidate = false
		}
		// The executor applies no spec of a deposed leader's term.
		want.Term = term
		registers := want.Available && epochs[j].Status.Node.Phase == registrable && !stopped[epochs[j].Spec.PodUID]
		// A deposed leader leaves a newer term's set alone.
		if want.ClaimUID == "" || registers || sa.Spec.Term > term || want == sa.Spec {
			continue
		}
		if want.Available && !sa.Spec.Available {
			runs, err := r.stillRuns(ctx, epochs[j].Name, want.Epoch)
			if err != nil {
				notWritten(sa, err)
			}
			// The set stays unavailable, but still gets this term.
			if !runs {
				want.Available = false
				if want == sa.Spec {
					continue
				}
			}
		}
		want.Revision++
		sa.Spec = want
		if _, err := r.Sets.Update(ctx, sa); err != nil {
			notWritten(sa, err)
		}
	}
}

// stoppedRelays returns the Pod UIDs of epochs whose relay has stopped for
// good: its container has terminated, or its Pod is gone. A Pod that is
// not Ready or is being deleted may still run the relay. One that is not
// found counts as gone only when its namespace, or every namespace if no
// pass has found it before, was listed in this pass.
func (r *Registrar) stoppedRelays(ctx context.Context, epochs []v1alpha1.RelayEpoch, failed map[string]string) map[string]bool {
	pods, listed := map[string]corev1.Pod{}, map[string]bool{}
	for _, ns := range r.Namespaces {
		l, err := r.Pods.Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			key := "Pods of " + ns
			failed[key] = err.Error()
			if r.failed[key] != err.Error() {
				r.Log.Warn("relay Pods not listed", "namespace", ns, "err", err)
			}
			continue
		}
		listed[ns] = true
		for _, p := range l.Items {
			pods[string(p.UID)] = p
		}
	}
	podNS, stopped := map[string]string{}, map[string]bool{}
	for _, re := range epochs {
		uid := re.Spec.PodUID
		if p, ok := pods[uid]; ok {
			podNS[uid] = p.Namespace
			stopped[uid] = slices.ContainsFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
				return s.Name == relayContainer && s.State.Terminated != nil
			})
		} else if ns, ok := r.podNS[uid]; ok {
			podNS[uid] = ns
			stopped[uid] = listed[ns]
		} else {
			stopped[uid] = len(listed) == len(r.Namespaces)
		}
	}
	r.podNS = podNS
	return stopped
}

// stillRuns reports whether a consistent read finds RelayEpoch name at
// epoch running, and its relay Pod running. An epoch gone, ended or
// replaced since the list does not run; one that cannot be read, or whose
// Pod does not run, fails.
func (r *Registrar) stillRuns(ctx context.Context, name, epoch string) (bool, error) {
	cur, err := r.Epochs.Get(ctx, name)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if cur.Spec.Epoch != epoch || !running(cur) {
		return false, nil
	}
	if _, err := relayPodOf(ctx, r.Pods, r.Namespaces, cur); err != nil {
		return false, err
	}
	return true, nil
}

// register writes term and the claim and epoch of re to its set, marked
// registered and available, once re's relay Pod runs and a consistent read
// finds re still Registrable. The node's projection lags its state, so Registrable
// alone does not show that the claim still holds; the Pod does. A later
// pass makes the registered set a candidate once the Pod is Ready, unless
// the epoch was drained, is asked to drain or is to be drained. A set whose
// drain is forced does not stay a candidate.
func (r *Registrar) register(ctx context.Context, term int64, re *v1alpha1.RelayEpoch, toDrain bool) error {
	sa, err := r.Sets.Get(ctx, v1alpha1.SetAuthorityName(re.Spec.SetID))
	if err != nil {
		return err
	}
	// A deposed leader leaves a newer term's set alone.
	if sa.Spec.Term > term {
		return nil
	}
	want := sa.Spec
	want.Term, want.ClaimUID, want.Epoch = term, re.Spec.ClaimUID, re.Spec.Epoch
	// The executor takes no candidate whose member is not available.
	want.Registered, want.Available = true, true
	same := want.ClaimUID == sa.Spec.ClaimUID && want.Epoch == sa.Spec.Epoch
	if !same {
		want.Candidate, want.Drained, want.EndCalls = false, false, 0
	}
	// A set whose drain is forced is no candidate.
	want.Candidate = want.Candidate && !re.Spec.Drain.Force
	waits := same && !sa.Spec.Candidate && !sa.Spec.Drained && !re.Spec.Drain.Requested && !toDrain
	if want == sa.Spec && !waits {
		return nil
	}
	pod, err := relayPodOf(ctx, r.Pods, r.Namespaces, re)
	if err != nil {
		return err
	}
	if waits && podReady(pod) {
		want.Candidate = true
	}
	if want == sa.Spec {
		return nil
	}
	cur, err := r.Epochs.Get(ctx, re.Name)
	if err != nil {
		return err
	}
	if cur.Spec.Epoch != re.Spec.Epoch || cur.Status.Node.Phase != registrable {
		return fmt.Errorf("RelayEpoch %s is %q now", re.Name, cur.Status.Node.Phase)
	}
	// A forced drain takes the set out of the candidates, any other keeps
	// it from becoming one.
	if cur.Spec.Drain.Force || waits && cur.Spec.Drain.Requested {
		want.Candidate = false
	}
	if want == sa.Spec {
		return nil
	}
	want.Revision++
	sa.Spec = want
	_, err = r.Sets.Update(ctx, sa)
	return err
}
