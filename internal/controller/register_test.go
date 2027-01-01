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
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeSets holds SetAuthorities, which Update writes only at their
// resourceVersion, as kube-apiserver does, and keeps each spec written.
// before runs once, before the first Update; after runs after each write.
// List returns listed, or sets when listed is nil; gets counts the Gets.
type fakeSets struct {
	sets   map[string]*v1alpha1.SetAuthority
	listed []v1alpha1.SetAuthority
	before func(*v1alpha1.SetAuthority)
	after  func(v1alpha1.SetAuthoritySpec)
	writes []v1alpha1.SetAuthoritySpec
	gets   int
}

func (f *fakeSets) Get(_ context.Context, name string) (*v1alpha1.SetAuthority, error) {
	f.gets++
	sa, ok := f.sets[name]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "setauthorities"}, name)
	}
	return sa.DeepCopy(), nil
}

func (f *fakeSets) List(context.Context, metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	if f.listed != nil {
		return (&v1alpha1.SetAuthorityList{Items: f.listed}).DeepCopy(), nil
	}
	l := &v1alpha1.SetAuthorityList{}
	for _, name := range slices.Sorted(maps.Keys(f.sets)) {
		l.Items = append(l.Items, *f.sets[name].DeepCopy())
	}
	return l, nil
}

func (f *fakeSets) Update(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	cur := f.sets[sa.Name]
	if f.before != nil {
		f.before(cur)
		f.before = nil
	}
	if sa.ResourceVersion != cur.ResourceVersion {
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "dra.voip", Resource: "setauthorities"}, sa.Name, errors.New("modified"))
	}
	cur.Spec = sa.Spec
	cur.ResourceVersion += "1"
	f.writes = append(f.writes, sa.Spec)
	if f.after != nil {
		f.after(sa.Spec)
	}
	return cur.DeepCopy(), nil
}

// fakeEpochs lists listed, or items when listed is nil, or fails with
// listErr; Get reads items, or fails with getErr.
type fakeEpochs struct {
	items, listed   []v1alpha1.RelayEpoch
	getErr, listErr error
}

func (f *fakeEpochs) Get(_ context.Context, name string) (*v1alpha1.RelayEpoch, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	i := slices.IndexFunc(f.items, func(re v1alpha1.RelayEpoch) bool { return re.Name == name })
	if i < 0 {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "relayepochs"}, name)
	}
	return f.items[i].DeepCopy(), nil
}

func (f *fakeEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	if f.listErr != nil {
		return &v1alpha1.RelayEpochList{}, f.listErr
	}
	l := &v1alpha1.RelayEpochList{Items: f.items}
	if f.listed != nil {
		l.Items = f.listed
	}
	return l.DeepCopy(), nil
}

// fakeOwners lists EndpointOwnerships, or fails with err.
type fakeOwners struct {
	items []v1alpha1.EndpointOwnership
	err   error
}

func (f *fakeOwners) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	if f.err != nil {
		return nil, f.err
	}
	return (&v1alpha1.EndpointOwnershipList{Items: f.items}).DeepCopy(), nil
}

// ownedBy is the record of block, of set 7, which nodes owned in turn at
// incarnations 1, 2 and on. The last of them has written it.
func ownedBy(nodes ...string) *fakeOwners {
	eo := v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{{Name: block, KamailioSetID: 7}}}}
	for i, n := range nodes {
		eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{NodeName: n, Incarnation: int64(i + 1)})
	}
	eo.Status.WriterIncarnation = int64(len(nodes))
	return &fakeOwners{items: []v1alpha1.EndpointOwnership{eo}}
}

// set7 is set 7 as the inventory wrote it, edited by edit.
func set7(edit func(*v1alpha1.SetAuthoritySpec)) *v1alpha1.SetAuthority {
	sa := &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7", ResourceVersion: "1"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 1}}
	if edit != nil {
		edit(&sa.Spec)
	}
	return sa
}

// workerA is the relay's node with its Ready condition at status.
func workerA(status corev1.ConditionStatus) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}}}}
}

// registered is set 7 registered for epoch under term and available, as
// the leader of term writes it at revision.
func registered(term, revision int64) v1alpha1.SetAuthoritySpec {
	return v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: revision,
		Term: term, ClaimUID: claimUID, Epoch: epoch, Registered: true, Available: true}
}

