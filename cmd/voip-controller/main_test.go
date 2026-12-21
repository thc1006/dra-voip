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

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeClient's watch ends at once.
type fakeClient struct {
	mu     sync.Mutex
	events []string
}

func (f *fakeClient) Watch(context.Context) (<-chan controller.Ownership, error) {
	c := make(chan controller.Ownership)
	close(c)
	return c, nil
}

func (f *fakeClient) Answer(context.Context, string, string, controller.Witness) error { return nil }

func (f *fakeClient) Warn(_ context.Context, reason, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, reason)
	return nil
}

// fakeRelays is a Relay API whose Relays never change.
type fakeRelays []v1alpha1.Relay

func (f fakeRelays) List(context.Context, string, metav1.ListOptions) (*v1alpha1.RelayList, error) {
	return &v1alpha1.RelayList{Items: f}, nil
}

func (fakeRelays) Watch(context.Context, string, metav1.ListOptions) (watch.Interface, error) {
	return watch.NewFake(), nil
}

func (fakeRelays) UpdateStatus(_ context.Context, rl *v1alpha1.Relay) (*v1alpha1.Relay, error) {
	return rl, nil
}

func (fakeRelays) IsWatchListSemanticsUnSupported() bool { return true }

// keptRelays is one Relay whose status keeps what is written to it. It
// records how many Pods the relay had aborted when a write stopped it.
type keptRelays struct {
	mu      sync.Mutex
	relay   v1alpha1.Relay
	stopped int
}

func (k *keptRelays) List(context.Context, string, metav1.ListOptions) (*v1alpha1.RelayList, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return &v1alpha1.RelayList{Items: []v1alpha1.Relay{*k.relay.DeepCopy()}}, nil
}

func (*keptRelays) Watch(context.Context, string, metav1.ListOptions) (watch.Interface, error) {
	return watch.NewFake(), nil
}

func (k *keptRelays) UpdateStatus(_ context.Context, rl *v1alpha1.Relay) (*v1alpha1.Relay, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.relay.Status = *rl.Status.DeepCopy()
	if c := meta.FindStatusCondition(rl.Status.Conditions, v1alpha1.RelayStopped); c != nil && c.Reason == "StartAborted" && k.stopped == 0 {
		k.stopped = len(rl.Status.AbortedPodUIDs)
	}
	return rl, nil
}

func (*keptRelays) IsWatchListSemanticsUnSupported() bool { return true }

// connect makes newClient return cl, with the cluster it returns.
func connect(t *testing.T, cl *clients) *fake.Clientset {
	t.Setenv("POD_NAMESPACE", "dra-voip-system")
	// With the ledger, the relays send no Event. The relays' node is Ready.
	kc := fake.NewClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays-ledger", Namespace: "voip-ns1"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a"},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}})
	old := newClient
	t.Cleanup(func() { newClient = old })
	newClient = func(string) (*clients, error) {
		if cl == nil {
			t.Error("connected to the cluster")
			return nil, errors.New("no client")
		}
		cl.kc = kc
		if cl.relays == nil {
			cl.relays = fakeRelays{}
		}
		return cl, nil
	}
	return kc
}

