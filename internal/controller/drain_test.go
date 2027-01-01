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
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeRequests holds RelayDrains, or fails with listErr, and keeps the
// status written.
type fakeRequests struct {
	items      []v1alpha1.RelayDrain
	listErr    error
	statusErrs int  // UpdateStatus fails this many times first
	oldCRD     bool // it keeps only the conditions of a status
}

func (f *fakeRequests) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayDrainList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return (&v1alpha1.RelayDrainList{Items: f.items}).DeepCopy(), nil
}

func (f *fakeRequests) UpdateStatus(_ context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	if f.statusErrs > 0 {
		f.statusErrs--
		return nil, errors.New("etcdserver: request timed out")
	}
	i := slices.IndexFunc(f.items, func(o v1alpha1.RelayDrain) bool { return o.Name == rd.Name })
	if f.items[i].ResourceVersion != rd.ResourceVersion {
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "dra.voip", Resource: "relaydrains"}, rd.Name, errors.New("changed"))
	}
	f.items[i].Status = *rd.Status.DeepCopy()
	f.items[i].ResourceVersion += "1"
	if f.oldCRD {
		f.items[i].Status = v1alpha1.RelayDrainStatus{Conditions: f.items[i].Status.Conditions}
	}
	return f.items[i].DeepCopy(), nil
}

// asked is the status of a request whose first end of calls set 7 gets as
// n for re-1.
func asked(n int64) v1alpha1.RelayDrainStatus {
	return v1alpha1.RelayDrainStatus{EndCalls: 1, Relays: []v1alpha1.AskedRelay{{RelayEpoch: "re-1", EndCalls: n}}}
}

// fakeDrains writes spec.drain into the RelayEpochs of epochs, each a new
// version, and counts the writes.
type fakeDrains struct {
	epochs  *fakeEpochs
	patches int
}

func (f *fakeDrains) Patch(_ context.Context, re *v1alpha1.RelayEpoch, d v1alpha1.Drain) (*v1alpha1.RelayEpoch, error) {
	i := slices.IndexFunc(f.epochs.items, func(o v1alpha1.RelayEpoch) bool { return o.Name == re.Name })
	if f.epochs.items[i].ResourceVersion != re.ResourceVersion {
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, re.Name, errors.New("changed"))
	}
	f.patches++
	f.epochs.items[i].Spec.Drain, f.epochs.items[i].ResourceVersion = d, fmt.Sprintf("patch-%d", f.patches)
	return f.epochs.items[i].DeepCopy(), nil
}

// conditions lists the conditions of the first request as type=status
// and reason.
func conditions(f *fakeRequests) string {
	var s []string
	for _, c := range f.items[0].Status.Conditions {
		s = append(s, fmt.Sprintf("%s=%s %s", c.Type, c.Status, c.Reason))
	}
	return strings.Join(s, ", ")
}

// newDrainer has a request to drain the relay of podUID, whose
// RelayEpoch is in phase and whose set 7 is edited by edit.
func newDrainer(phase string, edit func(*v1alpha1.SetAuthoritySpec)) (*Drainer, *fakeRequests, *fakeEpochs, *fakeSets) {
	reqs := &fakeRequests{items: []v1alpha1.RelayDrain{{ObjectMeta: metav1.ObjectMeta{Name: "rd-1", Generation: 1},
		Spec: v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "voip-ns1", Name: "relay-1", UID: podUID}},
			Requester: "admin"}}}}
	epochs := &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch(phase)}}
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(edit)}}
	d := &Drainer{Requests: reqs, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Drains: &fakeDrains{epochs: epochs}, Pods: fake.NewClientset(runningPod()).CoreV1(),
		Namespaces: []string{"voip-ns1"}, CallLimit: CallLimit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	notes(d)
	return d, reqs, epochs, sets
}

// The Drainer deletes the relay Pod once its epoch has ended as planned,
// and lists the Pods again only for another such epoch.
func TestDrainDeletesEndedPod(t *testing.T) {
	for _, c := range []struct{ phase, end string }{
		{"DrainComplete", ""}, {"Quarantined", ""}, {"Ended", "UnplannedEnd"}, {"Ended", "ForcedStop"},
		{"Ended", "DrainReportConflict"}, {"Ended", "RelayEnded"}, {"Ended", "BootChange"}, {"Ended", "PlannedEnd"},
		{"Draining", "PlannedEnd"},
	} {
		d, _, epochs, _ := newDrainer(c.phase, nil)
		epochs.items[0].Status.Node.EndReason = c.end
		kc := fake.NewClientset(runningPod())
		d.Pods = kc.CoreV1()
		for range 2 {
			d.sync(t.Context(), 3)
		}
		_, err := kc.CoreV1().Pods("voip-ns1").Get(t.Context(), "relay-1", metav1.GetOptions{})
		if deleted := apierrors.IsNotFound(err); deleted != (c.phase == "Ended" && c.end == "PlannedEnd") {
			t.Errorf("%s %s: Pod deleted %v, %v", c.phase, c.end, deleted, err)
		}
		var lists int
		for _, a := range kc.Actions() {
			if a.Matches("list", "pods") {
				lists++
			}
			if del, ok := a.(k8stesting.DeleteActionImpl); ok {
				if p := del.DeleteOptions.Preconditions; p == nil || p.UID == nil || *p.UID != podUID {
					t.Errorf("Pod deleted with preconditions %+v, want its UID", p)
				}
			}
		}
		if c.phase == "Ended" && c.end == "PlannedEnd" && lists != 1 {
			t.Errorf("%d Pod lists, want 1", lists)
		}
	}
}

// A Pod is deleted only for a RelayEpoch of its own node.
func TestDrainDeletesOnEpochsNode(t *testing.T) {
	d, _, epochs, _ := newDrainer("Ended", nil)
	epochs.items[0].Status.Node.EndReason = "PlannedEnd"
	node := epochs.items[0].Spec.Node
	epochs.items[0].Spec.Node = "worker-z"
	kc := fake.NewClientset(runningPod())
	d.Pods = kc.CoreV1()
	d.sync(t.Context(), 3)
	pods := kc.CoreV1().Pods("voip-ns1")
	if _, err := pods.Get(t.Context(), "relay-1", metav1.GetOptions{}); err != nil {
		t.Fatalf("the Pod of another node: %v, want it kept", err)
	}
	epochs.items = append(epochs.items, epochs.items[0])
	epochs.items[1].Name, epochs.items[1].Spec.Node = "re-2", node
	d.sync(t.Context(), 3)
	if _, err := pods.Get(t.Context(), "relay-1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the Pod of the epoch's node: %v, want it deleted", err)
	}
}

// A Pod whose delete is refused keeps no other from its delete, and goes
// in the next pass.
func TestDrainDeletesPastRefusal(t *testing.T) {
	d, _, epochs, _ := newDrainer("Ended", nil)
	other := runningPod()
	other.Name, other.UID = "relay-2", "99999999-2222-4333-8444-555555555555"
	epochs.items = append(epochs.items, epochs.items[0])
	epochs.items[1].Name, epochs.items[1].Spec.PodUID = "re-2", string(other.UID)
	for i := range epochs.items {
		epochs.items[i].Status.Node.EndReason = "PlannedEnd"
	}
	kc := fake.NewClientset(runningPod(), other)
	refuse := true
	kc.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return refuse && a.(k8stesting.DeleteAction).GetName() == "relay-1", nil, errors.New("refused")
	})
	d.Pods = kc.CoreV1()
	for _, want := range []int{1, 0} {
		d.sync(t.Context(), 3)
		l, err := kc.CoreV1().Pods("voip-ns1").List(t.Context(), metav1.ListOptions{})
		if err != nil || len(l.Items) != want {
			t.Errorf("%d Pods left, %v; want %d", len(l.Items), err, want)
		}
		refuse = false
	}
}

// While the Pods of one namespace cannot be listed, those of the others
// are deleted, and its own once it can be. A Pod that is being deleted is
// left alone.
func TestDrainDeletesPastUnreadNamespace(t *testing.T) {
	d, _, epochs, _ := newDrainer("Ended", nil)
	epochs.items[0].Status.Node.EndReason = "PlannedEnd"
	epochs.items = append(epochs.items, epochs.items[0])
	other := runningPod()
	other.Namespace, other.UID = "voip-ns0", "99999999-2222-4333-8444-555555555555"
	epochs.items[1].Name, epochs.items[1].Spec.PodUID = "re-2", string(other.UID)
	deleting := runningPod()
	deleting.DeletionTimestamp, deleting.Finalizers = &metav1.Time{Time: time.Now()}, []string{"dra.voip/test"}
	var unread bool
	for _, c := range []struct {
		pod     *corev1.Pod
		deletes []string // after each pass
	}{
		{runningPod(), []string{"voip-ns1", "voip-ns1 voip-ns0"}},
		{deleting, []string{"", "voip-ns0"}},
	} {
		unread, d.cleared = true, nil
		kc := fake.NewClientset(c.pod, other)
		kc.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
			return unread && a.GetNamespace() == "voip-ns0", nil, errors.New("etcdserver: request timed out")
		})
		d.Pods, d.Namespaces = kc.CoreV1(), []string{"voip-ns0", "voip-ns1"}
		for i, want := range c.deletes {
			d.sync(t.Context(), 3)
			var got []string
			for _, a := range kc.Actions() {
				if a.Matches("delete", "pods") {
					got = append(got, a.GetNamespace())
				}
			}
			if s := strings.Join(got, " "); s != want {
				t.Errorf("pass %d: Pods deleted in %q, want %q", i+1, s, want)
			}
			unread = false
		}
	}
}

// notes records the Events of d, reason and message, after the name of
// the RelayEpoch that one is about.
func notes(d *Drainer) *[]string {
	var got []string
	d.Note = func(_ context.Context, reason, message string) error {
		got = append(got, reason+": "+message)
		return nil
	}
	d.WarnEpoch = func(_ context.Context, re *v1alpha1.RelayEpoch, reason, message string) error {
		got = append(got, re.Name+" "+reason+": "+message)
		return nil
	}
	return &got
}

// The Drainer writes a registered set as no candidate and drained, with
// its term and the next revision, and the Registrar then leaves the set
// out of the candidates, also once the relay Pod is Ready.
func TestDrainWritesSet(t *testing.T) {
	candidate := registered(5, 4)
	candidate.Candidate = true
	deposed := registered(4, 5)
	deposed.Drained = true
	both := candidate
	both.Drained = true
	for _, c := range []struct {
		name, phase string
		set         v1alpha1.SetAuthoritySpec
		revision    int64
	}{
		{name: "a candidate", phase: "Registrable", set: candidate, revision: 5},
		{name: "a candidate marked drained", phase: "Registrable", set: both, revision: 5},
		// The mark keeps it from the candidates also without the request.
		{name: "registered, no candidate yet", phase: "Registrable", set: registered(5, 4), revision: 5},
		// The executor refuses term 4. The Drainer runs first here; the
		// Registrar would write the same term.
		{name: "drained by a deposed leader", phase: "Draining", set: deposed, revision: 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _, epochs, sets := newDrainer(c.phase, func(s *v1alpha1.SetAuthoritySpec) { *s = c.set })
			kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue)).CoreV1()
			r := &Registrar{Requests: d.Requests, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc, Nodes: kc, Namespaces: []string{"voip-ns1"}, Log: d.Log}
			want := registered(5, c.revision)
			want.Drained = true
			for range 2 {
				d.sync(t.Context(), 5)
				r.sync(t.Context(), 5)
			}
			if !slices.Equal(sets.writes, []v1alpha1.SetAuthoritySpec{want}) {
				t.Errorf("set writes %+v, want only %+v", sets.writes, want)
			}
		})
	}
}

// A deposed leader that still runs leaves a set of the newer leader's
// term alone, whether or not that leader took it out of the candidates.
func TestDrainDeposed(t *testing.T) {
	for _, c := range []struct{ drained, force bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 4)
			s.Candidate, s.Drained = !c.drained, c.drained
		})
		reqs.items[0].Spec.Force = c.force
		sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 4, ReadBack: "Matched"}
		d.sync(t.Context(), 4)
		if len(sets.writes) > 0 || epochs.items[0].Spec.Drain.Requested {
			t.Errorf("%+v: set writes %+v, spec.drain %+v at term 4; want none for a set of term 5", c, sets.writes, epochs.items[0].Spec.Drain)
		}
	}
}

// Only the leader of the set's term, or of a newer one, asks for a drain or
// passes force on, whether or not the relay drains already and whichever
// relay has the set.
func TestDrainForceTerm(t *testing.T) {
	for _, c := range []struct {
		name  string
		asked bool // to drain, before the force
		force bool
		claim string
	}{
		{"drains", true, true, claimUID},
		{"not asked to drain, another relay's set", false, true, "claim-2"},
		{"no force, another relay's set", false, false, "claim-2"},
	} {
		for term, want := range map[int64]bool{4: false, 5: true, 6: true} {
			d, reqs, epochs, _ := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
				*s = registered(5, 4)
				s.ClaimUID, s.Drained = c.claim, true
			})
			if c.asked {
				epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2999-12-14T20:00:00Z"}
			}
			reqs.items[0].Spec.Force = c.force
			d.sync(t.Context(), term)
			if got := epochs.items[0].Spec.Drain; got.Force != (c.force && want) || got.Requested != (c.asked || want) {
				t.Errorf("%s, set of term 5: spec.drain %+v at term %d, want it passed on %v", c.name, got, term, want)
			}
		}
	}
}