// The leader of term 5 registers set 7 for its Registrable RelayEpoch
// only while the relay Pod of the epoch's Pod UID runs and is not being
// deleted, and only if a consistent read still finds the epoch
// Registrable. When that read finds a drain asked, the set becomes no
// candidate.
func TestRegister(t *testing.T) {
	terminated := runningPod()
	terminated.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
	candidate := registered(5, 4)
	candidate.Candidate = true
	for _, c := range []struct {
		name   string
		listed string // the phase in the list, when it differs from the read
		phase  string
		asked  bool // the read finds a drain asked, the list does not
		forced bool // the drain asked is forced
		pod    *corev1.Pod
		drain  bool
		set    func(*v1alpha1.SetAuthoritySpec)
		writes []v1alpha1.SetAuthoritySpec
		log    string
	}{
		{name: "registers", phase: "Registrable", pod: runningPod(), writes: []v1alpha1.SetAuthoritySpec{registered(5, 2)}},
		{name: "not Registrable", phase: "Serving", pod: runningPod()},
		{name: "candidate", phase: "Registrable", pod: runningPod(), set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Candidate = true
		}},
		// A new leader writes its term, and keeps the candidate.
		{name: "older term", phase: "Registrable", pod: runningPod(), set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(4, 3)
			s.Candidate = true
		}, writes: []v1alpha1.SetAuthoritySpec{candidate}},
		// A set that was registered, or a candidate, and not available.
		{name: "not available", phase: "Registrable", pod: runningPod(), set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Available = false
		}, writes: []v1alpha1.SetAuthoritySpec{registered(5, 4)}},
		{name: "candidate, not available", phase: "Registrable", pod: readyPod(), set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Available, s.Candidate = false, true
		}, writes: []v1alpha1.SetAuthoritySpec{candidate}},
		// This leader is deposed: it writes no lower term over a higher one.
		{name: "newer term", phase: "Registrable", pod: readyPod(), set: func(s *v1alpha1.SetAuthoritySpec) { *s = registered(6, 3) }},
		{name: "newer term, previous epoch", phase: "Registrable", pod: readyPod(), set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(6, 3)
			s.Epoch = strings.Repeat("f", 32)
		}},
		// A drained candidate of the set's previous epoch, whose calls were ended.
		{name: "previous epoch", phase: "Registrable", pod: runningPod(), set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Epoch, s.Candidate, s.Drained, s.EndCalls = strings.Repeat("f", 32), true, true, 1
		}, writes: []v1alpha1.SetAuthoritySpec{registered(5, 4)}},
		// The candidate waits for the next pass.
		{name: "registers, Ready", phase: "Registrable", pod: readyPod(), writes: []v1alpha1.SetAuthoritySpec{registered(5, 2)}},
		{name: "Ready", phase: "Registrable", pod: readyPod(), set: func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 3) },
			writes: []v1alpha1.SetAuthoritySpec{candidate}},
		{name: "not Ready", phase: "Registrable", pod: notReadyPod(), set: func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 3) }},
		// The drain took the set out of the candidates for good.
		{name: "drained", phase: "Registrable", pod: readyPod(), set: func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Drained = true
		}},
		{name: "asked to drain", phase: "Registrable", pod: readyPod(), drain: true, set: func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 3) }},
		{name: "Ready, ended since the list", listed: "Registrable", phase: "Ended", pod: readyPod(),
			set: func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 3) }, log: `RelayEpoch re-1 is \"Ended\" now`},
		{name: "Ready, asked to drain since the list", phase: "Registrable", asked: true, pod: readyPod(),
			set: func(s *v1alpha1.SetAuthoritySpec) { *s = registered(5, 3) }},
		{name: "older term, asked to drain since the list", phase: "Registrable", asked: true, pod: readyPod(),
			set: func(s *v1alpha1.SetAuthoritySpec) { *s = registered(4, 3) }, writes: []v1alpha1.SetAuthoritySpec{registered(5, 4)}},
		// The Drainer takes this one out, marked drained.
		{name: "older term, candidate, asked to drain", phase: "Registrable", drain: true, pod: readyPod(),
			set: func(s *v1alpha1.SetAuthoritySpec) {
				*s = registered(4, 3)
				s.Candidate = true
			}, writes: []v1alpha1.SetAuthoritySpec{candidate}},
		{name: "older term, candidate, drain forced", phase: "Registrable", asked: true, forced: true, pod: readyPod(),
			set: func(s *v1alpha1.SetAuthoritySpec) {
				*s = registered(4, 3)
				s.Candidate = true
			}, writes: []v1alpha1.SetAuthoritySpec{registered(5, 4)}},
		{name: "no Pod", phase: "Registrable", log: "no Pod of UID " + podUID + " on node worker-a"},
		// kubelet unprepared the claim once the relay ended, and the
		// node's projection still shows Registrable.
		{name: "stale after Unprepare", phase: "Registrable", pod: terminated, log: "container relay is not running"},
		{name: "ended since the list", listed: "Registrable", phase: "Ended", pod: runningPod(), log: `RelayEpoch re-1 is \"Ended\" now`},
	} {
		epochs := &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch(c.phase)}}
		epochs.items[0].Spec.Drain.Requested = c.drain
		if c.listed != "" {
			epochs.listed = []v1alpha1.RelayEpoch{relayEpoch(c.listed)}
		}
		if c.asked {
			epochs.listed = slices.Clone(epochs.items)
			epochs.items[0].Spec.Drain = v1alpha1.Drain{Requested: true, Force: c.forced}
		}
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(c.set)}}
		kc := fake.NewClientset(workerA(corev1.ConditionTrue))
		if c.pod != nil {
			kc = fake.NewClientset(workerA(corev1.ConditionTrue), c.pod)
		}
		var log bytes.Buffer
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"},
			Log: slog.New(slog.NewTextHandler(&log, nil))}
		r.sync(t.Context(), 5)
		if !slices.Equal(sets.writes, c.writes) || !strings.Contains(log.String(), c.log) || (c.log == "") != (log.Len() == 0) {
			t.Errorf("%s: writes %+v, log %q; want %+v and %q", c.name, sets.writes, log.String(), c.writes, c.log)
		}
	}
}