func TestMainWitnessSourceRequired(t *testing.T) {
	connect(t, nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--witness-source is required"},
		{[]string{"--witness-source", ""}, "--witness-source is required"},
		{[]string{"--witness-source", "bogus"}, `"bogus" is neither`},
		{[]string{"--witness-source=kamailio", "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h"}, "--control-term is required"},
		{[]string{"--witness-source=none", "--control-term=kamailio-0"}, "--control-term is required"},
		{[]string{"--witness-source=none", "extra"}, `unexpected argument "extra"`},
		{[]string{"--witness-source=none", "--bogus"}, "-bogus"},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1", "--relay-image=r"}, "needs --relay-image, --rtpengine-image and --relay-rules"},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e"}, "and --relay-rules"},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h"}, `"voip-ns1," has an empty namespace`},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h"}, "lists voip-ns1 twice"},
		{[]string{"--witness-source=none", "--managed-namespaces=Voip_ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h"}, `"Voip_ns1" is not a namespace name`},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,dra-voip-system", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h"}, `own namespace "dra-voip-system"`},
		{[]string{"--witness-source=none", "--relay-protocol=3"}, "--relay-protocol 3"},
		{[]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--relay-protocol=2", "--relay-demo-media"}, "--relay-protocol 2: 1, or 2 with"},
		{[]string{"--witness-source=none", "--relay-protocol=2"}, "--relay-protocol 2: 1, or 2 with --witness-source kamailio"},
		{[]string{"--witness-source=none", "--metrics-address=8080"}, `--metrics-address "8080": not an ip:port`},
		{[]string{"--witness-source=none", "--metrics-address=:8080"}, `--metrics-address ":8080": no IP`},
		{[]string{"--witness-source=none", "--metrics-address=0.0.0.0:8080"}, `--metrics-address "0.0.0.0:8080": not one address and port`},
		{[]string{"--witness-source=none", "--metrics-address=[::]:8080"}, `--metrics-address "[::]:8080": not one address and port`},
		{[]string{"--witness-source=none", "--relay-max-starts=0"}, "--relay-max-starts 0: 1 to 64"},
		{[]string{"--witness-source=none", "--relay-max-starts=65"}, "--relay-max-starts 65: 1 to 64"},
	} {
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, rc, stderr.String())
		}
	}
}

func TestMainRunsWitnesses(t *testing.T) {
	relays := []string{"--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-demo-media"}
	for _, tc := range []struct {
		args   []string
		want   string
		events int
	}{
		{[]string{"--witness-source=none"}, "watch of EndpointOwnerships ended", 1},
		// RelayDemoMedia and WitnessSourceNone.
		{append([]string{"--witness-source=none"}, relays...), "watch of EndpointOwnerships ended", 2},
	} {
		c := &fakeClient{}
		connect(t, &clients{c: c})
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != 1 || !strings.Contains(stderr.String(), tc.want) || len(c.events) != tc.events {
			t.Errorf("%q: exit %d, events %q, stderr %q", tc.args, rc, c.events, stderr.String())
		}
	}
}

// signalClient's watch interrupts the process. With err, it then fails
// once the interrupt has ended its context; without, it stays open.
type signalClient struct {
	fakeClient
	err error
}

func (s *signalClient) Watch(ctx context.Context) (<-chan controller.Ownership, error) {
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		return nil, err
	}
	if s.err != nil {
		<-ctx.Done()
		return nil, s.err
	}
	return make(chan controller.Ownership), nil
}

// A signal ends the controller with 0, unless an error of its own
// comes with it.
func TestMainStopsOnSignal(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{nil, 0},
		{context.Canceled, 0},
		{errors.New("watch failed"), 1},
	} {
		connect(t, &clients{c: &signalClient{err: c.err}})
		var stderr bytes.Buffer
		rc := run([]string{"--witness-source", "none"}, &stderr)
		if rc != c.want || (c.want == 0) == strings.Contains(stderr.String(), "voip-controller:") {
			t.Errorf("watch error %v: exit %d, stderr %q; want %d", c.err, rc, stderr.String(), c.want)
		}
	}
}

// stopClient's watch hands its context to a relay's Pod create and ends
// once that create has begun.
type stopClient struct {
	fakeClient
	ctx     chan context.Context
	creates chan struct{}
}

func (s *stopClient) Watch(ctx context.Context) (<-chan controller.Ownership, error) {
	s.ctx <- ctx
	<-s.creates
	return s.fakeClient.Watch(ctx)
}

// A relay's Pod create in flight when the controller stops ends before
// run returns.
func TestMainWaitsForRelays(t *testing.T) {
	c := &stopClient{ctx: make(chan context.Context, 1), creates: make(chan struct{})}
	relays := fakeRelays{{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1"}}}
	kc := connect(t, &clients{c: c, relays: relays})
	// No lock: only run's wait orders the write before the read, and
	// -race fails the test without it.
	created := false
	kc.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		close(c.creates)
		<-(<-c.ctx).Done()
		created = true
		return false, nil, nil
	})
	args := []string{"--witness-source=none", "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h"}
	if rc := run(args, io.Discard); rc != 1 || !created {
		t.Errorf("exit %d, Pod create ended before run returned: %t; want 1 and true", rc, created)
	}
}