// secondGetFails fails the second Get of each set name.
type secondGetFails struct {
	*fakeSets
	gets map[string]int
}

func (f *secondGetFails) Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error) {
	if f.gets[name]++; f.gets[name] == 2 {
		return nil, errors.New("etcdserver: request timed out")
	}
	return f.fakeSets.Get(ctx, name)
}

// Force waits for a pass that reads the term of the set.
func TestDrainForceTermUnread(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 4)
		s.Drained = true
	})
	epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2999-12-14T20:00:00Z"}
	reqs.items[0].Spec.Force = true
	d.Sets = &secondGetFails{fakeSets: sets, gets: map[string]int{}}
	for i, want := range []bool{false, true} {
		d.sync(t.Context(), 5)
		if got := epochs.items[0].Spec.Drain.Force; got != want {
			t.Errorf("pass %d: force %v, want %v", i+1, got, want)
		}
	}
}

// The Drainer writes spec.drain only once the executor applied the set
// without the candidate, so that no new call goes to the draining relay,
// and writes it once.
func TestDrainOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 5)
			s.Drained = true
		})
		// A second request for the same relay.
		reqs.items = append(reqs.items, *reqs.items[0].DeepCopy())
		reqs.items[1].Name = "rd-2"
		// The ACK of another revision or term, or one that Kamailio does
		// not hold, is no ACK.
		for _, c := range []struct {
			ack    v1alpha1.SetAuthorityStatus
			reason string
		}{
			{ack: v1alpha1.SetAuthorityStatus{}, reason: "NotApplied"},
			{ack: v1alpha1.SetAuthorityStatus{Term: 5, Revision: 4, ReadBack: "Matched"}, reason: "NotApplied"},
			{ack: v1alpha1.SetAuthorityStatus{Term: 4, Revision: 5, ReadBack: "Matched"}, reason: "NotApplied"},
			{ack: v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Mismatched"}, reason: "Mismatched"},
		} {
			sets.sets["set-7"].Status = c.ack
			d.sync(t.Context(), 5)
			want := "Accepted=True RelayEpochFound, CandidateRemoved=False " + c.reason
			if got := conditions(reqs); got != want || epochs.items[0].Spec.Drain.Requested {
				t.Fatalf("status %+v: conditions %q, spec.drain %+v; want %q and no drain", c.ack, got, epochs.items[0].Spec.Drain, want)
			}
		}
		sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Matched"}
		for range 2 {
			d.sync(t.Context(), 5)
		}
		// The deadline is 14734 s after the write; synctest's clock starts
		// at midnight.
		if got, want := epochs.items[0].Spec.Drain, (v1alpha1.Drain{Requested: true, Deadline: "2000-01-01T04:05:34Z"}); got != want {
			t.Errorf("spec.drain %+v, want %+v", got, want)
		}
		if got := d.Drains.(*fakeDrains).patches; got != 1 {
			t.Errorf("spec.drain written %d times in two passes for two requests, want once", got)
		}
		want := "Accepted=True RelayEpochFound, CandidateRemoved=True Applied, Draining=True DrainRequested"
		if got := conditions(reqs); got != want {
			t.Errorf("conditions %q, want %q", got, want)
		}
		if got := reqs.items[1].Status.Conditions; len(got) != 3 || got[2].Type != condDraining {
			t.Errorf("conditions of the second request %+v, want Draining last", got)
		}
		if len(sets.writes) != 0 {
			t.Errorf("set writes %+v, want none", sets.writes)
		}
	})
}

// A set not yet registered for the epoch is no candidate, but would
// become one: the drain waits for the Registrar, unless the relay drains
// on its own, past registration. The request completes when the epoch
// has ended, and only a planned end completes it as True.
func TestDrainPhases(t *testing.T) {
	for _, c := range []struct {
		phase, end, conds string
		drain             bool
	}{
		{phase: "Serving", conds: "Accepted=True RelayEpochFound"},
		{phase: "Registrable", conds: "Accepted=True RelayEpochFound"},
		{phase: "Draining", conds: "Accepted=True RelayEpochFound, Draining=True DrainRequested", drain: true},
		// Its report may still be contradicted, which ends in quarantine.
		{phase: "DrainComplete", conds: "Accepted=True RelayEpochFound"},
		{phase: "Quarantined", conds: "Accepted=True RelayEpochFound, Completed=False Quarantined"},
		{phase: "Ended", end: "PlannedEnd", conds: "Accepted=True RelayEpochFound, Completed=True PlannedEnd"},
		// The node quarantined the block and recorded the end in one step.
		{phase: "Ended", end: "UnplannedEnd", conds: "Accepted=True RelayEpochFound, Completed=False UnplannedEnd"},
	} {
		t.Run(c.phase+c.end, func(t *testing.T) {
			d, reqs, epochs, sets := newDrainer(c.phase, nil)
			epochs.items[0].Status.Node.EndReason = c.end
			d.sync(t.Context(), 5)
			if got := conditions(reqs); got != c.conds || epochs.items[0].Spec.Drain.Requested != c.drain || len(sets.writes) > 0 {
				t.Errorf("conditions %q, spec.drain %+v, set writes %+v; want %q, drain %v and no write", got, epochs.items[0].Spec.Drain, sets.writes, c.conds, c.drain)
			}
		})
	}
}

// Deleting a request does not cancel a drain that began: the set stays
// out of the candidates and the relay is still asked to drain. A relay
// whose drain did not begin is left alone.
func TestDrainRequestDeleted(t *testing.T) {
	for _, c := range []struct {
		name  string
		began bool
	}{
		{name: "after the set write", began: true},
		{name: "before the set write"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
				*s = registered(5, 4)
				s.Candidate = true
			})
			if c.began {
				d.sync(t.Context(), 5)
			}
			reqs.items = nil
			sa := sets.sets["set-7"]
			sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, ReadBack: "Matched"}
			kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue)).CoreV1()
			r := &Registrar{Requests: d.Requests, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc, Nodes: kc, Namespaces: []string{"voip-ns1"}, Log: d.Log}
			for range 2 {
				d.sync(t.Context(), 5)
				r.sync(t.Context(), 5)
			}
			if got := epochs.items[0].Spec.Drain.Requested; got != c.began || sa.Spec.Candidate == c.began {
				t.Errorf("spec.drain requested %v, set %+v; want requested %v and candidate %v", got, sa.Spec, c.began, !c.began)
			}
		})
	}
}

// The relay of a retired block drains without a request, once its set is
// registered: its set leaves the candidates first.
func TestDrainRetiredBlock(t *testing.T) {
	candidate := registered(5, 4)
	candidate.Candidate = true
	for _, c := range []struct {
		name          string
		block, record bool // retired
		other         bool // another block of the address is
		owners        []string
		set           v1alpha1.SetAuthoritySpec
		want          bool
	}{
		{name: "block", block: true, owners: []string{"worker-a"}, set: candidate, want: true},
		{name: "whole address", record: true, owners: []string{"worker-a"}, set: candidate, want: true},
		{name: "not retired", owners: []string{"worker-a"}, set: candidate},
		{name: "another block", other: true, owners: []string{"worker-a"}, set: candidate},
		{name: "not registered yet", block: true, owners: []string{"worker-a"}, set: set7(nil).Spec},
		{name: "another node's block", block: true, owners: []string{"worker-a", "worker-b"}, set: registered(5, 4)},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) { *s = c.set })
			reqs.items = nil
			owners := ownedBy(c.owners...)
			owners.items[0].Spec.Retired, owners.items[0].Spec.Blocks[0].Retired = c.record, c.block
			owners.items[0].Spec.Blocks = append(owners.items[0].Spec.Blocks, v1alpha1.BlockEntry{Name: "other", KamailioSetID: 8, Retired: c.other})
			d.Owners = owners
			d.sync(t.Context(), 5)
			if epochs.items[0].Spec.Drain.Requested {
				t.Error("drain asked before the executor applied the set")
			}
			sa := sets.sets["set-7"]
			sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, ReadBack: "Matched"}
			d.sync(t.Context(), 5)
			want := c.set
			if c.want {
				want.Candidate, want.Drained, want.Revision = false, true, c.set.Revision+1
			}
			if got := epochs.items[0].Spec.Drain.Requested; got != c.want || sa.Spec != want {
				t.Errorf("spec.drain requested %v, set %+v; want %v and %+v", got, sa.Spec, c.want, want)
			}
		})
	}
}

// A relay that drains by itself and was never registered gets a deadline
// once its block is retired.
func TestDrainRetiredUnregistered(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) { *s = set7(nil).Spec })
	reqs.items = nil
	owners := ownedBy("worker-a")
	d.Owners = owners
	for _, retired := range []bool{false, true} {
		owners.items[0].Spec.Blocks[0].Retired = retired
		d.sync(t.Context(), 5)
		if got := epochs.items[0].Spec.Drain; got.Requested != retired || (got.Deadline != "") != retired {
			t.Errorf("retired %v: spec.drain %+v", retired, got)
		}
	}
	if got := sets.sets["set-7"].Spec; got != set7(nil).Spec {
		t.Errorf("set %+v, want it unchanged", got)
	}
}

// One pass asks each relay of a retired block whose epoch is Draining to
// drain, and deletes each Pod whose epoch ended as planned.
func TestDrainEachEpoch(t *testing.T) {
	d, reqs, epochs, _ := newDrainer("Ended", nil)
	reqs.items = nil
	owners := ownedBy("worker-a")
	owners.items[0].Spec.Retired = true
	var objs []runtime.Object
	epochs.items = nil
	for i, phase := range []string{"Registrable", "Draining", "Draining", "Ended", "Ended"} {
		id := fmt.Sprint(i + 1)
		re, p := relayEpoch(phase), runningPod()
		re.Name, re.Spec.Block, re.Spec.SetID, re.Status.Node.EndReason = "re-"+id, "block-"+id, int32(i+10), "PlannedEnd"
		re.Spec.PodUID, re.Spec.ClaimUID, re.Spec.Epoch = "pod-"+id, "claim-"+id, strings.Repeat(id, 32)
		p.Name, p.UID = "relay-"+id, types.UID("pod-"+id)
		epochs.items, objs = append(epochs.items, re), append(objs, p)
		owners.items[0].Spec.Blocks = append(owners.items[0].Spec.Blocks, v1alpha1.BlockEntry{Name: re.Spec.Block, KamailioSetID: re.Spec.SetID})
		sa := set7(func(s *v1alpha1.SetAuthoritySpec) { s.SetID = re.Spec.SetID })
		sa.Name = v1alpha1.SetAuthorityName(re.Spec.SetID)
		d.Sets.(*fakeSets).sets[sa.Name] = sa
	}
	kc := fake.NewClientset(objs...)
	d.Owners, d.Pods = owners, kc.CoreV1()
	d.sync(t.Context(), 5)
	for i, want := range []bool{false, true, true, false, false} {
		if got := epochs.items[i].Spec.Drain.Requested; got != want {
			t.Errorf("%s, %s: drain requested %t, want %t", epochs.items[i].Name, epochs.items[i].Status.Node.Phase, got, want)
		}
	}
	l, err := kc.CoreV1().Pods("voip-ns1").List(t.Context(), metav1.ListOptions{})
	if err != nil || len(l.Items) != 3 {
		t.Errorf("%d Pods left, %v; want the 3 whose epochs have not ended", len(l.Items), err)
	}
}