// A RelayEpoch that has another epoch since the list registers no set.
func TestRegisterReplaced(t *testing.T) {
	epochs := &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}, listed: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}
	epochs.items[0].Spec.Epoch = strings.Repeat("f", 32)
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
	kc := fake.NewClientset(workerA(corev1.ConditionTrue), runningPod()).CoreV1()
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc, Nodes: kc,
		Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.DiscardHandler)}
	r.sync(t.Context(), 5)
	if len(sets.writes) != 0 {
		t.Errorf("set writes %+v, want none", sets.writes)
	}
}

// relayB is the relay of worker-b: its RelayEpoch for block, in phase, and
// its Ready Pod.
func relayB(phase string, incarnation int64) (v1alpha1.RelayEpoch, *corev1.Pod) {
	re, p := relayEpoch(phase), readyPod()
	re.Name, re.Spec.Node, re.Spec.Incarnation = "re-b", "worker-b", incarnation
	re.Spec.PodUID, re.Spec.ClaimUID, re.Spec.Epoch = "pod-b", "claim-b", strings.Repeat("b", 32)
	p.Name, p.UID, p.Spec.NodeName = "relay-b", "pod-b", "worker-b"
	return re, p
}

// nodeB is worker-b, Ready.
func nodeB() *corev1.Node {
	n := workerA(corev1.ConditionTrue)
	n.Name = "worker-b"
	return n
}

// A RelayEpoch of a block its node does not own changes no set, and one
// Event says why while that stays so.
func TestRegisterNotOwned(t *testing.T) {
	candidate := registered(5, 3)
	candidate.Candidate = true
	withdrawn := registered(5, 4)
	withdrawn.Available = false
	same := func(phase string) v1alpha1.RelayEpoch {
		re := relayEpoch(phase)
		re.Name, re.Spec.Node = "re-b", "worker-b"
		return re
	}
	relay, _ := relayB("Registrable", 1)
	for _, c := range []struct {
		name       string
		other, own v1alpha1.RelayEpoch
		noNodes    bool // the Nodes cannot be read
		writes     []v1alpha1.SetAuthoritySpec
		events     int
	}{
		{name: "another relay", other: relay, own: relayEpoch("Registrable"), events: 1},
		{name: "another relay, Nodes not read", other: relay, own: relayEpoch("Registrable"), noNodes: true, events: 1},
		{name: "own relay ended", other: same("Registrable"), own: relayEpoch("Ended"), writes: []v1alpha1.SetAuthoritySpec{withdrawn}, events: 1},
		{name: "own relay drains", other: same("Ended"), own: relayEpoch("Draining"), writes: []v1alpha1.SetAuthoritySpec{registered(5, 4)}},
	} {
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(func(s *v1alpha1.SetAuthoritySpec) { *s = candidate })}}
		_, podB := relayB("Registrable", 1)
		kc := fake.NewClientset(workerA(corev1.ConditionTrue), nodeB(), readyPod(), podB)
		if c.noNodes {
			kc.PrependReactor("*", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("etcdserver: request timed out")
			})
		}
		var events []string
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{c.other, c.own}}, Sets: sets,
			Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet,
			WarnEpoch: func(_ context.Context, re *v1alpha1.RelayEpoch, reason, message string) error {
				events = append(events, re.Name+" "+reason+": "+message)
				return nil
			}}
		for range 4 {
			r.sync(t.Context(), 5)
		}
		want := "re-b NotBlockOwner: block " + block + " is owned by node worker-a at incarnation 1, not by worker-b at 1"
		if !slices.Equal(sets.writes, c.writes) || len(events) != c.events || c.events > 0 && events[0] != want {
			t.Errorf("%s: writes %+v, events %q; want %+v and %d of %q", c.name, sets.writes, events, c.writes, c.events, want)
		}
	}
}

// While the EndpointOwnerships cannot be listed, no set is written.
func TestRegisterOwnersUnread(t *testing.T) {
	kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue))
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
	r := &Registrar{Requests: &fakeRequests{}, Owners: &fakeOwners{err: errors.New("etcdserver: request timed out")}, Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}},
		Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
	r.sync(t.Context(), 5)
	if len(sets.writes) != 0 {
		t.Errorf("writes %+v, want none", sets.writes)
	}
}

// A record that its only owner has not written yet still gives its relay
// a candidate.
func TestRegisterFirstOwner(t *testing.T) {
	owners := ownedBy("worker-a")
	owners.items[0].Status = v1alpha1.EndpointOwnershipStatus{}
	kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue))
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
	r := &Registrar{Requests: &fakeRequests{}, Owners: owners, Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}},
		Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
	for range 2 {
		r.sync(t.Context(), 5)
	}
	if !sets.sets["set-7"].Spec.Candidate {
		t.Errorf("set %+v, want a candidate", sets.sets["set-7"].Spec)
	}
}

// The set of a retired block is registered and becomes no candidate.
func TestRegisterRetired(t *testing.T) {
	for _, whole := range []bool{false, true} {
		owners := ownedBy("worker-a")
		owners.items[0].Spec.Retired = whole
		owners.items[0].Spec.Blocks[0].Retired = !whole
		kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue))
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
		r := &Registrar{Requests: &fakeRequests{}, Owners: owners, Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}},
			Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
		for range 3 {
			r.sync(t.Context(), 5)
		}
		if want := []v1alpha1.SetAuthoritySpec{registered(5, 2)}; !slices.Equal(sets.writes, want) {
			t.Errorf("whole address %v: writes %+v, want %+v", whole, sets.writes, want)
		}
	}
}