// --relay-start-deadline and --relay-max-starts reach the relays: each
// bound Pod that is not prepared is deleted at the first report after the
// deadline, and the relay is stopped after its last start, the third
// without the flag.
func TestMainPassesStartDeadline(t *testing.T) {
	for flag, want := range map[string]int{"--relay-max-starts=1": 1, "": 3} {
		c := &stopClient{ctx: make(chan context.Context, 1), creates: make(chan struct{})}
		relays := &keptRelays{relay: v1alpha1.Relay{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1"}}}
		kc := connect(t, &clients{c: c, relays: relays})
		kc.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
			p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
			p.Spec.NodeName, p.Status.Phase = "worker", corev1.PodPending
			return true, p, kc.Tracker().Create(a.GetResource(), p, a.GetNamespace())
		})
		stop := sync.OnceFunc(func() { close(c.creates) })
		kc.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			relays.mu.Lock()
			defer relays.mu.Unlock()
			if relays.stopped > 0 {
				stop()
			}
			return false, nil, nil
		})
		// Without the deadline no report deletes a Pod.
		timer := time.AfterFunc(20*time.Second, stop)
		args := []string{"--witness-source=none", "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h",
			"--relay-start-deadline=1ns"}
		if flag != "" {
			args = append(args, flag)
		}
		rc := run(args, io.Discard)
		timer.Stop()
		relays.mu.Lock()
		if rc != 1 || relays.stopped != want {
			t.Errorf("%q: exit %d, stopped after %d aborts; want 1 and %d within 20 s", flag, rc, relays.stopped, want)
		}
		relays.mu.Unlock()
	}
}

func TestMainNeedsOwnPod(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "kubeconfig")
	kc := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: 'https://127.0.0.1:1'}}]\n" +
		"contexts: [{name: c, context: {cluster: c, user: u}}]\ncurrent-context: c\nusers: [{name: u, user: {}}]\n"
	if err := os.WriteFile(cfg, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POD_NAME", "")
	t.Setenv("POD_NAMESPACE", "dra-voip-system")
	var stderr bytes.Buffer
	if rc := run([]string{"--witness-source=none", "--kubeconfig", cfg}, &stderr); rc != 1 || !strings.Contains(stderr.String(), "POD_NAMESPACE and POD_NAME") {
		t.Errorf("exit %d, stderr %q", rc, stderr.String())
	}
}

// watchless fails the test when the controller watches the records.
type watchless struct {
	fakeClient
	t *testing.T
}

func (w *watchless) Watch(ctx context.Context) (<-chan controller.Ownership, error) {
	w.t.Error("voip-controller answers witnesses with --witness-source kamailio")
	return w.fakeClient.Watch(ctx)
}

// interruptTerms holds a ControlTerm of term 4. Its Update interrupts the
// process.
type interruptTerms struct {
	ct     v1alpha1.ControlTerm
	writes []int64
}

func (f *interruptTerms) Get(context.Context, string) (*v1alpha1.ControlTerm, error) {
	return f.ct.DeepCopy(), nil
}

func (f *interruptTerms) Update(_ context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	f.writes = append(f.writes, ct.Spec.Term)
	f.ct.Spec = ct.Spec
	return f.ct.DeepCopy(), syscall.Kill(os.Getpid(), syscall.SIGINT)
}

// With --witness-source kamailio the controller takes the Lease and raises
// the term instead of answering witnesses.
func TestMainLeads(t *testing.T) {
	terms := &interruptTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}}
	kc := connect(t, &clients{c: &watchless{t: t}, terms: terms})
	t.Setenv("POD_NAME", "voip-controller-a")
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0"}, &stderr)
	if rc != 0 || !slices.Equal(terms.writes, []int64{5}) || strings.Count(stderr.String(), "no --managed-namespaces") != 1 {
		t.Errorf("exit %d, term writes %v, stderr %q; want 0, one write of 5 and the missing namespaces logged once", rc, terms.writes, stderr.String())
	}
	l, err := kc.CoordinationV1().Leases("dra-voip-system").Get(t.Context(), "voip-controller", metav1.GetOptions{})
	if err != nil || l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity != "voip-controller-a" {
		t.Errorf("Lease %+v, %v; want it held by voip-controller-a", l, err)
	}
}