// Without a request, the Drainer reads only a set that is listed as
// drained for the epoch, and begins no drain if the set changed since.
func TestDrainNoRequest(t *testing.T) {
	out := registered(5, 5)
	out.Drained = true
	other := registered(5, 6)
	other.Epoch = strings.Repeat("2", 32)
	gone := other
	gone.Drained = true
	for _, c := range []struct {
		name, phase, log string
		listed           v1alpha1.SetAuthoritySpec
		now              *v1alpha1.SetAuthoritySpec
		gets             int
	}{
		{name: "a candidate", phase: "Registrable", listed: registered(5, 4), now: new(registered(5, 4))},
		{name: "never registered", phase: "Draining", listed: set7(nil).Spec, now: new(set7(nil).Spec)},
		{name: "drained for another epoch", phase: "Draining", listed: gone, now: &gone},
		{name: "registered again since the list", phase: "Draining", listed: out, now: &other, gets: 3},
		{name: "deleted since the list", phase: "Registrable", listed: out, gets: 3,
			log: `msg="drain not carried out" relayEpoch=re-1 err="setauthorities.dra.voip \"set-7\" not found"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, epochs, sets := newDrainer(c.phase, nil)
			var log bytes.Buffer
			d.Log = slog.New(slog.NewTextHandler(&log, nil))
			reqs.items = nil
			sets.listed = []v1alpha1.SetAuthority{{ObjectMeta: metav1.ObjectMeta{Name: "set-7"}, Spec: c.listed}}
			delete(sets.sets, "set-7")
			if c.now != nil {
				sets.sets["set-7"] = set7(func(s *v1alpha1.SetAuthoritySpec) { *s = *c.now })
			}
			for range 3 {
				d.sync(t.Context(), 5)
			}
			if sets.gets != c.gets || len(sets.writes) > 0 || epochs.items[0].Spec.Drain.Requested || strings.Count(log.String(), "\n") != min(len(c.log), 1) ||
				!strings.Contains(log.String(), c.log) {
				t.Errorf("%d set reads in 3 passes, writes %+v, spec.drain %+v, log %q; want %d reads, no write, no drain and one line %q",
					sets.gets, sets.writes, epochs.items[0].Spec.Drain, log.String(), c.gets, c.log)
			}
		})
	}
}

// An accepted request completes when its RelayEpoch is deleted, as
// Unknown when its end was not seen. A completed one is left alone, so
// its result stays.
func TestDrainEpochGone(t *testing.T) {
	for _, c := range []struct{ phase, end, conds string }{
		{phase: "Serving", conds: "Accepted=True RelayEpochFound, Completed=Unknown RelayEpochGone"},
		{phase: "Ended", end: "UnplannedEnd", conds: "Accepted=True RelayEpochFound, Completed=False UnplannedEnd"},
	} {
		t.Run(c.phase, func(t *testing.T) {
			d, reqs, epochs, _ := newDrainer(c.phase, nil)
			epochs.items[0].Status.Node.EndReason = c.end
			d.sync(t.Context(), 5)
			epochs.items = nil
			d.sync(t.Context(), 5)
			if got := conditions(reqs); got != c.conds {
				t.Errorf("conditions %q once the RelayEpoch is gone, want %q", got, c.conds)
			}
		})
	}
}

// onNode adds re-0, a RelayEpoch on worker-b, to epochs.
func onNode(epochs *fakeEpochs, st v1alpha1.RelayNodeStatus) {
	re := relayEpoch(st.Phase)
	re.Name, re.Spec.Node, re.Status.Node = "re-0", "worker-b", st
	epochs.items = slices.Insert(epochs.items, 0, re)
}

// A request follows only the RelayEpoch of its Pod's node.
func TestDrainEpochOfPodsNode(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 4) })
	onNode(epochs, v1alpha1.RelayNodeStatus{Phase: "Ended", EndReason: "PlannedEnd"})
	d.sync(t.Context(), 5)
	sa := sets.sets["set-7"]
	sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, ReadBack: "Matched"}
	d.sync(t.Context(), 5)
	want := "Accepted=True RelayEpochFound, CandidateRemoved=True Applied, Draining=True DrainRequested"
	if got := conditions(reqs); got != want || drained(epochs) != "re-1" {
		t.Errorf("conditions %q, asked to drain: %q; want %q and re-1", got, drained(epochs), want)
	}

	d, reqs, epochs, _ = newDrainer("Serving", nil)
	epochs.items[0].Spec.Node = "worker-b"
	d.sync(t.Context(), 5)
	if got := conditions(reqs); got != "Accepted=False NoRelayEpoch" {
		t.Errorf("no RelayEpoch on the Pod's node: conditions %q, want NoRelayEpoch", got)
	}
}

// A request drains the relay of its Pod, not another one on the same node.
func TestDrainEpochOfPod(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Serving", func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 4) })
	other := epochs.items[0]
	other.Name, other.Spec.PodUID, other.Spec.Block, other.Spec.SetID = "re-0", "pod-0", "ep-8", 8
	epochs.items = []v1alpha1.RelayEpoch{other, epochs.items[0]}
	sets.sets["set-8"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8"}, Spec: v1alpha1.SetAuthoritySpec{SetID: 8},
		Status: v1alpha1.SetAuthorityStatus{ReadBack: "Matched"}}
	d.sync(t.Context(), 5)
	sa := sets.sets["set-7"]
	sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, ReadBack: "Matched"}
	d.sync(t.Context(), 5)
	if got := drained(epochs); got != "re-1" {
		t.Errorf("asked to drain: %q, conditions %q; want re-1", got, conditions(reqs))
	}
}

// A drain that began goes on without a request of its own, also while a
// request names a relay on another node.
func TestDrainGoesOnOnOtherNode(t *testing.T) {
	d, _, epochs, sets := newDrainer("Serving", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 4)
		s.Drained = true
	})
	onNode(epochs, v1alpha1.RelayNodeStatus{Phase: "Registrable"})
	epochs.items[1].Spec.Block, epochs.items[1].Spec.SetID, epochs.items[1].Spec.ClaimUID = "ep-8", 8, "claim-8"
	slices.Reverse(epochs.items)
	owners, own := ownedBy("worker-b"), ownedBy("worker-a").items[0]
	own.Spec.Blocks = []v1alpha1.BlockEntry{{Name: "ep-8", KamailioSetID: 8}}
	owners.items = append(owners.items, own)
	d.Owners = owners
	sets.sets["set-8"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8", ResourceVersion: "1"}, Spec: v1alpha1.SetAuthoritySpec{SetID: 8}}
	sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 4, ReadBack: "Matched"}
	d.sync(t.Context(), 5)
	if got := drained(epochs); got != "re-0" {
		t.Errorf("asked to drain: %q, want re-0", got)
	}
}

// Once the Pod is gone, a request goes on with the node recorded, also in
// a controller that starts then. Without one it never completes as True.
func TestDrainPodGone(t *testing.T) {
	accepted := []metav1.Condition{{Type: condAccepted, Status: metav1.ConditionTrue, Reason: "RelayEpochFound"}}
	for _, c := range []struct {
		name, want string
		status     v1alpha1.RelayDrainStatus
	}{
		{"node recorded", "Accepted=True RelayEpochFound, Completed=True PlannedEnd", v1alpha1.RelayDrainStatus{RelayNode: "worker-a", Conditions: accepted}},
		{"no node recorded", "Accepted=True RelayEpochFound, Completed=Unknown RelayNodeUnknown", v1alpha1.RelayDrainStatus{Conditions: accepted}},
		{"not accepted", "Refused=True TargetGone", v1alpha1.RelayDrainStatus{}},
	} {
		d, reqs, epochs, _ := newDrainer("Ended", nil)
		epochs.items[0].Status.Node.EndReason = "PlannedEnd"
		onNode(epochs, v1alpha1.RelayNodeStatus{Phase: "Ended", EndReason: "UnplannedEnd"})
		d.Pods = fake.NewClientset().CoreV1()
		reqs.items[0].Status = c.status
		d.sync(t.Context(), 5)
		if got := conditions(reqs); got != c.want {
			t.Errorf("%s: conditions %q, want %q", c.name, got, c.want)
		}
	}
}

// A new leader goes on with the drain that the one before began.
func TestDrainNewLeader(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 4) })
	d.sync(t.Context(), 5)
	onNode(epochs, v1alpha1.RelayNodeStatus{Phase: "Ended", EndReason: "PlannedEnd"})
	next := &Drainer{Requests: reqs, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Drains: d.Drains, Pods: fake.NewClientset().CoreV1(),
		Namespaces: d.Namespaces, Log: d.Log, Note: d.Note, WarnEpoch: d.WarnEpoch}
	next.sync(t.Context(), 6)
	sa := sets.sets["set-7"]
	sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, ReadBack: "Matched"}
	next.sync(t.Context(), 6)
	if got := conditions(reqs); !strings.Contains(got, "Draining=True") || drained(epochs) != "re-1" || sa.Spec.Term != 6 {
		t.Errorf("conditions %q, asked to drain: %q, set %+v; want re-1 draining under term 6", got, drained(epochs), sa.Spec)
	}
}

// The error of a request is logged once, and again when it comes back
// after a pass without it.
func TestDrainLogsOnce(t *testing.T) {
	d, _, _, sets := newDrainer("Registrable", nil)
	var log bytes.Buffer
	d.Log = slog.New(slog.NewTextHandler(&log, nil))
	set := sets.sets["set-7"]
	// Listed as drained for the relay, the set gets no second step in a
	// pass.
	sets.listed = []v1alpha1.SetAuthority{{Spec: registered(5, 4)}}
	sets.listed[0].Spec.Drained = true
	for _, missing := range []bool{true, true, false, true} {
		sets.sets = map[string]*v1alpha1.SetAuthority{"set-7": set}
		if missing {
			sets.sets = nil
		}
		d.sync(t.Context(), 5)
	}
	if n := strings.Count(log.String(), `setauthorities.dra.voip \"set-7\" not found`); n != 2 {
		t.Errorf("log after four passes %q, want set-7 not found twice", log.String())
	}
}

// A request is refused when its relay is not managed or is gone, and a
// refused request is left alone.
func TestDrainRefused(t *testing.T) {
	other := runningPod()
	other.UID = "99999999-2222-4333-8444-555555555555"
	for _, c := range []struct {
		name, ns, uid, reason string
		pod                   *corev1.Pod
	}{
		{name: "not managed", ns: "kube-system", uid: podUID, reason: "NotManaged", pod: runningPod()},
		{name: "no Pod", ns: "voip-ns1", uid: podUID, reason: "TargetGone"},
		{name: "a new Pod of the name", ns: "voip-ns1", uid: podUID, reason: "TargetGone", pod: other},
		{name: "no UID", ns: "voip-ns1", reason: "TargetGone", pod: runningPod()},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, epochs, sets := newDrainer("Registrable", nil)
			reqs.items[0].Spec.Target.Relay.Namespace, reqs.items[0].Spec.Target.Relay.UID = c.ns, c.uid
			epochs.items = nil
			d.Pods = fake.NewClientset().CoreV1()
			if c.pod != nil {
				d.Pods = fake.NewClientset(c.pod).CoreV1()
			}
			d.sync(t.Context(), 5)
			want := "Refused=True " + c.reason
			if got := conditions(reqs); got != want || len(sets.writes) > 0 {
				t.Errorf("conditions %q, set writes %+v; want %q and none", got, sets.writes, want)
			}
			// A RelayEpoch that shows up later does not reopen the request.
			epochs.items = []v1alpha1.RelayEpoch{relayEpoch("Registrable")}
			d.sync(t.Context(), 5)
			if got := conditions(reqs); got != want {
				t.Errorf("conditions %q after the RelayEpoch, want %q", got, want)
			}
		})
	}
}

// A request for a relay that has no RelayEpoch yet waits for it, and is
// refused once the Pod is gone without one.
func TestDrainWaitsForEpoch(t *testing.T) {
	const waits = "Accepted=False NoRelayEpoch"
	for _, c := range []struct {
		name, want string
		then       func(*Drainer, *fakeEpochs)
	}{
		{"the RelayEpoch is there", "Accepted=True RelayEpochFound", func(_ *Drainer, f *fakeEpochs) {
			f.items = []v1alpha1.RelayEpoch{relayEpoch("Registrable")}
		}},
		{"the Pod is gone", waits + ", Refused=True TargetGone", func(d *Drainer, _ *fakeEpochs) { d.Pods = fake.NewClientset().CoreV1() }},
	} {
		d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 4) })
		epochs.items = nil
		d.sync(t.Context(), 5)
		if got := conditions(reqs); got != waits || len(sets.writes) > 0 {
			t.Errorf("%s: before, conditions %q, set writes %+v; want %q and none", c.name, got, sets.writes, waits)
		}
		c.then(d, epochs)
		d.sync(t.Context(), 5)
		if got, drains := conditions(reqs), len(sets.writes) == 1; got != c.want || drains != (len(epochs.items) > 0) {
			t.Errorf("%s: conditions %q, set writes %+v; want %q", c.name, got, sets.writes, c.want)
		}
	}
}

// nodeDrainer has a request to drain worker-a, which is cordoned or not,
// and relays there whose RelayEpochs are in phases, re-1 on set 7.
func nodeDrainer(cordoned bool, phases ...string) (*Drainer, *fakeRequests, *fakeEpochs, *fakeSets) {
	d, reqs, epochs, sets := newDrainer(phases[0], func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 4)
		s.Candidate = true
	})
	reqs.items[0].Spec.Target = v1alpha1.DrainTarget{Node: "worker-a"}
	for _, p := range phases[1:] {
		epochs.items = append(epochs.items, unregistered(len(epochs.items)+1, "worker-a", p))
	}
	node := workerA(corev1.ConditionTrue)
	node.Spec.Unschedulable = cordoned
	d.Nodes = fake.NewClientset(node).CoreV1()
	return d, reqs, epochs, sets
}

// unregistered is RelayEpoch re-n of another relay on node, in phase.
func unregistered(n int, node, phase string) v1alpha1.RelayEpoch {
	re := relayEpoch(phase)
	re.Name, re.Spec.Node, re.Spec.SetID = fmt.Sprintf("re-%d", n), node, 7
	re.Spec.PodUID, re.Spec.ClaimUID = re.Name, re.Name
	return re
}