// A registered set becomes no candidate while an open request asks to
// drain its relay or the relay's node, or while the requests are not read.
func TestRegisterRequested(t *testing.T) {
	relay := v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "voip-ns1", Name: "relay-1", UID: podUID}}
	other := relay
	other.Relay.UID = "pod-b"
	for _, c := range []struct {
		name      string
		target    v1alpha1.DrainTarget
		cond      string // of the request, True
		listErr   error
		candidate bool
	}{
		{name: "relay, not seen yet", target: relay},
		{name: "relay, accepted", target: relay, cond: condAccepted},
		{name: "node", target: v1alpha1.DrainTarget{Node: "worker-a"}, cond: condAccepted},
		{name: "not read", target: other, listErr: errors.New("etcdserver: request timed out")},
		{name: "refused", target: relay, cond: condRefused, candidate: true},
		{name: "completed", target: relay, cond: condCompleted, candidate: true},
		{name: "another relay", target: other, candidate: true},
		{name: "another node", target: v1alpha1.DrainTarget{Node: "worker-b"}, candidate: true},
	} {
		rd := v1alpha1.RelayDrain{Spec: v1alpha1.RelayDrainSpec{Target: c.target}}
		if c.cond != "" {
			rd.Status.Conditions = []metav1.Condition{{Type: c.cond, Status: metav1.ConditionTrue}}
		}
		kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue))
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
		r := &Registrar{Requests: &fakeRequests{items: []v1alpha1.RelayDrain{rd}, listErr: c.listErr}, Owners: ownedBy("worker-a"),
			Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}, Sets: sets,
			Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
		for range 3 {
			r.sync(t.Context(), 5)
		}
		if s := sets.sets["set-7"].Spec; !s.Registered || s.Candidate != c.candidate {
			t.Errorf("%s: set %+v, want it registered and candidate %v", c.name, s, c.candidate)
		}
	}
}

// A set that cannot be registered is logged once, also when the Nodes
// cannot be read in every other pass.
func TestRegisterFailureLoggedOnce(t *testing.T) {
	var log bytes.Buffer
	kc := fake.NewClientset(workerA(corev1.ConditionTrue), readyPod())
	noNodes := false
	kc.PrependReactor("*", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return noNodes, nil, errors.New("etcdserver: request timed out")
	})
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}, Sets: &fakeSets{},
		Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.NewTextHandler(&log, nil))}
	for range 6 {
		r.sync(t.Context(), 5)
		noNodes = !noNodes
	}
	if n := strings.Count(log.String(), "set not registered"); n != 1 {
		t.Errorf("%d lines of the set that is not registered, want 1:\n%s", n, log.String())
	}
}

// When a block goes from worker-a to worker-b, with the RelayEpochs of
// both there, the next pass takes its set out of the candidates, and it
// stays out until worker-b has written the record. worker-b's relay is a
// candidate two passes after that.
func TestRegisterOwnerChange(t *testing.T) {
	re, podB := relayB("Registrable", 2)
	kc := fake.NewClientset(workerA(corev1.ConditionTrue), nodeB(), readyPod(), podB)
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
	owners := ownedBy("worker-a")
	r := &Registrar{Requests: &fakeRequests{}, Owners: owners, Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable"), re}}, Sets: sets,
		Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet,
		WarnEpoch: func(context.Context, *v1alpha1.RelayEpoch, string, string) error { return nil }}
	changed := ownedBy("worker-a", "worker-b").items
	changed[0].Status.WriterIncarnation = 1
	for _, c := range []struct {
		name      string
		owners    []v1alpha1.EndpointOwnership
		passes    int
		candidate string // the claim it is a candidate of, if any
	}{
		{"owned by worker-a", owners.items, 2, claimUID},
		{"owned by worker-b, not written", changed, 1, ""},
		{"still not written", changed, 10, ""},
		{"written by worker-b", ownedBy("worker-a", "worker-b").items, 2, "claim-b"},
	} {
		owners.items = c.owners
		for range c.passes {
			r.sync(t.Context(), 5)
		}
		got := ""
		if s := sets.sets["set-7"].Spec; s.Candidate {
			got = s.ClaimUID
		}
		if got != c.candidate {
			t.Errorf("%s: a candidate of %q after %d passes, want %q", c.name, got, c.passes, c.candidate)
		}
	}
}

