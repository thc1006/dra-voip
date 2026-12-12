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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeClient's watch ends at once.
type fakeClient struct{ events []string }

func (f *fakeClient) Watch(context.Context) (<-chan controller.Ownership, error) {
	c := make(chan controller.Ownership)
	close(c)
	return c, nil
}

func (f *fakeClient) Answer(context.Context, string, string, controller.Witness) error { return nil }

func (f *fakeClient) Warn(_ context.Context, reason, _ string) error {
	f.events = append(f.events, reason)
	return nil
}

// connect makes newClient return c, terms and the cluster it returns.
func connect(t *testing.T, c controller.Client, terms controller.ControlTerms) *fake.Clientset {
	t.Setenv("POD_NAMESPACE", "dra-voip-system")
	// With the ledger, the relays send no Event.
	kc := fake.NewClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays-ledger", Namespace: "voip-ns1"}})
	old := newClient
	t.Cleanup(func() { newClient = old })
	newClient = func(string) (controller.Client, kubernetes.Interface, controller.ControlTerms, error) {
		if c == nil {
			t.Error("connected to the cluster")
			return nil, nil, nil, errors.New("no client")
		}
		return c, kc, terms, nil
	}
	return kc
}

func TestMainWitnessSourceRequired(t *testing.T) {
	connect(t, nil, nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--witness-source is required"},
		{[]string{"--witness-source", ""}, "--witness-source is required"},
		{[]string{"--witness-source", "bogus"}, `"bogus" is neither`},
		{[]string{"--witness-source=kamailio", "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e"}, "--control-term is required"},
		{[]string{"--witness-source=none", "--control-term=kamailio-0"}, "--control-term is required"},
		{[]string{"--witness-source=none", "extra"}, `unexpected argument "extra"`},
		{[]string{"--witness-source=none", "--bogus"}, "-bogus"},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1", "--relay-image=r"}, "needs --relay-image and --rtpengine-image"},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,", "--relay-image=r", "--rtpengine-image=e"}, `"voip-ns1," has an empty namespace`},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,voip-ns1", "--relay-image=r", "--rtpengine-image=e"}, "lists voip-ns1 twice"},
		{[]string{"--witness-source=none", "--managed-namespaces=Voip_ns1", "--relay-image=r", "--rtpengine-image=e"}, `"Voip_ns1" is not a namespace name`},
		{[]string{"--witness-source=none", "--managed-namespaces=voip-ns1,dra-voip-system", "--relay-image=r", "--rtpengine-image=e"}, `own namespace "dra-voip-system"`},
	} {
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, rc, stderr.String())
		}
	}
}

func TestMainRunsWitnesses(t *testing.T) {
	relays := []string{"--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-demo-media"}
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
		connect(t, c, nil)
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
		connect(t, &signalClient{err: c.err}, nil)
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
	kc := connect(t, c, nil)
	input := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays", Namespace: "voip-ns1"}, Data: map[string]string{"relay-1": ""}}
	if _, err := kc.CoreV1().ConfigMaps("voip-ns1").Create(t.Context(), input, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// No lock: only run's wait orders the write before the read, and
	// -race fails the test without it.
	created := false
	kc.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		close(c.creates)
		<-(<-c.ctx).Done()
		created = true
		return false, nil, nil
	})
	args := []string{"--witness-source=none", "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e"}
	if rc := run(args, io.Discard); rc != 1 || !created {
		t.Errorf("exit %d, Pod create ended before run returned: %t; want 1 and true", rc, created)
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
	kc := connect(t, &watchless{t: t}, terms)
	t.Setenv("POD_NAME", "voip-controller-a")
	var stderr bytes.Buffer
	if rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0"}, &stderr); rc != 0 || !slices.Equal(terms.writes, []int64{5}) {
		t.Errorf("exit %d, term writes %v, stderr %q; want 0 and one write of 5", rc, terms.writes, stderr.String())
	}
	l, err := kc.CoordinationV1().Leases("dra-voip-system").Get(t.Context(), "voip-controller", metav1.GetOptions{})
	if err != nil || l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity != "voip-controller-a" {
		t.Errorf("Lease %+v, %v; want it held by voip-controller-a", l, err)
	}
}