// drained lists the RelayEpochs whose spec.drain is requested.
func drained(f *fakeEpochs) string {
	var s []string
	for _, re := range f.items {
		if re.Spec.Drain.Requested {
			s = append(s, re.Name)
		}
	}
	return strings.Join(s, " ")
}

// A request for a node drains every relay there in the order of a
// relay's request, also one that starts later or after the node was
// deleted, and leaves the other nodes' relays alone.
func TestDrainNode(t *testing.T) {
	d, reqs, epochs, sets := nodeDrainer(false, "Registrable", "Draining")
	epochs.items = append(epochs.items, unregistered(3, "worker-b", "Draining"))
	steps := []struct {
		name, drained, conds string
		before               func()
	}{
		{name: "set 7 out first", drained: "re-2", conds: "Draining=False DrainRequested"},
		{name: "after the ACK, with a later relay", drained: "re-1 re-2 re-4", conds: "Draining=True DrainRequested", before: func() {
			sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Matched"}
			epochs.items = append(epochs.items, unregistered(4, "worker-a", "Draining"))
		}},
		{name: "the node deleted", drained: "re-1 re-2 re-4 re-5", conds: "Draining=True DrainRequested", before: func() {
			d.Nodes = fake.NewClientset().CoreV1()
			epochs.items = append(epochs.items, unregistered(5, "worker-a", "Draining"))
		}},
	}
	for _, c := range steps {
		if c.before != nil {
			c.before()
		}
		d.sync(t.Context(), 5)
		want := "Accepted=True NodeFound, NodeNotCordoned=True Schedulable, " + c.conds
		if got := conditions(reqs); got != want || drained(epochs) != c.drained || len(sets.writes) != 1 {
			t.Fatalf("%s: conditions %q, drained %q, set writes %+v; want %q, %q and one write", c.name, got, drained(epochs), sets.writes, want, c.drained)
		}
	}
	if got, want := reqs.items[0].Status.Conditions[2].Message, "4 of 4 relays on node worker-a drain"; got != want {
		t.Errorf("Draining says %q, want %q", got, want)
	}
}

// A node's request tells whether the node is cordoned, counts the relays
// that have not ended, and is refused when there is no such node.
func TestDrainNodeConditions(t *testing.T) {
	for _, c := range []struct {
		name, conds, message string
		cordoned, noNode     bool
	}{
		{name: "cordoned", cordoned: true, conds: "Accepted=True NodeFound, NodeNotCordoned=False Cordoned, Draining=False DrainRequested",
			message: "0 of 1 relays on node worker-a drain"},
		{name: "not cordoned", conds: "Accepted=True NodeFound, NodeNotCordoned=True Schedulable, Draining=False DrainRequested",
			message: "0 of 1 relays on node worker-a drain"},
		{name: "no node", noNode: true, conds: "Refused=True TargetGone", message: "no node worker-a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Its report may still be contradicted, so DrainComplete counts.
			d, reqs, epochs, _ := nodeDrainer(c.cordoned, "Ended", "Quarantined", "DrainComplete")
			if c.noNode {
				d.Nodes = fake.NewClientset().CoreV1()
			}
			d.sync(t.Context(), 5)
			conds := reqs.items[0].Status.Conditions
			if got := conditions(reqs); got != c.conds || conds[len(conds)-1].Message != c.message || drained(epochs) != "" {
				t.Errorf("conditions %q, last %q, drained %q; want %q, %q and none", got, conds[len(conds)-1].Message, drained(epochs), c.conds, c.message)
			}
		})
	}
}

// A node's request with no relay that has not ended is not draining,
// and still says when the node is cordoned.
func TestDrainNodeNoRelays(t *testing.T) {
	d, reqs, _, _ := nodeDrainer(false, "Ended", "Quarantined")
	for _, c := range []struct {
		cordoned bool
		cond     string
	}{{false, "NodeNotCordoned=True Schedulable"}, {true, "NodeNotCordoned=False Cordoned"}} {
		node := workerA(corev1.ConditionTrue)
		node.Spec.Unschedulable = c.cordoned
		d.Nodes = fake.NewClientset(node).CoreV1()
		d.sync(t.Context(), 5)
		conds := reqs.items[0].Status.Conditions
		want := "Accepted=True NodeFound, " + c.cond + ", Draining=False NoRelays"
		if got, msg := conditions(reqs), conds[len(conds)-1].Message; got != want || msg != "no relay runs on node worker-a" {
			t.Errorf("conditions %q, last %q; want %q, %q", got, msg, want, "no relay runs on node worker-a")
		}
	}
}

// A node's request that reports its relays as draining goes on doing so
// while a relay's set cannot be read.
func TestDrainNodeSetUnread(t *testing.T) {
	d, reqs, epochs, sets := nodeDrainer(true, "Draining")
	epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	sets.sets["set-7"].Spec.Candidate = false
	failing := &failingSets{fakeSets: sets}
	d.Sets = failing
	for _, err := range []error{nil, errors.New("etcdserver: request timed out"), nil} {
		failing.err = err
		d.sync(t.Context(), 5)
		want := "Accepted=True NodeFound, NodeNotCordoned=False Cordoned, Draining=True DrainRequested"
		if got := conditions(reqs); got != want {
			t.Errorf("set read with %v: conditions %q, want %q", err, got, want)
		}
	}
	// A later relay whose set cannot be read was not asked to drain.
	later := unregistered(2, "worker-a", "Draining")
	later.Spec.SetID = 8
	epochs.items = append(epochs.items, later)
	failing.err, failing.only = errors.New("etcdserver: request timed out"), "set-8"
	d.sync(t.Context(), 5)
	conds := reqs.items[0].Status.Conditions
	if got := conds[len(conds)-1]; got.Status != metav1.ConditionFalse || got.Message != "1 of 2 relays on node worker-a drain" {
		t.Errorf("with a later relay: %s=%s %q, want 1 of 2", got.Type, got.Status, got.Message)
	}
}

// A deposed leader does not take the set of a relay asked to drain out of
// the candidates, nor report the drain, once the set has a newer term.
func TestDrainAskedDeposed(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(6, 4)
		s.Candidate = true
	})
	epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	d.sync(t.Context(), 5)
	if got, want := conditions(reqs), "Accepted=True RelayEpochFound"; got != want || len(sets.writes) != 0 {
		t.Errorf("conditions %q, set writes %+v; want %q and none", got, sets.writes, want)
	}
}

// A node's request whose Node cannot be read gets no condition, and
// nothing on the node is drained for it.
func TestDrainNodeUnread(t *testing.T) {
	d, reqs, epochs, sets := nodeDrainer(false, "Registrable", "Draining")
	kc := fake.NewClientset()
	kc.PrependReactor("get", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("etcd is down")
	})
	d.Nodes = kc.CoreV1()
	d.sync(t.Context(), 5)
	if got := conditions(reqs); got != "" || len(sets.writes) > 0 || drained(epochs) != "" {
		t.Errorf("conditions %q, set writes %+v, drained %q; want none", got, sets.writes, drained(epochs))
	}
}

// The error of a relay on a request's node is logged once in a pass.
func TestDrainNodeLogsOnce(t *testing.T) {
	d, _, _, sets := nodeDrainer(true, "Registrable")
	var log bytes.Buffer
	d.Log = slog.New(slog.NewTextHandler(&log, nil))
	// The set is listed as drained for the relay, and gone when read.
	sets.listed = []v1alpha1.SetAuthority{*sets.sets["set-7"]}
	sets.listed[0].Spec.Drained = true
	sets.sets = nil
	d.sync(t.Context(), 5)
	if n := strings.Count(log.String(), `setauthorities.dra.voip \"set-7\" not found`); n != 1 {
		t.Errorf("log after a pass %q, want set-7 not found once", log.String())
	}
}

// Once the relay drains, each increase of endCalls raises that of its
// set, whatever the set has, with the leader's term, but not that of a set
// that is a candidate or holds another claim or epoch.
func TestDrainEndCalls(t *testing.T) {
	out := func(term, revision, endCalls int64) v1alpha1.SetAuthoritySpec {
		s := registered(term, revision)
		s.Drained, s.EndCalls = true, endCalls
		return s
	}
	candidate := registered(5, 5)
	candidate.Candidate = true
	epoch2, claim2 := out(5, 5, 0), out(5, 5, 0)
	epoch2.Epoch, claim2.ClaimUID = strings.Repeat("2", 32), "claim-2"
	for _, c := range []struct {
		name   string
		set    v1alpha1.SetAuthoritySpec
		asks   []int64
		before int64 // what an earlier pass recorded for the set
		writes []v1alpha1.SetAuthoritySpec
	}{
		{name: "each increase once", set: out(5, 5, 0), asks: []int64{0, 1, 1, 2}, writes: []v1alpha1.SetAuthoritySpec{out(5, 6, 1), out(5, 7, 2)}},
		// The executor refuses term 4, so its endCalls never applied.
		{name: "written by a deposed leader", set: out(4, 6, 1), before: 1, asks: []int64{1, 1}, writes: []v1alpha1.SetAuthoritySpec{out(5, 7, 1)}},
		{name: "another request asked for as many", set: out(5, 6, 1), asks: []int64{1, 1}, writes: []v1alpha1.SetAuthoritySpec{out(5, 7, 2)}},
		{name: "another request asked for more", set: out(5, 6, 2), asks: []int64{1, 1}, writes: []v1alpha1.SetAuthoritySpec{out(5, 7, 3)}},
		{name: "another request asked after it", set: out(5, 6, 2), before: 1, asks: []int64{1}},
		{name: "after it, by a deposed leader", set: out(4, 6, 2), before: 1, asks: []int64{1}, writes: []v1alpha1.SetAuthoritySpec{out(5, 7, 2)}},
		{name: "written by a newer leader", set: out(6, 6, 0), asks: []int64{1}},
		// A request that asks no end of calls writes no set.
		{name: "none asked, set of a deposed leader", set: out(4, 6, 0), asks: []int64{0}},
		{name: "a candidate", set: candidate, asks: []int64{1, 1}, writes: []v1alpha1.SetAuthoritySpec{out(5, 6, 0), out(5, 7, 1)}},
		{name: "the set of another epoch", set: epoch2, asks: []int64{1}},
		{name: "the set of another claim", set: claim2, asks: []int64{1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, epochs, sets := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) { *s = c.set })
			drain := v1alpha1.Drain{Requested: true, Deadline: "2026-12-14T20:00:00Z"}
			epochs.items[0].Spec.Drain = drain
			if c.before > 0 {
				reqs.items[0].Status = asked(c.before)
			}
			for _, n := range c.asks {
				reqs.items[0].Spec.EndCalls = n
				d.sync(t.Context(), 5)
			}
			if got := epochs.items[0].Spec.Drain; !slices.Equal(sets.writes, c.writes) || got != drain {
				t.Errorf("set writes %+v, spec.drain %+v; want %+v and %+v", sets.writes, got, c.writes, drain)
			}
		})
	}
}

// An end of calls is recorded in the request before it goes to the set, so
// each goes there once, also when a write fails or the CRD of the release
// before drops the record.
func TestDrainEndCallsOnce(t *testing.T) {
	for _, c := range []struct {
		name   string
		fail   func(*fakeRequests, *fakeSets)
		writes []int64 // of endCalls, after each pass
	}{
		{"status not written", func(f *fakeRequests, _ *fakeSets) { f.statusErrs = 1 }, []int64{0, 1, 1}},
		{"status not kept", func(f *fakeRequests, _ *fakeSets) { f.oldCRD = true }, []int64{0, 1, 1}},
		{"set not written", func(_ *fakeRequests, s *fakeSets) {
			s.before = func(sa *v1alpha1.SetAuthority) { sa.ResourceVersion += "1" }
		}, []int64{0, 1, 1}},
	} {
		d, reqs, epochs, sets := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 6) })
		epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2999-12-14T20:00:00Z"}
		d.sync(t.Context(), 5)
		reqs.items[0].Spec.EndCalls = 1
		c.fail(reqs, sets)
		for i, want := range c.writes {
			d.sync(t.Context(), 5)
			if got := sets.sets["set-7"].Spec.EndCalls; got != want || int64(len(sets.writes)) != want {
				t.Errorf("%s, pass %d: endCalls %d after %d writes, want %d", c.name, i+1, got, len(sets.writes), want)
			}
			reqs.oldCRD = false
		}
	}

	// A set that is not there yet starts from 0.
	d, reqs, _, sets := newDrainer("Draining", nil)
	delete(sets.sets, "set-7")
	reqs.items[0].Spec.EndCalls = 1
	d.sync(t.Context(), 5)
	if got := reqs.items[0].Status.Relays; !slices.Equal(got, asked(1).Relays) {
		t.Errorf("no set: recorded %+v, want %+v", got, asked(1).Relays)
	}
}