// The leader of term 5 makes set 7 unavailable, and no candidate, once
// the relay of the set's claim and epoch ended: its RelayEpoch is neither
// Registrable nor Draining, or is gone. It does the same while the relay's
// node is lost: its Ready condition is Unknown, or the Node is gone.
func TestUnavailable(t *testing.T) {
	candidate := func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(4, 3)
		s.Candidate = true
	}
	withdrawn := registered(5, 4)
	withdrawn.Available = false
	// A candidate that the leader of term 5 wrote itself.
	own := func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 3)
		s.Candidate = true
	}
	// The relay drains by itself: it stays available and leaves the candidates.
	draining := registered(5, 4)
	other := relayEpoch("Ended")
	other.Name, other.Spec.Epoch = "re-0", strings.Repeat("f", 32)
	for _, c := range []struct {
		name   string
		epochs []v1alpha1.RelayEpoch
		node   corev1.ConditionStatus // of Ready; without it, no Node
		conds  []corev1.NodeCondition // of the Node, in place of Ready alone
		set    func(*v1alpha1.SetAuthoritySpec)
		writes []v1alpha1.SetAuthoritySpec
	}{
		{name: "Registrable, lost", epochs: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}, node: corev1.ConditionUnknown,
			set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		{name: "Draining, lost", epochs: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, node: corev1.ConditionUnknown,
			set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		{name: "Draining, no Node", epochs: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, set: candidate,
			writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		// Only Ready tells whether the node is heard from.
		{name: "Registrable, a Node without conditions", epochs: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}, node: corev1.ConditionTrue,
			conds: []corev1.NodeCondition{}, set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		{name: "Registrable, lost beside another condition", epochs: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}, node: corev1.ConditionTrue,
			conds: []corev1.NodeCondition{{Type: corev1.NodeNetworkUnavailable, Status: corev1.ConditionFalse},
				{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}, set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		// The kubelet reports itself not ready: the node is heard from.
		{name: "Draining, not ready", epochs: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, node: corev1.ConditionFalse, set: own,
			writes: []v1alpha1.SetAuthoritySpec{draining}},
		// A lost node's relay is not registered.
		{name: "not registered, lost", epochs: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}, node: corev1.ConditionUnknown},
		{name: "Ended", epochs: []v1alpha1.RelayEpoch{relayEpoch("Ended")}, set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		{name: "Quarantined", epochs: []v1alpha1.RelayEpoch{relayEpoch("Quarantined")}, set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		{name: "DrainComplete", epochs: []v1alpha1.RelayEpoch{relayEpoch("DrainComplete")}, set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		{name: "gone", set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		{name: "another epoch of the set", epochs: []v1alpha1.RelayEpoch{other}, set: candidate, writes: []v1alpha1.SetAuthoritySpec{withdrawn}},
		// A Draining relay still carries calls.
		{name: "Draining", epochs: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, node: corev1.ConditionTrue, set: own,
			writes: []v1alpha1.SetAuthoritySpec{draining}},
		{name: "Draining, an older epoch ended", epochs: []v1alpha1.RelayEpoch{other, relayEpoch("Draining")}, node: corev1.ConditionTrue,
			set: own, writes: []v1alpha1.SetAuthoritySpec{draining}},
		{name: "withdrawn", epochs: []v1alpha1.RelayEpoch{relayEpoch("Ended")}, set: func(s *v1alpha1.SetAuthoritySpec) { *s = withdrawn }},
		{name: "no relay yet"},
	} {
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(c.set)}}
		kc := fake.NewClientset(runningPod())
		if c.node != "" {
			node := workerA(c.node)
			if c.conds != nil {
				node.Status.Conditions = c.conds
			}
			kc = fake.NewClientset(runningPod(), node)
		}
		var log bytes.Buffer
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: c.epochs}, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(),
			Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.NewTextHandler(&log, nil))}
		r.sync(t.Context(), 5)
		if !slices.Equal(sets.writes, c.writes) || log.Len() != 0 {
			t.Errorf("%s: writes %+v, log %q; want %+v and no log", c.name, sets.writes, log.String(), c.writes)
		}
	}
}

// A set whose availability cannot be written is logged once, not in
// every pass.
func TestUnavailableLogsOnce(t *testing.T) {
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(func(s *v1alpha1.SetAuthoritySpec) { *s = registered(4, 3) })}}
	kc := fake.NewClientset(runningPod()).CoreV1()
	var log bytes.Buffer
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Ended")}}, Sets: sets, Pods: kc, Nodes: kc,
		Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.NewTextHandler(&log, nil))}
	for range 2 {
		// Another writer changes the set between the list and the write.
		sets.before = func(sa *v1alpha1.SetAuthority) { sa.ResourceVersion += "1" }
		r.sync(t.Context(), 5)
	}
	if n := strings.Count(log.String(), "availability of set not written"); n != 1 || len(sets.writes) != 0 {
		t.Errorf("%d warnings in two passes, writes %+v, log %q; want one warning and no write", n, sets.writes, log.String())
	}
}

// Once the node of a relay is back, the leader of term 5 makes the
// relay's set available again: with the candidate when the relay is
// Registrable and Ready, and without it when the relay is Draining.
func TestAvailableAgain(t *testing.T) {
	for _, c := range []struct {
		phase     string
		candidate bool
	}{{"Registrable", true}, {"Draining", false}} {
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 4)
			s.Available = false
		})}}
		kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue))
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch(c.phase)}}, Sets: sets,
			Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
		r.sync(t.Context(), 5)
		want := registered(5, 5)
		want.Candidate = c.candidate
		if !slices.Equal(sets.writes, []v1alpha1.SetAuthoritySpec{want}) {
			t.Errorf("%s: writes %+v, want only %+v", c.phase, sets.writes, want)
		}
	}
}