// ackTerms holds a ControlTerm whose executor acknowledges each term at
// once.
type ackTerms struct{ ct v1alpha1.ControlTerm }

func (f *ackTerms) Get(context.Context, string) (*v1alpha1.ControlTerm, error) {
	ct := f.ct.DeepCopy()
	ct.Status.FenceAck.Term = ct.Spec.Term
	return ct, nil
}

func (f *ackTerms) Update(_ context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	f.ct.Spec = ct.Spec
	return f.ct.DeepCopy(), nil
}

// oneEpoch lists its one RelayEpoch.
type oneEpoch struct{ re v1alpha1.RelayEpoch }

func (o oneEpoch) Get(context.Context, string) (*v1alpha1.RelayEpoch, error) {
	return o.re.DeepCopy(), nil
}

func (o oneEpoch) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	return &v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{*o.re.DeepCopy()}}, nil
}

// interruptSets holds one SetAuthority, which the Registrar and the
// Drainer share. Its Update interrupts the process.
type interruptSets struct {
	mu     sync.Mutex
	sa     v1alpha1.SetAuthority
	writes []v1alpha1.SetAuthoritySpec
}

func (f *interruptSets) Get(context.Context, string) (*v1alpha1.SetAuthority, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sa.DeepCopy(), nil
}

func (f *interruptSets) List(context.Context, metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &v1alpha1.SetAuthorityList{Items: []v1alpha1.SetAuthority{*f.sa.DeepCopy()}}, nil
}

func (f *interruptSets) Update(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, sa.Spec)
	f.sa.Spec = sa.Spec
	return f.sa.DeepCopy(), syscall.Kill(os.Getpid(), syscall.SIGINT)
}

// drainRequests holds RelayDrain requests; their status is not kept.
type drainRequests struct{ items []v1alpha1.RelayDrain }

func (d drainRequests) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayDrainList, error) {
	return (&v1alpha1.RelayDrainList{Items: d.items}).DeepCopy(), nil
}

func (d drainRequests) UpdateStatus(_ context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	return rd, nil
}

// lateRequests interrupts the process at the first List, which returns
// only a while after its context ended.
type lateRequests struct{ returned atomic.Bool }

func (r *lateRequests) List(ctx context.Context, _ metav1.ListOptions) (*v1alpha1.RelayDrainList, error) {
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		return nil, err
	}
	<-ctx.Done()
	for range 1000 {
		goruntime.Gosched()
	}
	r.returned.Store(true)
	return nil, ctx.Err()
}

func (r *lateRequests) UpdateStatus(_ context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	return rd, nil
}

// The process ends only once the Drainer's pass has returned.
func TestMainWaitsForDrainer(t *testing.T) {
	requests := &lateRequests{}
	connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		epochs: oneEpoch{}, sets: &interruptSets{}, requests: requests})
	t.Setenv("POD_NAME", "voip-controller-a")
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--managed-namespaces=voip-ns1",
		"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-protocol=2"}, &stderr)
	if rc != 0 || !requests.returned.Load() {
		t.Errorf("exit %d, the Drainer's List returned %v, stderr %q; want 0 after it returned", rc, requests.returned.Load(), stderr.String())
	}
}

// Once fenced, the leader registers, with its term, the set of a relay
// that runs in a managed namespace.
func TestMainRegisters(t *testing.T) {
	re := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"},
		Spec:   v1alpha1.RelayEpochSpec{Node: "worker-a", ClaimUID: "claim-1", PodUID: "pod-1", Epoch: strings.Repeat("e", 32), SetID: 7},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}
	sets := &interruptSets{sa: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 1}}}
	kc := connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		epochs: oneEpoch{re}, sets: sets, requests: drainRequests{}})
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", UID: "pod-1"},
		Spec: corev1.PodSpec{NodeName: "worker-a"},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "relay",
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
	if _, err := kc.CoreV1().Pods("voip-ns1").Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// The ledger admitted the relay, so it is not reported lost.
	ledger := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays-ledger", Namespace: "voip-ns1"}, Data: map[string]string{"relay-1": "pod-1"}}
	if _, err := kc.CoreV1().ConfigMaps("voip-ns1").Update(t.Context(), ledger, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POD_NAME", "voip-controller-a")
	// Without a write, the process ends in 30 s.
	timer := time.AfterFunc(30*time.Second, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGINT) })
	defer timer.Stop()
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--managed-namespaces=voip-ns1",
		"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-protocol=2"}, &stderr)
	want := v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 2, Term: 5,
		ClaimUID: "claim-1", Epoch: strings.Repeat("e", 32), Registered: true, Available: true}
	if rc != 0 || !slices.Equal(sets.writes, []v1alpha1.SetAuthoritySpec{want}) {
		t.Errorf("exit %d, set writes %+v, stderr %q; want 0 and %+v", rc, sets.writes, stderr.String(), want)
	}
}