// drainingNode has a request to drain worker-a, where re-1 on set 7 and
// re-2 on set 8 drain.
func drainingNode() (*Drainer, *fakeRequests, *fakeEpochs, *fakeSets) {
	d, reqs, epochs, sets := nodeDrainer(true, "Draining", "Draining")
	for i := range epochs.items {
		epochs.items[i].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2999-12-14T20:00:00Z"}
	}
	sets.sets["set-7"].Spec.Candidate = false
	re2 := &epochs.items[1].Spec
	re2.Block, re2.SetID = "ep-8", 8
	set8 := registered(5, 1)
	set8.SetID, set8.ClaimUID = 8, re2.ClaimUID
	sets.sets["set-8"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8", ResourceVersion: "1"}, Spec: set8}
	owners := ownedBy("worker-a")
	owners.items[0].Spec.Blocks = append(owners.items[0].Spec.Blocks, v1alpha1.BlockEntry{Name: "ep-8", KamailioSetID: 8})
	d.Owners = owners
	return d, reqs, epochs, sets
}

// Each end-calls of a node's request ends the calls of the relays that are
// there then, and not those of one that starts later.
func TestDrainNodeEndCallsLater(t *testing.T) {
	d, reqs, epochs, sets := drainingNode()
	later := epochs.items[1]
	epochs.items = epochs.items[:1]
	for i, want := range [][2]int64{{1, 0}, {2, 1}} {
		reqs.items[0].Spec.EndCalls++
		d.sync(t.Context(), 5)
		if i == 0 {
			epochs.items = append(epochs.items, later)
		}
		d.sync(t.Context(), 5)
		if got := [2]int64{sets.sets["set-7"].Spec.EndCalls, sets.sets["set-8"].Spec.EndCalls}; got != want {
			t.Errorf("end-calls %d: endCalls of the sets %v, want %v", i+1, got, want)
		}
	}
}

// A node's request that asked to end calls sums up what the executor
// reported of each relay, keeps a result once it is there, and records an
// Event about each. A relay that ended with no report is not waited for.
func TestDrainNodeCallsEnded(t *testing.T) {
	d, reqs, epochs, sets := drainingNode()
	events := notes(d)
	report := func(id string, st v1alpha1.EndCallsStatus) {
		st.Epoch = epoch
		sets.sets["set-"+id].Status.EndCalls = st
	}
	for _, c := range []struct {
		name   string
		before func()
		want   string // status, reason and message of CallsEnded
		events int    // so far
	}{
		// Set 8 still has the report of the relay before.
		{"asked", func() {
			reqs.items[0].Spec.EndCalls = 1
			sets.sets["set-8"].Status.EndCalls = v1alpha1.EndCallsStatus{EndCalls: 1, Epoch: strings.Repeat("2", 32), Result: "Done", Ended: 5}
		},
			"Unknown InProgress: end of calls of 2 relays on node worker-a: 0 done, 2 in progress; 0 calls ended, 0 up, 0 callers not told", 0},
		{"one done", func() {
			report("7", v1alpha1.EndCallsStatus{EndCalls: 1, Result: "Done", Ended: 2})
			report("8", v1alpha1.EndCallsStatus{EndCalls: 1, Result: "InProgress", Accepted: 1, Establishing: 1, Established: 1, Early: 1})
		}, "Unknown InProgress: end of calls of 2 relays on node worker-a: 1 done, 1 in progress; 2 calls ended, 4 up, 0 callers not told", 1},
		// Another request asked for re-1 again.
		{"one incomplete", func() {
			report("7", v1alpha1.EndCallsStatus{EndCalls: 2, Result: "InProgress"})
			report("8", v1alpha1.EndCallsStatus{EndCalls: 1, Result: "Incomplete", Reason: "TimedOut", Ended: 1, Established: 3, CallerNotTold: 1})
		}, "False Incomplete: end of calls of 2 relays on node worker-a: 1 done, 0 in progress; 3 calls ended, 3 up, 1 callers not told", 2},
		{"asked again", func() { reqs.items[0].Spec.EndCalls = 2 },
			"Unknown InProgress: end of calls of 2 relays on node worker-a: 0 done, 2 in progress; 0 calls ended, 0 up, 0 callers not told", 2},
		{"superseded, and ended with no report", func() {
			report("7", v1alpha1.EndCallsStatus{EndCalls: 2, Result: "InProgress"})
			d.sync(t.Context(), 5)
			report("7", v1alpha1.EndCallsStatus{EndCalls: 3, Result: "InProgress"})
			epochs.items[1].Status.Node.Phase = "Ended"
		}, "False Incomplete: end of calls of 2 relays on node worker-a: 0 done, 0 in progress; 0 calls ended, 0 up, 0 callers not told", 2},
		{"a relay ended first", func() {
			reqs.items[0].Spec.EndCalls = 3
			d.sync(t.Context(), 5)
			report("7", v1alpha1.EndCallsStatus{EndCalls: 3, Result: "InProgress"})
			d.sync(t.Context(), 5)
			epochs.items[0].Status.Node.Phase = "Ended"
		}, "Unknown InProgress: end of calls of 1 relays on node worker-a: 0 done, 1 in progress; 0 calls ended, 0 up, 0 callers not told", 2},
		{"then done", func() { report("7", v1alpha1.EndCallsStatus{EndCalls: 3, Result: "Done", Ended: 1}) },
			"True Done: end of calls of 1 relays on node worker-a: 1 done, 0 in progress; 1 calls ended, 0 up, 0 callers not told", 3},
		{"asked again with no relay left", func() { reqs.items[0].Spec.EndCalls = 4 },
			"False NoRelays: end of calls of 0 relays on node worker-a: 0 done, 0 in progress; 0 calls ended, 0 up, 0 callers not told", 3},
	} {
		c.before()
		for range 2 {
			d.sync(t.Context(), 5)
		}
		got := "none"
		if cond := meta.FindStatusCondition(reqs.items[0].Status.Conditions, condCallsEnded); cond != nil {
			got = fmt.Sprintf("%s %s: %s", cond.Status, cond.Reason, cond.Message)
		}
		if got != c.want || len(*events) != c.events {
			t.Errorf("%s: CallsEnded %q, Events %q; want %q and %d", c.name, got, *events, c.want, c.events)
		}
	}

	d, reqs, _, _ = drainingNode()
	d.Owners = ownedBy("worker-a", "worker-b")
	reqs.items[0].Spec.EndCalls = 1
	d.sync(t.Context(), 5)
	if got := conditions(reqs); strings.Contains(got, "CallsEnded") {
		t.Errorf("not the owner: conditions %q, want no CallsEnded", got)
	}
}

// When a relay's and its node's request ask for an end of calls before the
// executor reports the first, that one is superseded and the other done.
func TestDrainTwoEndCalls(t *testing.T) {
	const at = "2026-12-30T12:00:00Z"
	for _, first := range []string{"node", "relay"} {
		d, reqs, epochs, sets := drainingNode()
		epochs.items = epochs.items[:1]
		relay := reqs.items[0]
		relay.Name, relay.Spec.Target = "rd-2", v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "voip-ns1", Name: "relay-1", UID: podUID}}
		reqs.items = append(reqs.items, relay)
		want := []string{"CallsEnded=False Incomplete", "CallsEnded=True Done"}
		if first == "relay" {
			slices.Reverse(reqs.items)
			want[0] = "CallsEnded=False Superseded"
		}
		for i := range reqs.items {
			reqs.items[i].Spec.EndCalls = 1
		}
		d.sync(t.Context(), 5)
		sets.sets["set-7"].Status.EndCalls = v1alpha1.EndCallsStatus{EndCalls: 2, Epoch: epoch, Result: "Done", Ended: 2, Time: at}
		d.sync(t.Context(), 5)
		for i, rd := range reqs.items {
			if got := conditions(&fakeRequests{items: []v1alpha1.RelayDrain{rd}}); !strings.Contains(got, want[i]) {
				t.Errorf("%s first, request %d: conditions %q, want %s", first, i+1, got, want[i])
			}
		}
		// The CRD wants a whole report.
		whole := v1alpha1.EndCallsStatus{EndCalls: 1, Epoch: epoch, Result: "Superseded", Time: at}
		if got := reqs.items[0].Status.Relays[0].Report; first == "node" && got != whole {
			t.Errorf("node first: report %+v, want %+v", got, whole)
		}
	}
}