// The leader of term 5 lists set 7's relay Draining on a node that is
// back, but makes the set available again only if a consistent read still
// finds the epoch running and its relay Pod runs: the relay may have
// ended since the list. A candidate leaves the candidates without the
// read.
func TestAvailableAgainRead(t *testing.T) {
	newer := relayEpoch("Registrable")
	newer.Spec.Epoch = strings.Repeat("e", 32)
	again := registered(5, 5)
	candidate := registered(5, 4)
	candidate.Candidate = true
	withdrawn4, withdrawn5 := registered(4, 3), registered(5, 4)
	withdrawn4.Available, withdrawn5.Available = false, false
	for _, c := range []struct {
		name   string
		set    *v1alpha1.SetAuthoritySpec // unavailable when nil
		read   []v1alpha1.RelayEpoch
		getErr error
		noPod  bool
		writes []v1alpha1.SetAuthoritySpec
		log    string
	}{
		{name: "still Draining", read: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, writes: []v1alpha1.SetAuthoritySpec{again}},
		{name: "Ended", read: []v1alpha1.RelayEpoch{relayEpoch("Ended")}},
		{name: "Draining, no relay Pod", read: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, noPod: true,
			log: "no Pod of UID " + podUID},
		// A deposed leader withdrew it: the set gets this term, still unavailable.
		{name: "Draining, no relay Pod, term 4", set: &withdrawn4, read: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, noPod: true,
			writes: []v1alpha1.SetAuthoritySpec{withdrawn5}, log: "no Pod of UID " + podUID},
		{name: "gone"},
		{name: "a newer epoch", read: []v1alpha1.RelayEpoch{newer}},
		{name: "not read", getErr: errors.New("etcdserver: request timed out"), log: "availability of set not written"},
		{name: "a candidate, not read", set: &candidate, getErr: errors.New("etcdserver: request timed out"),
			writes: []v1alpha1.SetAuthoritySpec{again}},
	} {
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 4)
			s.Available = false
			if c.set != nil {
				*s = *c.set
			}
		})}}
		kc := fake.NewClientset(readyPod(), workerA(corev1.ConditionTrue))
		if c.noPod {
			kc = fake.NewClientset(workerA(corev1.ConditionTrue))
		}
		var log bytes.Buffer
		epochs := &fakeEpochs{items: c.read, listed: []v1alpha1.RelayEpoch{relayEpoch("Draining")}, getErr: c.getErr}
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"},
			Log: slog.New(slog.NewTextHandler(&log, nil))}
		r.sync(t.Context(), 5)
		if !slices.Equal(sets.writes, c.writes) || (c.log == "") != (log.Len() == 0) || !strings.Contains(log.String(), c.log) {
			t.Errorf("%s: writes %+v, log %q; want %+v and log %q", c.name, sets.writes, log.String(), c.writes, c.log)
		}
	}
}

// The executor applies no spec of a deposed leader's term, so the leader
// of term 5 writes each set that has a claim again with its own term. It
// writes no set of a newer term: then it is the deposed one.
func TestMarkAvailableTerm(t *testing.T) {
	withdrawn := registered(4, 3)
	withdrawn.Available = false
	newer := registered(6, 3)
	newer.Available = false
	for _, c := range []struct {
		name, phase string
		set         *v1alpha1.SetAuthoritySpec // nil: no claim
		write       bool
	}{
		{name: "ended, withdrawn by a deposed leader", phase: "Ended", set: &withdrawn, write: true},
		{name: "Draining, written by a deposed leader", phase: "Draining", set: new(registered(4, 3)), write: true},
		{name: "Draining, own term", phase: "Draining", set: new(registered(5, 3))},
		{name: "no claim", phase: "Ended"},
		// This leader is deposed: it writes no lower term over a higher one.
		{name: "ended, a newer term", phase: "Ended", set: new(registered(6, 3))},
		{name: "Draining, a newer term", phase: "Draining", set: &newer},
	} {
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(func(s *v1alpha1.SetAuthoritySpec) {
			if c.set != nil {
				*s = *c.set
			}
		})}}
		kc := fake.NewClientset(workerA(corev1.ConditionTrue))
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch(c.phase)}}, Sets: sets,
			Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
		r.sync(t.Context(), 5)
		var want []v1alpha1.SetAuthoritySpec
		if c.write {
			w := *c.set
			w.Term, w.Revision = 5, 4
			want = []v1alpha1.SetAuthoritySpec{w}
		}
		if !slices.Equal(sets.writes, want) {
			t.Errorf("%s: writes %+v, want %+v", c.name, sets.writes, want)
		}
	}
}

// While the Node cannot be read, the pass writes no set.
func TestRegisterNodeUnread(t *testing.T) {
	kc := fake.NewClientset(runningPod())
	kc.PrependReactor("get", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("etcd is down")
	})
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
	var log bytes.Buffer
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}, Sets: sets,
		Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.NewTextHandler(&log, nil))}
	r.sync(t.Context(), 5)
	if len(sets.writes) != 0 || !strings.Contains(log.String(), "Nodes not read") {
		t.Errorf("writes %+v, log %q; want no write and Nodes not read", sets.writes, log.String())
	}
}