// The leader also carries out a RelayDrain: it first takes the relay's
// set out of the candidates.
func TestMainDrains(t *testing.T) {
	re := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"},
		Spec:   v1alpha1.RelayEpochSpec{Node: "worker-a", ClaimUID: "claim-1", PodUID: "pod-1", Epoch: strings.Repeat("e", 32), SetID: 7},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}
	candidate := v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 2, Term: 5,
		ClaimUID: "claim-1", Epoch: strings.Repeat("e", 32), Registered: true, Candidate: true}
	sets := &interruptSets{sa: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"}, Spec: candidate}}
	rd := v1alpha1.RelayDrain{ObjectMeta: metav1.ObjectMeta{Name: "rd-1"},
		Spec: v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "voip-ns1", Name: "relay-1", UID: "pod-1"}}}}
	// For a node's request the Drainer reads that Node.
	node := v1alpha1.RelayDrain{ObjectMeta: metav1.ObjectMeta{Name: "rd-0"}, Spec: v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Node: "worker-b"}}}
	connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		epochs: oneEpoch{re}, sets: sets, requests: drainRequests{[]v1alpha1.RelayDrain{node, rd}}})
	t.Setenv("POD_NAME", "voip-controller-a")
	// Without a write, the process ends in 30 s.
	timer := time.AfterFunc(30*time.Second, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGINT) })
	defer timer.Stop()
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--managed-namespaces=voip-ns1",
		"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-protocol=2"}, &stderr)
	want := candidate
	want.Revision, want.Candidate, want.Drained = 3, false, true
	if rc != 0 || !slices.Equal(sets.writes, []v1alpha1.SetAuthoritySpec{want}) {
		t.Errorf("exit %d, set writes %+v, stderr %q; want 0 and %+v", rc, sets.writes, stderr.String(), want)
	}
}

// scrapeClient's watch scrapes url and then ends.
type scrapeClient struct {
	fakeClient
	url     string
	scraped string
}

func (s *scrapeClient) Watch(ctx context.Context) (<-chan controller.Ownership, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	s.scraped = string(b)
	if err != nil {
		return nil, err
	}
	return s.fakeClient.Watch(ctx)
}

// With --metrics-address the controller serves its metrics there until
// run returns.
func TestMainServesMetrics(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()
	c := &scrapeClient{url: "http://" + addr + "/metrics"}
	connect(t, &clients{c: c})
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=none", "--metrics-address=" + addr}, &stderr)
	if rc != 1 || !strings.Contains(c.scraped, "\ngo_goroutines ") || !strings.Contains(c.scraped, "\ndra_voip_controller_allocation_to_ready_seconds_count ") ||
		!strings.Contains(c.scraped, "\ndra_voip_controller_relay_starts_timed_out_total ") {
		t.Errorf("exit %d, stderr %q, scraped %d bytes; want 1, the Go metrics and the controller's", rc, &stderr, len(c.scraped))
	}
	if conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr); err == nil {
		_ = conn.Close()
		t.Errorf("metrics listener %s still open after run returned", addr)
	}
}

// A --metrics-address that cannot be bound stops the start.
func TestMainMetricsAddressInUse(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	connect(t, &clients{c: &fakeClient{}})
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=none", "--metrics-address=" + held.Addr().String()}, &stderr)
	if got := stderr.String(); rc != 1 || strings.Count(got, "\n") != 1 || !strings.Contains(got, syscall.EADDRINUSE.Error()) {
		t.Errorf("exit %d, stderr %q; want 1 and only %v", rc, got, syscall.EADDRINUSE)
	}
}