// A request that asked to end the relay's calls says what the executor
// last reported for it, also when only that changed, when the relay ended
// before the request read the report, and whatever the set's spec; it
// says NotReported for an end of calls of another epoch or none reported,
// and once it asks for more than the report covers, and Superseded when a
// later one takes the place of its own.
func TestDrainCallsEnded(t *testing.T) {
	inProgress := v1alpha1.EndCallsStatus{EndCalls: 1, Result: "InProgress", Established: 2}
	done := v1alpha1.EndCallsStatus{EndCalls: 1, Result: "Done", Ended: 2}
	doneEvent := []string{"CallsEnded: RelayEpoch re-1: the administrator's end of calls is Done, 2 calls ended"}
	for _, c := range []struct {
		name, want, phase, message string
		reports                    []v1alpha1.EndCallsStatus
		events                     []string
		spec                       func(*v1alpha1.SetAuthoritySpec)
		raise                      bool  // ask for one more after the reports
		raiseLost                  int64 // and lose the condition of that raise, then report this one done
		edit                       bool  // change the request's spec after the reports
		gone                       bool  // the set is deleted before the reports
		goneAfter                  bool  // the set is deleted after the reports
		moved                      bool  // the block has another owner after the reports
		noEndCalls                 bool  // the request asks for no end of calls
		old                        bool  // the release before accepted the request
	}{
		{name: "in progress", reports: []v1alpha1.EndCallsStatus{inProgress}, want: "CallsEnded=Unknown InProgress"},
		{name: "then done", reports: []v1alpha1.EndCallsStatus{inProgress, done}, want: "CallsEnded=True Done", events: doneEvent},
		{name: "timed out", reports: []v1alpha1.EndCallsStatus{{EndCalls: 1, Result: "Incomplete", Reason: "TimedOut", Ended: 1, Established: 1, Early: 2,
			CallerNotTold: 4}}, want: "CallsEnded=False TimedOut", message: "end of calls 1: 1 calls of RelayEpoch re-1 ended, 3 up, 4 callers not told",
			events: []string{"CallsEnded: RelayEpoch re-1: the administrator's end of calls is TimedOut, 1 calls ended"}},
		{name: "none reported", reports: []v1alpha1.EndCallsStatus{{}}, want: "CallsEnded=Unknown NotReported"},
		{name: "another epoch", reports: []v1alpha1.EndCallsStatus{{EndCalls: 1, Epoch: strings.Repeat("2", 32), Result: "Done"}},
			want: "CallsEnded=Unknown NotReported"},
		{name: "ended before the first report, then done", phase: "Ended", reports: []v1alpha1.EndCallsStatus{{}, done},
			want: "CallsEnded=True Done", events: doneEvent},
		{name: "ended before the set was written", phase: "Ended", spec: func(s *v1alpha1.SetAuthoritySpec) { s.EndCalls = 0 },
			reports: []v1alpha1.EndCallsStatus{{}}, want: "CallsEnded=False NotReported", message: "RelayEpoch re-1 ended without a report of end of calls 1"},
		{name: "ended, the set at its next epoch", phase: "Ended", spec: func(s *v1alpha1.SetAuthoritySpec) { s.Epoch = strings.Repeat("2", 32) },
			reports: []v1alpha1.EndCallsStatus{{}}, want: "CallsEnded=False NotReported"},
		{name: "ended, the set of another claim", phase: "Ended", spec: func(s *v1alpha1.SetAuthoritySpec) { s.ClaimUID = "claim-uid-2" },
			reports: []v1alpha1.EndCallsStatus{{}}, want: "CallsEnded=False NotReported"},
		{name: "asked for more", reports: []v1alpha1.EndCallsStatus{done}, raise: true, want: "CallsEnded=Unknown NotReported", events: doneEvent},
		{name: "ended first", phase: "Ended", reports: []v1alpha1.EndCallsStatus{done}, want: "CallsEnded=True Done", events: doneEvent},
		{name: "quarantined first", phase: "Quarantined", reports: []v1alpha1.EndCallsStatus{done}, want: "CallsEnded=True Done", events: doneEvent},
		{name: "ended while in progress, then done", phase: "Ended", reports: []v1alpha1.EndCallsStatus{inProgress, done},
			want: "CallsEnded=True Done", events: doneEvent},
		{name: "a newer leader's set", spec: func(s *v1alpha1.SetAuthoritySpec) { s.Term = 6 }, reports: []v1alpha1.EndCallsStatus{done},
			want: "CallsEnded=True Done", events: doneEvent},
		{name: "a candidate set", spec: func(s *v1alpha1.SetAuthoritySpec) { s.Candidate = true }, reports: []v1alpha1.EndCallsStatus{done},
			want: "CallsEnded=True Done", events: doneEvent},
		// A deleted set has no report; the drain still completes.
		// The stored Done is of end of calls 1: the Done of 2 is news.
		{name: "asked for more, its status write lost, then done", reports: []v1alpha1.EndCallsStatus{done}, raiseLost: 2,
			want: "CallsEnded=True Done", events: []string{doneEvent[0], doneEvent[0]}},
		{name: "asked for more, then a later report", reports: []v1alpha1.EndCallsStatus{done}, raiseLost: 3, want: "CallsEnded=False Superseded",
			message: "RelayEpoch re-1: another request's later end of calls came before the result of end of calls 2", events: doneEvent},
		{name: "a failure with another reason", reports: []v1alpha1.EndCallsStatus{
			{EndCalls: 1, Result: "Incomplete", Reason: "KamailioRestart", Ended: 1},
			{EndCalls: 1, Result: "Incomplete", Reason: "TimedOut", Ended: 1}}, want: "CallsEnded=False TimedOut",
			events: []string{"CallsEnded: RelayEpoch re-1: the administrator's end of calls is KamailioRestart, 1 calls ended",
				"CallsEnded: RelayEpoch re-1: the administrator's end of calls is TimedOut, 1 calls ended"}},
		{name: "ended, the set gone", phase: "Ended", gone: true, reports: []v1alpha1.EndCallsStatus{done}, want: "Completed=True PlannedEnd"},
		{name: "a spec edit after done", reports: []v1alpha1.EndCallsStatus{done}, edit: true, want: "CallsEnded=True Done", events: doneEvent},
		// A later end of calls than the request asks for is not its report.
		{name: "a later report", reports: []v1alpha1.EndCallsStatus{{EndCalls: 2, Result: "Done", Ended: 2}}, want: "CallsEnded=False Superseded"},
		{name: "a later report, ended first", phase: "Ended", reports: []v1alpha1.EndCallsStatus{{EndCalls: 2, Result: "Done", Ended: 2}},
			want: "CallsEnded=False Superseded"},
		{name: "a later report while in progress", reports: []v1alpha1.EndCallsStatus{inProgress, {EndCalls: 2, Result: "InProgress"}},
			want: "CallsEnded=False Superseded", message: "RelayEpoch re-1: another request's later end of calls came before the result of end of calls 1"},
		{name: "a later report after done", reports: []v1alpha1.EndCallsStatus{done, {EndCalls: 2, Result: "InProgress"}},
			want: "CallsEnded=True Done", events: doneEvent},
		{name: "asked before an upgrade, ended first", phase: "Ended", old: true, reports: []v1alpha1.EndCallsStatus{inProgress, done},
			want: "CallsEnded=True Done", events: doneEvent},
		{name: "ended, no end of calls asked", phase: "Ended", noEndCalls: true, reports: []v1alpha1.EndCallsStatus{done},
			want: "Completed=True PlannedEnd"},
		{name: "ended, not reported, then the set gone", phase: "Ended", goneAfter: true, reports: []v1alpha1.EndCallsStatus{{}},
			want: "CallsEnded=False NotReported"},
		{name: "ended in progress, then the set gone", phase: "Ended", goneAfter: true, reports: []v1alpha1.EndCallsStatus{inProgress},
			want: "CallsEnded=False NotReported"},
		{name: "ended, not reported, then another owner", phase: "Ended", moved: true, reports: []v1alpha1.EndCallsStatus{{}},
			want: "CallsEnded=False NotReported"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, epochs, sets := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
				*s = registered(5, 6)
				s.Drained, s.EndCalls = true, 1
				if c.spec != nil {
					c.spec(s)
				}
			})
			epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2999-12-14T20:00:00Z"}
			if !c.noEndCalls {
				reqs.items[0].Spec.EndCalls, reqs.items[0].Status = 1, asked(1)
			}
			if c.old {
				reqs.items[0].Status = v1alpha1.RelayDrainStatus{Conditions: []metav1.Condition{{Type: condCallsEnded, Status: metav1.ConditionUnknown, Reason: "NotReported"}}}
			}
			events := notes(d)
			for _, st := range c.reports {
				st.Epoch = cmp.Or(st.Epoch, epochs.items[0].Spec.Epoch)
				sets.sets["set-7"].Status.EndCalls = st
				if c.gone {
					delete(sets.sets, "set-7")
				}
				if c.phase != "" {
					epochs.items[0].Status.Node = v1alpha1.RelayNodeStatus{Phase: c.phase, EndReason: "PlannedEnd"}
				}
				// A pass more with the same report adds no Event.
				d.sync(t.Context(), 5)
				d.sync(t.Context(), 5)
			}
			if c.goneAfter {
				delete(sets.sets, "set-7")
			}
			if c.moved {
				d.Owners = ownedBy("worker-a", "worker-b")
			}
			if c.goneAfter || c.moved {
				d.sync(t.Context(), 5)
			}
			if c.raise || c.raiseLost > 0 {
				reqs.items[0].Spec.EndCalls = 2
				conds := reqs.items[0].Status.Conditions
				d.sync(t.Context(), 5)
				if c.raiseLost > 0 {
					reqs.items[0].Status.Conditions = conds
				}
			}
			if c.raiseLost > 0 {
				sets.sets["set-7"].Status.EndCalls = v1alpha1.EndCallsStatus{EndCalls: c.raiseLost, Result: "Done", Ended: 2, Epoch: epochs.items[0].Spec.Epoch}
				d.sync(t.Context(), 5)
				d.sync(t.Context(), 5)
			}
			if c.edit {
				reqs.items[0].Spec.Force = true
				reqs.items[0].Generation++
				d.sync(t.Context(), 5)
			}
			got := conditions(reqs)
			if !strings.HasPrefix(c.want, "CallsEnded") && strings.Contains(got, "CallsEnded") || !strings.Contains(got, c.want) {
				t.Errorf("conditions %q, want %q", got, cmp.Or(c.want, "no CallsEnded"))
			}
			if cond := meta.FindStatusCondition(reqs.items[0].Status.Conditions, "CallsEnded"); c.message != "" && (cond == nil || cond.Message != c.message) {
				t.Errorf("CallsEnded %+v, want the message %q", cond, c.message)
			}
			if !slices.Equal(*events, c.events) {
				t.Errorf("Events %q, want %q", *events, c.events)
			}
		})
	}
}

// A node that creates its deleted RelayEpoch again leaves spec.drain empty.
func TestDrainEpochCreatedAgain(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 6)
		s.Drained, s.EndCalls = true, 1
	})
	epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2999-12-14T20:00:00Z"}
	reqs.items[0].Spec.EndCalls, reqs.items[0].Status = 1, asked(1)
	st := &sets.sets["set-7"].Status
	st.Term, st.Revision, st.ReadBack = 5, 6, "Matched"
	st.EndCalls = v1alpha1.EndCallsStatus{EndCalls: 1, Epoch: epoch, Result: "InProgress", Established: 2}
	d.sync(t.Context(), 5)
	epochs.items = nil
	d.sync(t.Context(), 5)
	if got := conditions(reqs); !strings.Contains(got, "Completed=Unknown RelayEpochGone") || !strings.Contains(got, "CallsEnded=Unknown InProgress") {
		t.Fatalf("conditions %q", got)
	}
	epochs.items = []v1alpha1.RelayEpoch{relayEpoch("Registrable")}
	for range 3 {
		d.sync(t.Context(), 5)
	}
	if !epochs.items[0].Spec.Drain.Requested {
		t.Errorf("no drain requested of the new RelayEpoch, conditions %q", conditions(reqs))
	}
}

// A request whose relay has not drained by spec.drain's deadline says so
// from the deadline on, and not before; one whose node reported the drain
// complete does not.
func TestDrainDeadlineReached(t *testing.T) {
	complete, reqs, epochs, _ := newDrainer("DrainComplete", nil)
	epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2026-12-14T20:00:00Z"}
	complete.sync(t.Context(), 5)
	if got := conditions(reqs); strings.Contains(got, "DeadlineReached") {
		t.Errorf("drain complete past the deadline: conditions %q, want no DeadlineReached", got)
	}
	synctest.Test(t, func(t *testing.T) {
		d, reqs, epochs, _ := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 6)
			s.Drained = true
		})
		events := notes(d)
		deadline := time.Now().Add(time.Hour).UTC()
		epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: deadline.Format(time.RFC3339)}
		for _, c := range []struct {
			at   time.Duration // from now
			want bool
		}{{time.Hour - time.Second, false}, {time.Hour, true}, {time.Hour + time.Second, true}} {
			time.Sleep(time.Until(deadline.Add(c.at - time.Hour)))
			d.sync(t.Context(), 5)
			if got := strings.Contains(conditions(reqs), "DeadlineReached=True DeadlinePassed"); got != c.want {
				t.Errorf("%v on, the deadline at 1h: conditions %q, want DeadlineReached %t", c.at, conditions(reqs), c.want)
			}
			if got := len(*events) == 1; got != c.want {
				t.Errorf("%v on, the deadline at 1h: Events %q, want one %t", c.at, *events, c.want)
			}
		}
		// A spec edit changes the condition's generation only.
		reqs.items[0].Spec.Force = true
		reqs.items[0].Generation++
		d.sync(t.Context(), 5)
		// After a restart the condition says that the Event was recorded.
		d.late = nil
		d.sync(t.Context(), 5)
		want := []string{"re-1 DrainDeadlineReached: RelayEpoch re-1 did not drain by " + deadline.Format(time.RFC3339)}
		if !slices.Equal(*events, want) {
			t.Errorf("Events %q, want %q", *events, want)
		}
	})
}

// A request accepted in an earlier pass completes once the relay's epoch
// ends or its block is quarantined.
func TestDrainCompletesLater(t *testing.T) {
	for _, c := range []struct{ phase, end, want string }{
		{"Quarantined", "", "Completed=False Quarantined"},
		{"Ended", "PlannedEnd", "Completed=True PlannedEnd"},
	} {
		d, reqs, epochs, _ := newDrainer("Serving", nil)
		d.sync(t.Context(), 5)
		epochs.items[0].Status.Node = v1alpha1.RelayNodeStatus{Phase: c.phase, EndReason: c.end}
		d.sync(t.Context(), 5)
		if got := conditions(reqs); !strings.Contains(got, c.want) {
			t.Errorf("%s after Serving: conditions %q, want %q", c.phase, got, c.want)
		}
	}
}

// The Drainer records the relay Pod's node with Accepted, and does not
// read the Pod again.
func TestDrainRecordsNode(t *testing.T) {
	d, reqs, _, _ := newDrainer("Serving", nil)
	kc := fake.NewClientset(runningPod())
	d.Pods = kc.CoreV1()
	for range 2 {
		d.sync(t.Context(), 5)
	}
	if st := reqs.items[0].Status; st.RelayNode != "worker-a" || conditions(reqs) != "Accepted=True RelayEpochFound" || len(kc.Actions()) != 1 {
		t.Errorf("relayNode %q, conditions %q, %d Pod reads; want worker-a, Accepted and one", st.RelayNode, conditions(reqs), len(kc.Actions()))
	}
}

// A request accepted without its node gets it recorded while the Pod is
// there: under the release before, under its CRD, and after a rollback to
// it, which drops the node.
func TestDrainRecordsNodeUpgrade(t *testing.T) {
	accepted := v1alpha1.RelayDrainStatus{Conditions: []metav1.Condition{{Type: condAccepted, Status: metav1.ConditionTrue, Reason: "RelayEpochFound"}}}
	const crds = "status.relayNode was not kept: apply the CRDs of this release"
	for _, c := range []struct {
		name   string
		before func(*Drainer, *fakeRequests)
		logs   int
	}{
		{name: "request of the release before", before: func(_ *Drainer, f *fakeRequests) { f.items[0].Status = accepted }},
		{name: "CRD of the release before", logs: 1, before: func(d *Drainer, f *fakeRequests) {
			f.oldCRD = true
			for range 2 {
				d.sync(t.Context(), 5)
			}
			f.oldCRD = false
		}},
		{name: "rollback", before: func(d *Drainer, f *fakeRequests) {
			d.sync(t.Context(), 5)
			f.items[0].Status.RelayNode = ""
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, _, _ := newDrainer("Serving", nil)
			var log bytes.Buffer
			d.Log = slog.New(slog.NewTextHandler(&log, nil))
			c.before(d, reqs)
			if st := reqs.items[0].Status; st.RelayNode != "" || conditions(reqs) != "Accepted=True RelayEpochFound" {
				t.Fatalf("before: %+v, want Accepted and no node", st)
			}
			d.sync(t.Context(), 5)
			if got := reqs.items[0].Status.RelayNode; got != "worker-a" || strings.Count(log.String(), crds) != c.logs {
				t.Errorf("relayNode %q, log %q; want worker-a, and the CRDs named %d times", got, log.String(), c.logs)
			}
		})
	}
}