// The error of an epoch is logged once, and again when it changes or
// comes back after a pass without it.
func TestRegisterLogsOnce(t *testing.T) {
	kc := fake.NewClientset(workerA(corev1.ConditionTrue))
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)}}
	var log bytes.Buffer
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}, Sets: sets,
		Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.NewTextHandler(&log, nil))}
	r.sync(t.Context(), 5)
	r.sync(t.Context(), 5)
	// A candidate already: the pass succeeds without reading the Pod.
	sets.sets["set-7"].Spec = registered(5, 3)
	sets.sets["set-7"].Spec.Candidate = true
	r.sync(t.Context(), 5)
	sets.sets["set-7"] = set7(nil)
	r.sync(t.Context(), 5)
	waiting := runningPod()
	waiting.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}
	if _, err := kc.CoreV1().Pods("voip-ns1").Create(t.Context(), waiting, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	r.sync(t.Context(), 5)
	r.sync(t.Context(), 5)
	if strings.Count(log.String(), "no Pod of UID") != 2 || strings.Count(log.String(), "container relay is not running") != 1 {
		t.Errorf("log after six passes %q, want no Pod twice and not running once", log.String())
	}
}

// The write of set 7 is conditional on the read: once another writer
// changed the set since, it conflicts and writes nothing.
func TestRegisterConflict(t *testing.T) {
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)},
		before: func(sa *v1alpha1.SetAuthority) { sa.ResourceVersion = "2" }}
	re := relayEpoch("Registrable")
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{re}}, Sets: sets,
		Pods: fake.NewClientset(runningPod()).CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
	if err := r.register(t.Context(), 5, &re, false); !apierrors.IsConflict(err) || len(sets.writes) != 0 {
		t.Errorf("register = %v, writes %+v; want a conflict and no write", err, sets.writes)
	}
}

// A candidate whose drain is forced is taken out of the candidates, with
// one write in three passes.
func TestRegisterForcedCandidate(t *testing.T) {
	epochs := &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}
	epochs.items[0].Spec.Drain.Force = true
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 3)
		s.Candidate = true
	})}}
	kc := fake.NewClientset(workerA(corev1.ConditionTrue), readyPod())
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
	for range 3 {
		r.sync(t.Context(), 5)
	}
	if want := []v1alpha1.SetAuthoritySpec{registered(5, 4)}; !slices.Equal(sets.writes, want) {
		t.Errorf("writes %+v, want %+v", sets.writes, want)
	}
}

// A set is taken out of the candidates once its relay has stopped: the
// container has terminated, or the Pod is gone. It stays a candidate while
// the Pod is not Ready or is being deleted, and when the namespace the Pod
// was in, or any if no pass found the Pod, cannot be listed. Once it is
// out, the next leader still writes its term.
func TestStoppedCandidate(t *testing.T) {
	terminated, deleting := readyPod(), readyPod()
	terminated.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	deleting.DeletionTimestamp = &metav1.Time{}
	out := []v1alpha1.SetAuthoritySpec{registered(5, 4), registered(6, 5)}
	stays := registered(6, 4)
	stays.Candidate = true
	for _, c := range []struct {
		name  string
		pod   *corev1.Pod // after the first pass, which lists a Ready one; nil when it is gone
		first bool        // the first pass sees pod and fails already
		fails string      // the namespace whose Pods are not listed after the first pass
		force bool
		want  []v1alpha1.SetAuthoritySpec
	}{
		{name: "terminated", pod: terminated, want: out},
		{name: "terminated, drain forced", pod: terminated, force: true, want: out},
		{name: "terminated, other namespace not listed", pod: terminated, fails: "voip-ns0", want: out},
		{name: "gone", want: out},
		{name: "gone, drain forced", force: true, want: out},
		{name: "gone, other namespace not listed", fails: "voip-ns0", want: out},
		{name: "gone, not listed", fails: "voip-ns1"},
		{name: "gone before the first pass", first: true, want: out},
		{name: "gone before the first pass, other namespace not listed", first: true, fails: "voip-ns0"},
		{name: "not Ready", pod: notReadyPod(), want: []v1alpha1.SetAuthoritySpec{stays}},
		{name: "being deleted", pod: deleting},
	} {
		epochs := &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(func(s *v1alpha1.SetAuthoritySpec) {
			*s = registered(5, 3)
			s.Candidate = true
		})}}
		pod, fails := readyPod(), ""
		if c.first {
			pod, fails = c.pod, c.fails
		}
		kc := fake.NewClientset(workerA(corev1.ConditionTrue))
		kc.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
			l := &corev1.PodList{}
			if a.GetNamespace() == fails {
				return true, nil, errors.New("no answer")
			}
			if a.GetNamespace() == "voip-ns1" && pod != nil {
				l.Items = []corev1.Pod{*pod}
			}
			return true, l, nil
		})
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns0", "voip-ns1"}, Log: quiet}
		r.sync(t.Context(), 5)
		pod, fails, epochs.items[0].Spec.Drain.Force = c.pod, c.fails, c.force
		for _, term := range []int64{5, 5, 6, 6} {
			r.sync(t.Context(), term)
		}
		if !slices.Equal(sets.writes, c.want) {
			t.Errorf("%s: writes %+v, want %+v", c.name, sets.writes, c.want)
		}
	}
}

// readyPod is runningPod, Ready.
func readyPod() *corev1.Pod {
	p := runningPod()
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	return p
}