// The set of a relay asked to drain leaves the candidates before the
// drain is reported, with a request and without one.
func TestDrainAskedLeavesCandidates(t *testing.T) {
	for _, c := range []struct {
		name   string
		target v1alpha1.DrainTarget // none: no request
		conds  []string             // after each pass
	}{
		{"a relay", v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "voip-ns1", Name: "relay-1", UID: podUID}},
			[]string{"Accepted=True RelayEpochFound", "Accepted=True RelayEpochFound, Draining=True DrainRequested"}},
		{"a node", v1alpha1.DrainTarget{Node: "worker-a"},
			[]string{"Accepted=True NodeFound, NodeNotCordoned=True Schedulable, Draining=False DrainRequested",
				"Accepted=True NodeFound, NodeNotCordoned=True Schedulable, Draining=True DrainRequested"}},
		{"no request", v1alpha1.DrainTarget{}, []string{"", ""}},
	} {
		d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 4)
			s.Candidate = true
		})
		epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		d.Nodes = fake.NewClientset(workerA(corev1.ConditionTrue)).CoreV1()
		reqs.items[0].Spec.Target = c.target
		if c.target == (v1alpha1.DrainTarget{}) {
			reqs.items = nil
		}
		want := registered(5, 5)
		want.Drained = true
		for i, conds := range c.conds {
			d.sync(t.Context(), 5)
			if !slices.Equal(sets.writes, []v1alpha1.SetAuthoritySpec{want}) {
				t.Errorf("%s, pass %d: set writes %+v, want %+v", c.name, i+1, sets.writes, want)
			}
			if reqs.items != nil && conditions(reqs) != conds {
				t.Errorf("%s, pass %d: conditions %q, want %q", c.name, i+1, conditions(reqs), conds)
			}
		}
	}
}

// The drain of a relay whose node does not own its block changes no set,
// also with force and endCalls. It waits until the set is no candidate for
// the relay and, without force, the executor has applied that.
func TestDrainNotOwned(t *testing.T) {
	for _, force := range []bool{false, true} {
		d, reqs, epochs, sets := newDrainer("", nil)
		onNode(epochs, v1alpha1.RelayNodeStatus{Phase: "Registrable"})
		epochs.items = epochs.items[:1]
		node := workerA(corev1.ConditionTrue)
		node.Name = "worker-b"
		d.Nodes = fake.NewClientset(node).CoreV1()
		reqs.items[0].Spec = v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Node: "worker-b"}, EndCalls: 1, Force: force}
		sa := sets.sets["set-7"]
		for _, c := range []struct {
			name      string
			before    bool   // asked to drain before
			claim     string // of the set
			candidate bool
			applied   int64
			asked     bool
		}{
			{"a candidate", false, claimUID, true, 5, false},
			{"not applied", false, claimUID, false, 4, force},
			{"another relay's set, not applied", false, "claim-b", true, 4, force},
			{"another relay's set", false, "claim-b", true, 5, true},
			{"asked, a candidate", true, claimUID, true, 5, true},
			{"asked", true, claimUID, false, 5, true},
		} {
			epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: c.before}
			sa.Spec = registered(5, 5)
			sa.Spec.ClaimUID, sa.Spec.Candidate = c.claim, c.candidate
			sa.Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: c.applied, ReadBack: "Matched"}
			for range 2 {
				d.sync(t.Context(), 5)
			}
			candidate := c.candidate && c.claim == claimUID
			if got := epochs.items[0].Spec.Drain; got.Requested != c.asked || got.Force != (force && c.asked && !candidate) || len(sets.writes) != 0 {
				t.Errorf("force %v, %s: spec.drain %+v, set writes %+v; want asked %v and no write", force, c.name, got, sets.writes, c.asked)
			}
			want, conds := metav1.ConditionFalse, reqs.items[0].Status.Conditions
			if c.asked && !candidate {
				want = metav1.ConditionTrue
			}
			if !meta.IsStatusConditionPresentAndEqual(conds, condDraining, want) {
				t.Errorf("force %v, %s: conditions %q, want Draining=%s", force, c.name, conditions(reqs), want)
			}
		}
		// A deposed leader asks nothing.
		epochs.items[0].Spec.Drain = v1alpha1.Drain{}
		sa.Spec = registered(6, 5)
		sa.Status = v1alpha1.SetAuthorityStatus{Term: 6, Revision: 5, ReadBack: "Matched"}
		d.sync(t.Context(), 5)
		if got := epochs.items[0].Spec.Drain; got.Requested || len(sets.writes) != 0 {
			t.Errorf("force %v, set of term 6: spec.drain %+v, set writes %+v; want none at term 5", force, got, sets.writes)
		}
		sa.Spec.Term = 5
		// Without a set there is nothing to wait for.
		delete(sets.sets, "set-7")
		d.sync(t.Context(), 5)
		if got := epochs.items[0].Spec.Drain; !got.Requested || got.Force != force {
			t.Errorf("force %v: spec.drain %+v without a set, want asked", force, got)
		}
		sets.sets["set-7"] = sa
		// A drain that began goes on without its request, and changes no
		// set either.
		reqs.items = nil
		epochs.items[0].Spec.Drain = v1alpha1.Drain{}
		sa.Spec.Candidate, sa.Spec.Drained, sa.Status.Term = false, true, 5
		d.sync(t.Context(), 5)
		if got := epochs.items[0].Spec.Drain; !got.Requested || len(sets.writes) != 0 {
			t.Errorf("force %v, without the request: spec.drain %+v, set writes %+v; want asked and no write", force, got, sets.writes)
		}
	}
}

// A candidate set belongs to the relay of its block's owner. The drain of a
// RelayEpoch on another node with the same claim and epoch does not wait
// for it, and changes neither the set nor the owner's RelayEpoch. It waits
// when the owner's has another claim.
func TestDrainSetOfOwner(t *testing.T) {
	for _, c := range []struct{ asked, force bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 5)
			s.Candidate = true
		})
		onNode(epochs, v1alpha1.RelayNodeStatus{Phase: "Registrable"})
		if c.asked {
			epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Deadline: "2999-12-14T20:00:00Z"}
		}
		sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Matched"}
		node := workerA(corev1.ConditionTrue)
		node.Name = "worker-b"
		d.Nodes = fake.NewClientset(node).CoreV1()
		reqs.items[0].Spec.Target, reqs.items[0].Spec.Force = v1alpha1.DrainTarget{Node: "worker-b"}, c.force
		d.sync(t.Context(), 5)
		if got := epochs.items[0].Spec.Drain; !got.Requested || got.Force != c.force {
			t.Errorf("%+v: spec.drain %+v after one pass, want asked and force %v", c, got, c.force)
		}
		if !meta.IsStatusConditionTrue(reqs.items[0].Status.Conditions, condDraining) || drained(epochs) != "re-0" || len(sets.writes) != 0 {
			t.Errorf("%+v: conditions %q, asked to drain %q, set writes %+v; want Draining, only re-0 and none", c, conditions(reqs), drained(epochs), sets.writes)
		}
		// The owner's relay has another claim, so the set is not its.
		epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: c.asked, Deadline: "2999-12-14T20:00:00Z"}
		epochs.items[1].Spec.ClaimUID = "claim-2"
		d.sync(t.Context(), 5)
		if got := epochs.items[0].Spec.Drain; got.Requested != c.asked || got.Force || len(sets.writes) != 0 {
			t.Errorf("%+v, the owner's of another claim: spec.drain %+v, set writes %+v; want no change", c, got, sets.writes)
		}
	}

	// Without a request, the drained mark is the owner's relay's.
	d, reqs, epochs, sets := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 5)
		s.Drained = true
	})
	reqs.items = nil
	onNode(epochs, v1alpha1.RelayNodeStatus{Phase: "Draining"})
	sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Matched"}
	d.sync(t.Context(), 5)
	if got := drained(epochs); got != "re-1" {
		t.Errorf("no request: asked to drain %q, want only re-1", got)
	}
}

// While the EndpointOwnerships or RelayEpochs cannot be listed, no drain goes
// on.
func TestDrainUnread(t *testing.T) {
	errList := errors.New("etcdserver: request timed out")
	for name, fail := range map[string]func(*Drainer, *fakeEpochs){
		"EndpointOwnerships": func(d *Drainer, _ *fakeEpochs) { d.Owners = &fakeOwners{err: errList} },
		"RelayEpochs":        func(_ *Drainer, epochs *fakeEpochs) { epochs.listErr = errList },
	} {
		d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 4) })
		fail(d, epochs)
		d.sync(t.Context(), 5)
		if len(sets.writes) != 0 || drained(epochs) != "" || conditions(reqs) != "" {
			t.Errorf("%s: set writes %+v, asked to drain %q, conditions %q; want none", name, sets.writes, drained(epochs), conditions(reqs))
		}
	}
}

// failingSets fails each Get with err while it is set.
type failingSets struct {
	*fakeSets
	err  error
	only string // the set to fail for, all if empty
}

func (f *failingSets) Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error) {
	if f.err != nil && (f.only == "" || f.only == name) {
		return nil, f.err
	}
	return f.fakeSets.Get(ctx, name)
}

// Once the epoch ended, only a request that asked to end calls before that
// reads the set, and a set that cannot be read holds its completion back
// for a later pass.
func TestDrainEndedReadsReport(t *testing.T) {
	timeout := errors.New("etcdserver: request timed out")
	for _, asks := range []int64{0, 1} {
		d, reqs, epochs, sets := newDrainer("Ended", nil)
		epochs.items[0].Status.Node.EndReason = "PlannedEnd"
		reqs.items[0].Spec.EndCalls = asks
		d.Sets = &failingSets{fakeSets: sets, err: timeout}
		d.sync(t.Context(), 5)
		if got := conditions(reqs); got != "Accepted=True RelayEpochFound, Completed=True PlannedEnd" || d.failed["relayDrain/rd-1"] != "" {
			t.Errorf("%d asked after the end: conditions %q, errors %q; want Completed without a read of the set", asks, got, d.failed)
		}
	}

	d, reqs, epochs, sets := newDrainer("Ended", nil)
	epochs.items[0].Status.Node.EndReason = "PlannedEnd"
	reqs.items[0].Spec.EndCalls, reqs.items[0].Status = 1, asked(1)
	sets.sets["set-7"].Status.EndCalls = v1alpha1.EndCallsStatus{EndCalls: 1, Epoch: epoch, Result: "Done", Ended: 2}
	fs := &failingSets{fakeSets: sets, err: timeout}
	d.Sets = fs
	d.sync(t.Context(), 5)
	if got := conditions(reqs); got != "Accepted=True RelayEpochFound" || d.failed["relayDrain/rd-1"] == "" {
		t.Errorf("set not read: conditions %q, errors %q; want no Completed and the error", got, d.failed)
	}
	fs.err = nil
	d.sync(t.Context(), 5)
	if got := conditions(reqs); !strings.Contains(got, "CallsEnded=True Done") || !strings.Contains(got, "Completed=True PlannedEnd") {
		t.Errorf("set read again: conditions %q, want Completed and CallsEnded", got)
	}

	// The set of a block that another node owns has no report for it.
	for phase, want := range map[string]string{"Ended": "Completed=True PlannedEnd", "Quarantined": "Completed=False Quarantined"} {
		reqs.items[0].Status.Conditions = nil
		epochs.items[0].Status.Node.Phase = phase
		d.Owners = ownedBy("worker-a", "worker-b")
		d.sync(t.Context(), 5)
		if got := conditions(reqs); got != "Accepted=True RelayEpochFound, "+want {
			t.Errorf("%s, not the owner: conditions %q, want %s and no CallsEnded", phase, got, want)
		}
	}
}

// A node's request that passes the deadline gets DeadlineReached, counting
// the relays not drained, and one Event about each, with none more when
// the count drops. A drain that no request asks for records one too, but
// none after a request that is gone recorded it.
func TestDrainDeadlineNodeRequest(t *testing.T) {
	past := v1alpha1.Drain{Requested: true, Deadline: "2026-01-01T00:00:00Z"}
	node, nodeReqs, nodeEpochs, _ := nodeDrainer(false, "Draining", "Draining", "DrainComplete")
	alone, aloneReqs, aloneEpochs, _ := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 6)
		s.Drained = true
	})
	aloneReqs.items = nil
	left, leftReqs, leftEpochs, _ := newDrainer("Draining", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 6)
		s.Drained = true
	})
	const re1 = "re-1 DrainDeadlineReached: RelayEpoch re-1 did not drain by 2026-01-01T00:00:00Z"
	const re2 = "re-2 DrainDeadlineReached: RelayEpoch re-2 did not drain by 2026-01-01T00:00:00Z"
	for name, c := range map[string]struct {
		d      *Drainer
		epochs *fakeEpochs
		then   func() // after the first pass
		want   []string
	}{
		// One late relay drains: the condition's count changes, with no second Event.
		"node request": {node, nodeEpochs, func() { nodeEpochs.items[0].Status.Node.Phase = "DrainComplete" }, []string{re1, re2}},
		"no request":   {alone, aloneEpochs, func() {}, []string{re1}},
		"request gone": {left, leftEpochs, func() { leftReqs.items = nil }, []string{re1}},
	} {
		for i := range c.epochs.items {
			c.epochs.items[i].Spec.Drain = past
		}
		events := notes(c.d)
		for i := range 3 {
			c.d.sync(t.Context(), 5)
			if i == 0 {
				c.then()
			}
		}
		if !slices.Equal(*events, c.want) {
			t.Errorf("%s: Events %q, want %q", name, *events, c.want)
		}
	}
	c := meta.FindStatusCondition(nodeReqs.items[0].Status.Conditions, condDeadlineReached)
	if want := "1 of the relays on node worker-a did not drain by their deadline"; c == nil || c.Status != metav1.ConditionTrue || c.Message != want {
		t.Errorf("node request: DeadlineReached %+v, want True with %q", c, want)
	}
	aloneEpochs.items = nil
	alone.sync(t.Context(), 5)
	if len(alone.late) != 0 {
		t.Errorf("late %v after the RelayEpoch went, want none", alone.late)
	}
}