// notReadyPod is runningPod as a kubelet reports it before the readiness
// probe passes.
func notReadyPod() *corev1.Pod {
	p := runningPod()
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
		{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	return p
}

// Under protocol 2 the relay is Ready only after the node pushes
// Registered, once the executor marks the epoch registered, which it does
// only after the set is registered. The Registrar registers the set while
// the Pod is not Ready, and then makes it a candidate. A registration
// that waited for Ready would never come: the test ends after a minute.
func TestRegisterBeforeReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		epochs := &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}}
		kamailio := &epochs.items[0].Status.Kamailio
		// The executor applies each write at once.
		sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": set7(nil)},
			after: func(s v1alpha1.SetAuthoritySpec) { kamailio.Registered, kamailio.Candidate = s.Registered, s.Candidate }}
		kc := fake.NewClientset(notReadyPod(), workerA(corev1.ConditionTrue))
		kc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			if kamailio.Registered {
				return true, &corev1.PodList{Items: []corev1.Pod{*readyPod()}}, nil
			}
			return false, nil, nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: epochs, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: quiet}
		err := r.Run(ctx, 5)
		candidate := registered(5, 3)
		candidate.Candidate = true
		want := []v1alpha1.SetAuthoritySpec{registered(5, 2), candidate}
		if !errors.Is(err, context.DeadlineExceeded) || !slices.Equal(sets.writes, want) || !kamailio.Candidate {
			t.Errorf("Run = %v, writes %+v, status.kamailio %+v; want registered, then a candidate", err, sets.writes, *kamailio)
		}
	})
}

// One pass looks at every epoch and set, whatever it finds of those before:
// one without a set, one that ended, one on a lost node and one whose
// relay has stopped. It withdraws the sets of these three.
func TestRegisterEachSet(t *testing.T) {
	sets, epochs, owners := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{}}, &fakeEpochs{}, &fakeOwners{}
	objs := []runtime.Object{workerA(corev1.ConditionTrue), nodeB()}
	relays := []struct {
		phase, node        string
		available, stopped bool
	}{
		{"Registrable", "worker-a", false, false},
		{"Ended", "worker-a", false, false},
		{"Registrable", "worker-lost", false, false},
		{"Registrable", "worker-a", true, false},
		{"Registrable", "worker-b", true, true},
	}
	for i, c := range relays {
		id := fmt.Sprint(i + 1)
		re, p := relayB(c.phase, 1)
		re.Name, re.Spec.Node, re.Spec.Block, re.Spec.SetID = "re-"+id, c.node, "block-"+id, int32(i+1)
		re.Spec.PodUID, re.Spec.ClaimUID, re.Spec.Epoch = "pod-"+id, "claim-"+id, strings.Repeat(id, 32)
		p.Name, p.UID, p.Spec.NodeName = "relay-"+id, types.UID("pod-"+id), c.node
		if c.stopped {
			p.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
		}
		epochs.items, objs = append(epochs.items, re), append(objs, p)
		eo := ownedBy(c.node).items[0]
		eo.Spec.Blocks = []v1alpha1.BlockEntry{{Name: re.Spec.Block, KamailioSetID: re.Spec.SetID}}
		owners.items = append(owners.items, eo)
		if i == 0 {
			continue
		}
		sa := set7(func(s *v1alpha1.SetAuthoritySpec) {
			if i != 3 {
				*s = v1alpha1.SetAuthoritySpec{Revision: 1, Term: 4, ClaimUID: re.Spec.ClaimUID, Epoch: re.Spec.Epoch, Registered: true, Available: true, Candidate: true}
			}
			s.SetID = re.Spec.SetID
		})
		sa.Name = v1alpha1.SetAuthorityName(re.Spec.SetID)
		sets.sets[sa.Name] = sa
	}
	kc := fake.NewClientset(objs...)
	r := &Registrar{Requests: &fakeRequests{}, Owners: owners, Epochs: epochs, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(),
		Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.DiscardHandler)}
	r.sync(t.Context(), 5)
	for i, c := range relays[1:] {
		s := sets.sets[v1alpha1.SetAuthorityName(int32(i+2))].Spec
		if s.Term != 5 || !s.Registered || s.Available != c.available || s.Candidate {
			t.Errorf("set %d: %+v, want it at term 5, available %t and no candidate", i+2, s, c.available)
		}
	}
}

// A set of the epoch under another claim starts anew with the claim of its
// RelayEpoch.
func TestRegisterOtherClaim(t *testing.T) {
	sa := set7(func(s *v1alpha1.SetAuthoritySpec) {
		*s = registered(5, 3)
		s.ClaimUID, s.Candidate, s.EndCalls = "claim-x", true, 2
	})
	sets := &fakeSets{sets: map[string]*v1alpha1.SetAuthority{"set-7": sa}}
	kc := fake.NewClientset(notReadyPod(), workerA(corev1.ConditionTrue))
	r := &Registrar{Requests: &fakeRequests{}, Owners: ownedBy("worker-a"), Epochs: &fakeEpochs{items: []v1alpha1.RelayEpoch{relayEpoch("Registrable")}},
		Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{"voip-ns1"}, Log: slog.New(slog.DiscardHandler)}
	r.sync(t.Context(), 5)
	if want := registered(5, 4); len(sets.writes) == 0 || sets.writes[0] != want {
		t.Errorf("writes %+v, want first %+v", sets.writes, want)
	}
}