// The next relay on a set starts without the endCalls of the set's
// previous epoch, so the first endCalls of its own request is written.
func TestDrainEndCallsNextEpoch(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 3)
		s.Epoch, s.Drained, s.EndCalls = strings.Repeat("f", 32), true, 1
	})
	reqs.items[0].Spec.EndCalls = 1
	kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue)).CoreV1()
	r := &Registrar{Requests: d.Requests, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc, Nodes: kc, Namespaces: []string{"voip-ns1"}, Log: d.Log}
	for range 5 {
		// The request asks before the set is the relay's.
		d.sync(t.Context(), 5)
		r.sync(t.Context(), 5)
		// The executor applies each revision.
		sa := sets.sets["set-7"]
		sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, ReadBack: "Matched"}
	}
	want := registered(5, 6)
	want.Drained, want.EndCalls = true, 1
	if len(sets.writes) != 3 || sets.writes[2] != want || !epochs.items[0].Spec.Drain.Requested {
		t.Errorf("set writes %+v, spec.drain %+v; want registered, drained, then %+v, and the drain requested", sets.writes, epochs.items[0].Spec.Drain, want)
	}
}

// A spec.drain is written on the version that the pass read. Once the
// RelayEpoch changed after that, the next pass reads it again. Two requests
// of one pass, the second with force, write one after the other.
func TestDrainVersion(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Registrable", nil)
	delete(sets.sets, "set-7")
	reqs.items[0].Spec.Force = true
	epochs.listed = []v1alpha1.RelayEpoch{*epochs.items[0].DeepCopy()}
	theirs := v1alpha1.Drain{Requested: true, Deadline: "2026-12-14T20:00:00Z"}
	epochs.items[0].Spec.Drain, epochs.items[0].ResourceVersion = theirs, "2"
	d.sync(t.Context(), 5)
	if got := epochs.items[0].Spec.Drain; got != theirs {
		t.Fatalf("spec.drain %+v, want %+v as written since the read", got, theirs)
	}
	if got := conditions(reqs); strings.Contains(got, "Draining") || len(d.asked) != 0 {
		t.Errorf("conditions %q, asked %v; want no drain asked", got, d.asked)
	}
	epochs.listed = nil
	d.sync(t.Context(), 5)
	theirs.Force = true
	if got := epochs.items[0].Spec.Drain; got != theirs {
		t.Errorf("spec.drain %+v after the next pass, want %+v", got, theirs)
	}

	d, reqs, epochs, sets = newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 5)
		s.Drained = true
	})
	sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Matched"}
	reqs.items = append(reqs.items, *reqs.items[0].DeepCopy())
	reqs.items[1].Name, reqs.items[1].Spec.Force = "rd-2", true
	d.sync(t.Context(), 5)
	if got := epochs.items[0].Spec.Drain; !got.Requested || !got.Force {
		t.Errorf("spec.drain %+v after both requests, want force", got)
	}
}

// Force goes into the spec.drain of a draining relay, once and with the
// deadline kept, also for every relay on the node of a node's request.
func TestDrainForce(t *testing.T) {
	for _, c := range []struct {
		name string
		node bool
	}{
		{name: "a relay"},
		{name: "a node", node: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, reqs, epochs, _ := newDrainer("Draining", nil)
			if c.node {
				d, reqs, epochs, _ = nodeDrainer(true, "Draining", "DrainComplete")
			}
			want := v1alpha1.Drain{Requested: true, Deadline: "2026-12-14T20:00:00Z"}
			for i := range epochs.items {
				epochs.items[i].Spec.Drain = want
			}
			d.sync(t.Context(), 5)
			if got := d.Drains.(*fakeDrains).patches; got != 0 {
				t.Fatalf("spec.drain written %d times without force, want 0", got)
			}
			reqs.items[0].Spec.Force = true
			for range 2 {
				d.sync(t.Context(), 5)
			}
			want.Force = true
			other := slices.IndexFunc(epochs.items, func(re v1alpha1.RelayEpoch) bool { return re.Spec.Drain != want })
			if got := d.Drains.(*fakeDrains).patches; got != len(epochs.items) || other >= 0 {
				t.Errorf("spec.drain written %d times: %+v; want %d times, each %+v", got, epochs.items, len(epochs.items), want)
			}
		})
	}
}

// The force of a node's request stops each relay that was there when it was
// asked, one Starting then once it is Serving, and only drains one that
// starts later, also after end-calls recorded the relays again.
func TestDrainNodeForceLater(t *testing.T) {
	d, reqs, epochs, _ := nodeDrainer(false, "Draining", "Starting")
	reqs.items[0].Spec.Force = true
	// Nothing is stopped before the record of who was there is kept.
	reqs.oldCRD = true
	d.sync(t.Context(), 5)
	if got := epochs.items[0].Spec.Drain; got.Force {
		t.Errorf("status not kept: spec.drain %+v, want no force", got)
	}
	reqs.oldCRD = false
	d.sync(t.Context(), 5)
	if got := conditions(reqs); strings.Contains(got, "CallsEnded") {
		t.Errorf("no end of calls asked: conditions %q, want no CallsEnded", got)
	}
	epochs.items[1].Status.Node.Phase = "Serving"
	epochs.items = append(epochs.items, unregistered(3, "worker-a", "Draining"))
	reqs.items[0].Spec.EndCalls = 1
	for range 2 {
		d.sync(t.Context(), 5)
	}
	for i, force := range []bool{true, true, false} {
		if got := epochs.items[i].Spec.Drain; !got.Requested || got.Force != force {
			t.Errorf("%s: spec.drain %+v, want force %v", epochs.items[i].Name, got, force)
		}
	}
}

// drainsAfter fails the test when spec.drain is written while the set is a
// candidate.
type drainsAfter struct {
	*fakeDrains
	t    *testing.T
	sets *fakeSets
}

func (f *drainsAfter) Patch(ctx context.Context, re *v1alpha1.RelayEpoch, d v1alpha1.Drain) (*v1alpha1.RelayEpoch, error) {
	if sa := f.sets.sets["set-7"]; sa != nil && sa.Spec.Candidate {
		f.t.Errorf("spec.drain %+v written while the set is a candidate", d)
	}
	return f.fakeDrains.Patch(ctx, re, d)
}

// Without an executor that applies the set, a forced drain takes the set
// out of the candidates and goes to the relay in the same pass, once. The
// Registrar then makes no candidate of it.
func TestDrainForceExecutorDown(t *testing.T) {
	const noAck = "CandidateRemoved=False NotApplied, "
	for _, c := range []struct {
		name string
		set  func(*v1alpha1.SetAuthoritySpec)
		ack  v1alpha1.SetAuthorityStatus
		want string // the condition before Draining
	}{
		{name: "candidate", want: noAck, set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Candidate = true
		}},
		{name: "drain waits for the executor", want: noAck, set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Drained = true
		}},
		{name: "read back Mismatched", want: "CandidateRemoved=False Mismatched, ", set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Drained = true
		}, ack: v1alpha1.SetAuthorityStatus{Term: 5, Revision: 3, ReadBack: "Mismatched"}},
		{name: "not registered"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, reqs, epochs, sets := newDrainer("Registrable", c.set)
				reqs.items[0].Spec.Force = true
				sets.sets["set-7"].Status = c.ack
				drains := &drainsAfter{&fakeDrains{epochs: epochs}, t, sets}
				d.Drains = drains
				d.sync(t.Context(), 5)
				want := v1alpha1.Drain{Requested: true, Deadline: "2000-01-01T04:05:34Z", Force: true}
				if got := epochs.items[0].Spec.Drain; got != want {
					t.Fatalf("spec.drain %+v after one pass, want %+v", got, want)
				}
				if got, want := conditions(reqs), "Accepted=True RelayEpochFound, "+c.want+"Draining=True DrainRequested"; got != want {
					t.Errorf("conditions %q, want %q", got, want)
				}
				kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue)).CoreV1()
				r := &Registrar{Requests: d.Requests, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc, Nodes: kc, Namespaces: []string{"voip-ns1"}, Log: d.Log}
				for range 3 {
					r.sync(t.Context(), 5)
					d.sync(t.Context(), 5)
				}
				if s := sets.sets["set-7"].Spec; s.Candidate || c.set != nil && !s.Drained || drains.patches != 1 {
					t.Errorf("set %+v, spec.drain written %d times; want no candidate, once", s, drains.patches)
				}
			})
		})
	}
}

// A drain of a block that the node does not own waits until the set is no
// candidate, and the request says so, also when spec.drain was written before.
func TestDrainStillCandidate(t *testing.T) {
	for _, before := range []bool{false, true} {
		for _, force := range []bool{false, true} {
			d, reqs, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
				*s = registered(5, 5)
				s.Candidate = true
			})
			d.Owners = ownedBy("worker-a", "worker-b")
			reqs.items[0].Spec.Force = force
			epochs.items[0].Spec.Drain.Requested = before
			d.sync(t.Context(), 5)
			const want = "Accepted=True RelayEpochFound, Draining=False StillCandidate"
			if got := conditions(reqs); got != want {
				t.Errorf("force %v, asked before %v: conditions %q, want %q", force, before, got, want)
			}
			sa := sets.sets["set-7"]
			sa.Spec.Candidate = false
			sa.Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Matched"}
			d.sync(t.Context(), 5)
			if !meta.IsStatusConditionTrue(reqs.items[0].Status.Conditions, condDraining) {
				t.Errorf("force %v, asked before %v, no candidate: conditions %q, want Draining=True", force, before, conditions(reqs))
			}
		}
	}
}

// The node stops no relay that is Starting, as one of protocol 1 always
// is, so a forced drain waits until the relay is Serving.
func TestDrainForceStarting(t *testing.T) {
	d, reqs, epochs, _ := newDrainer("", nil)
	reqs.items[0].Spec.Force = true
	for _, phase := range []string{"", "Starting", "Serving"} {
		epochs.items[0].Status.Node.Phase = phase
		d.sync(t.Context(), 5)
		if got, want := epochs.items[0].Spec.Drain.Force, phase == "Serving"; got != want {
			t.Errorf("phase %q: spec.drain.force %v, want %v", phase, got, want)
		}
	}
}

// A forced drain needs no set, and one that another writer changed is
// taken out of the candidates in the next pass, before the drain.
func TestDrainForceSetNotWritten(t *testing.T) {
	d, reqs, epochs, sets := newDrainer("Registrable", nil)
	reqs.items[0].Spec.Force = true
	delete(sets.sets, "set-7")
	d.sync(t.Context(), 5)
	if got := epochs.items[0].Spec.Drain; !got.Force {
		t.Errorf("no set: spec.drain %+v, want force", got)
	}

	d, reqs, epochs, sets = newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 3)
		s.Candidate = true
	})
	reqs.items[0].Spec.Force = true
	sets.before = func(sa *v1alpha1.SetAuthority) { sa.ResourceVersion += "1" }
	for _, force := range []bool{false, true} {
		d.sync(t.Context(), 5)
		if got, s := epochs.items[0].Spec.Drain, sets.sets["set-7"].Spec; got.Force != force || s.Candidate == force {
			t.Errorf("spec.drain %+v, set %+v; want force %v, candidate %v", got, s, force, !force)
		}
	}
}

// The time from the write of a relay's spec.drain to its RelayEpoch's
// Ended phase is observed once, and not for one found Quarantined first.
func TestDrainSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hist := func() (uint64, float64) {
			var m dto.Metric
			if err := metrics.DrainSeconds.Write(&m); err != nil {
				t.Fatal(err)
			}
			return m.GetHistogram().GetSampleCount(), m.GetHistogram().GetSampleSum()
		}
		n0, sum0 := hist()
		for _, end := range []string{"Quarantined", "Ended"} {
			d, _, epochs, sets := newDrainer("Registrable", func(s *v1alpha1.SetAuthoritySpec) {
				*s = registered(5, 5)
				s.Drained = true
			})
			sets.sets["set-7"].Status = v1alpha1.SetAuthorityStatus{Term: 5, Revision: 5, ReadBack: "Matched"}
			d.sync(t.Context(), 5)
			time.Sleep(30 * time.Second)
			epochs.items[0].Status.Node.Phase = "Draining"
			d.sync(t.Context(), 5)
			time.Sleep(60 * time.Second)
			epochs.items[0].Status.Node.Phase = end
			for range 2 {
				d.sync(t.Context(), 5)
			}
		}
		if n, sum := hist(); n-n0 != 1 || sum-sum0 != 90 {
			t.Errorf("%d drains of %v s observed, want 1 of 90 s", n-n0, sum-sum0)
		}
	})
}
