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
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/metrics"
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
	newClient = func(string, *slog.Logger) (*clients, error) {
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
		{[]string{"--witness-source=none", "--relay-toleration-seconds=-1"}, "--relay-toleration-seconds -1: 0 or more"},
		{[]string{"--witness-source=none", `--relay-tolerations=[{"taint":"media"}]`}, `unknown field "taint"`},
		{[]string{"--witness-source=none", `--relay-resources={"request":{"cpu":1}}`}, `unknown field "request"`},
		{[]string{"--witness-source=none", `--relay-resources={"requests":{"cpu":"1 core"}}`}, "for flag -relay-resources: "},
		{[]string{"--witness-source=none", `--relay-resources={"claims":[{"name":"gpu"}]}`}, "a relay's only claim is its block's"},
		{[]string{"--witness-source=none", `--relay-resources={"requests":{"cpu":"100m","memory":"128Mi"},"limits":{"cpu":1,"memory":"64Mi"}}`},
			"--relay-resources: requests.memory 128Mi is above limits.memory 64Mi"},
		{[]string{"--witness-source=none", "--relay-max-starts=0"}, "--relay-max-starts 0: 1 to 64"},
		{[]string{"--witness-source=none", "--relay-max-starts=65"}, "--relay-max-starts 65: 1 to 64"},
		{[]string{"--witness-source=none", "--relay-termination-grace-period=59"}, "--relay-termination-grace-period 59: 60 at least"},
		{[]string{"--witness-source=none", "--call-limit=59s"}, "--call-limit 59s: 1m0s to 4h0m0s"},
		{[]string{"--witness-source=none", "--call-limit=14401s"}, "--call-limit 4h0m1s: 1m0s to 4h0m0s"},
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
			// As from the API server: an aborted Pod is told from the next by its UID.
			p.UID, p.Spec.NodeName, p.Status.Phase = uuid.NewUUID(), "worker", corev1.PodPending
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

// Each --relay-* flag of a relay Pod reaches the Pod the controller creates,
// and --relay-rules the relays' ledger.
func TestMainPassesRelayFlags(t *testing.T) {
	bin := "/opt/voip-relay/voip-relay"
	for _, c := range []struct {
		flags string
		want  []string
		stay  int64
		cpu   string
		taint string
	}{
		{"", []string{bin, "run"}, 300, "0", ""},
		{"--relay-demo-media", []string{bin, "run", "--demo-media"}, 300, "0", ""},
		{"--relay-protocol=2", []string{bin, "run", "--protocol=2", "--termination-grace-period=600"}, 300, "0", ""},
		{"--relay-protocol=2 --relay-termination-grace-period=90", []string{bin, "run", "--protocol=2", "--termination-grace-period=90"}, 300, "0", ""},
		{"--relay-accept-rtpengine-version=mr12.5.1.31", []string{bin, "run", "--accept-rtpengine-version=mr12.5.1.31"}, 300, "0", ""},
		{"--relay-toleration-seconds=60", []string{bin, "run"}, 60, "0", ""},
		{"--relay-toleration-seconds=0", []string{bin, "run"}, 0, "0", ""},
		{`--relay-resources={"requests":{"cpu":"250m"}}`, []string{bin, "run"}, 300, "250m", ""},
		{`--relay-tolerations=[{"key":"media","operator":"Exists"}]`, []string{bin, "run"}, 300, "0", "media"},
	} {
		relays := fakeRelays{{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1"}}}
		kc := connect(t, &clients{c: &watchless{t: t}, relays: relays, terms: &ackTerms{held: true}})
		t.Setenv("POD_NAME", "voip-controller-a")
		var pod *corev1.Pod
		kc.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if pod == nil {
				pod = a.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
				return false, nil, syscall.Kill(os.Getpid(), syscall.SIGINT)
			}
			return false, nil, nil
		})
		args := append([]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--managed-namespaces=voip-ns1",
			"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h"}, strings.Fields(c.flags)...)
		if rc := run(args, io.Discard); rc != 0 || pod == nil {
			t.Fatalf("%q: exit %d, Pod %v; want 0 and a relay Pod", c.flags, rc, pod)
		}
		if got := pod.Spec.Containers[0]; got.Image != "e" || pod.Spec.InitContainers[0].Image != "r" || !slices.Equal(got.Command, c.want) {
			t.Errorf("%q: images %s and %s, command %q; want r, e and %q", c.flags, pod.Spec.InitContainers[0].Image, got.Image, got.Command, c.want)
		}
		if cpu := pod.Spec.Containers[0].Resources.Requests.Cpu(); cpu.String() != c.cpu {
			t.Errorf("%q: CPU request %v, want %s", c.flags, cpu, c.cpu)
		}
		tol := pod.Spec.Tolerations
		if c.taint != "" {
			if last := tol[len(tol)-1]; last.Key != c.taint || last.Operator != corev1.TolerationOpExists {
				t.Errorf("%q: tolerations %+v, want one of the taint %s last", c.flags, tol, c.taint)
			}
			tol = tol[:len(tol)-1]
		}
		if len(tol) != 2 || *tol[0].TolerationSeconds != c.stay || *tol[1].TolerationSeconds != c.stay {
			t.Errorf("%q: tolerations %+v, want two of %d s", c.flags, tol, c.stay)
		}
		l, err := kc.CoreV1().ConfigMaps("voip-ns1").Get(t.Context(), "voip-relays-ledger", metav1.GetOptions{})
		if err != nil || l.Annotations["dra.voip/relay-rules"] != "h" {
			t.Errorf("%q: ledger %v, %v; want rules h", c.flags, l, err)
		}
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

// The controller exports how far its clock is from the API server's Date,
// and warns when its clock is 2 s or 10 s behind, not when it is 1 s behind.
func TestNewClientWatchesClock(t *testing.T) {
	// The Date is as many seconds ahead as the name of the object read.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ahead, _ := strconv.Atoi(path.Base(r.URL.Path))
		w.Header().Set("Date", time.Now().Add(time.Duration(ahead)*time.Second).UTC().Format(http.TimeFormat))
		http.NotFound(w, nil)
	}))
	defer srv.Close()
	cfg := filepath.Join(t.TempDir(), "kubeconfig")
	kc := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: '" + srv.URL + "'}}]\n" +
		"contexts: [{name: c, context: {cluster: c, user: u}}]\ncurrent-context: c\nusers: [{name: u, user: {}}]\n"
	if err := os.WriteFile(cfg, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POD_NAME", "voip-controller-0")
	t.Setenv("POD_NAMESPACE", "dra-voip-system")
	var log bytes.Buffer
	cl, err := newClient(cfg, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	const warning = "differs from the API server"
	// Whole-second Dates make 1 s behind read as -2 s now and then.
	_, _ = cl.kc.CoreV1().Namespaces().Get(t.Context(), "1", metav1.GetOptions{})
	if got := testutil.ToFloat64(metrics.ControllerClockOffsetSeconds); got > -2 && strings.Contains(log.String(), warning) {
		t.Errorf("clock offset %v s: warning in %q, want none within the margin", got, log.String())
	}
	_, _ = cl.kc.CoreV1().Namespaces().Get(t.Context(), "10", metav1.GetOptions{})
	if got := testutil.ToFloat64(metrics.ControllerClockOffsetSeconds); got < -11 || got > -9 {
		t.Errorf("clock offset %v s, want about -10", got)
	}
	const name = "dra_voip_controller_clock_offset_seconds"
	if n, err := testutil.GatherAndCount(metrics.NewRegistry(metrics.Controller()...), name); n != 1 || err != nil {
		t.Errorf("%s served %d times, %v; want once", name, n, err)
	}
	if n := strings.Count(log.String(), warning); n != 1 {
		t.Errorf("%d warnings in %q, want one", n, log.String())
	}
	// A fresh client warns at 2 s behind, which reads as -1 s now and then.
	log.Reset()
	if cl, err = newClient(cfg, slog.New(slog.NewTextHandler(&log, nil))); err != nil {
		t.Fatal(err)
	}
	_, _ = cl.kc.CoreV1().Namespaces().Get(t.Context(), "2", metav1.GetOptions{})
	if got := testutil.ToFloat64(metrics.ControllerClockOffsetSeconds); got < -1 && strings.Count(log.String(), warning) != 1 {
		t.Errorf("clock offset %v s: %q, want one warning past the margin", got, log.String())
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
// process, after it gets readyz, if set.
type interruptTerms struct {
	ct     v1alpha1.ControlTerm
	writes []int64
	readyz string
	ready  []int
}

func (f *interruptTerms) Get(context.Context, string) (*v1alpha1.ControlTerm, error) {
	return f.ct.DeepCopy(), nil
}

func (f *interruptTerms) Update(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if f.readyz != "" {
		f.ready = append(f.ready, status(ctx, f.readyz))
	}
	f.writes = append(f.writes, ct.Spec.Term)
	f.ct.Spec = ct.Spec
	return f.ct.DeepCopy(), syscall.Kill(os.Getpid(), syscall.SIGINT)
}

// With --witness-source kamailio the controller takes the Lease and raises
// the term instead of answering witnesses. It is not ready before the
// executor acknowledges the term.
func TestMainLeads(t *testing.T) {
	health, addr := healthPort(t, "127.0.0.1")
	terms := &interruptTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}, readyz: "http://" + addr + "/readyz"}
	kc := connect(t, &clients{c: &watchless{t: t}, terms: terms})
	t.Setenv("POD_NAME", "voip-controller-a")
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", health}, &stderr)
	if rc != 0 || !slices.Equal(terms.writes, []int64{5}) || strings.Count(stderr.String(), "no --managed-namespaces") != 1 {
		t.Errorf("exit %d, term writes %v, stderr %q; want 0, one write of 5 and the missing namespaces logged once", rc, terms.writes, stderr.String())
	}
	if !slices.Equal(terms.ready, []int{503}) {
		t.Errorf("/readyz %v while the term is raised, want [503]", terms.ready)
	}
	l, err := kc.CoordinationV1().Leases("dra-voip-system").Get(t.Context(), "voip-controller", metav1.GetOptions{})
	if err != nil || l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity != "voip-controller-a" {
		t.Errorf("Lease %+v, %v; want it held by voip-controller-a", l, err)
	}
}

// ackTerms holds a ControlTerm whose executor acknowledges each term at
// once or, if held, never, so that the leader does not start its work.
type ackTerms struct {
	ct   v1alpha1.ControlTerm
	held bool
}

func (f *ackTerms) Get(context.Context, string) (*v1alpha1.ControlTerm, error) {
	ct := f.ct.DeepCopy()
	if !f.held {
		ct.Status.FenceAck.Term = ct.Spec.Term
	}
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

// unlistedEpochs fails each List, which ends a Registrar's pass.
type unlistedEpochs struct{ oneEpoch }

func (unlistedEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	return nil, errors.New("not listed")
}

// oneOwner lists the record of block ep-1, of set 7, which worker-a owns.
type oneOwner struct{}

func (oneOwner) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return &v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{
		Blocks: []v1alpha1.BlockEntry{{Name: "ep-1", KamailioSetID: 7}}, Owners: []v1alpha1.Owner{{NodeName: "worker-a", Incarnation: 1}}}}}}, nil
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

// lateRequests interrupts the process at each List, which returns only a
// while after its context ended. returned has no lock: only run's wait orders
// the write before the read, and -race fails the test without it.
type lateRequests struct {
	returned int
	done     chan struct{}
}

func (r *lateRequests) List(ctx context.Context, _ metav1.ListOptions) (*v1alpha1.RelayDrainList, error) {
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		return nil, err
	}
	<-ctx.Done()
	for range 1000 {
		goruntime.Gosched()
	}
	r.returned++
	close(r.done)
	return nil, ctx.Err()
}

func (r *lateRequests) UpdateStatus(_ context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error) {
	return rd, nil
}

// The process ends only once the Drainer's pass has returned. Only the
// Drainer lists the requests: a second SIGINT could come after run returns.
func TestMainWaitsForDrainer(t *testing.T) {
	requests := &lateRequests{done: make(chan struct{})}
	connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		owners: oneOwner{}, epochs: unlistedEpochs{}, sets: &interruptSets{}, requests: requests})
	t.Setenv("POD_NAME", "voip-controller-a")
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--managed-namespaces=voip-ns1",
		"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-protocol=2"}, &stderr)
	if n := requests.returned; rc != 0 || n != 1 {
		t.Errorf("exit %d, %d Lists returned, stderr %q; want 0 after the Drainer's one", rc, n, stderr.String())
	}
	select {
	case <-requests.done: // a write after the read is still in this test
	case <-time.After(10 * time.Second):
	}
}

// Once fenced, the leader registers, with its term, the set of a relay
// that runs in a managed namespace.
func TestMainRegisters(t *testing.T) {
	re := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"},
		Spec:   v1alpha1.RelayEpochSpec{Node: "worker-a", Block: "ep-1", Incarnation: 1, ClaimUID: "claim-1", PodUID: "pod-1", Epoch: strings.Repeat("e", 32), SetID: 7},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}
	sets := &interruptSets{sa: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 1}}}
	kc := connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		owners: oneOwner{}, epochs: oneEpoch{re}, sets: sets, requests: drainRequests{}})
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
		Spec:   v1alpha1.RelayEpochSpec{Node: "worker-a", Block: "ep-1", Incarnation: 1, ClaimUID: "claim-1", PodUID: "pod-1", Epoch: strings.Repeat("e", 32), SetID: 7},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}
	candidate := v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 2, Term: 5,
		ClaimUID: "claim-1", Epoch: strings.Repeat("e", 32), Registered: true, Candidate: true}
	sets := &interruptSets{sa: v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"}, Spec: candidate}}
	rd := v1alpha1.RelayDrain{ObjectMeta: metav1.ObjectMeta{Name: "rd-1"},
		Spec: v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{Namespace: "voip-ns1", Name: "relay-1", UID: "pod-1"}}}}
	// For a node's request the Drainer reads that Node.
	node := v1alpha1.RelayDrain{ObjectMeta: metav1.ObjectMeta{Name: "rd-0"}, Spec: v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Node: "worker-b"}}}
	kc := connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		owners: oneOwner{}, epochs: oneEpoch{re}, sets: sets, requests: drainRequests{[]v1alpha1.RelayDrain{node, rd}}})
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-1", Namespace: "voip-ns1", UID: "pod-1"}, Spec: corev1.PodSpec{NodeName: "worker-a"}}
	if err := kc.Tracker().Add(pod); err != nil {
		t.Fatal(err)
	}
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

// interruptDrains keeps the spec.drain written last and interrupts the
// process.
type interruptDrains struct{ got v1alpha1.Drain }

func (f *interruptDrains) Patch(_ context.Context, _ *v1alpha1.RelayEpoch, d v1alpha1.Drain) (*v1alpha1.RelayEpoch, error) {
	f.got = d
	return &v1alpha1.RelayEpoch{}, syscall.Kill(os.Getpid(), syscall.SIGINT)
}

// --call-limit sets the deadline of a drain, here of a relay whose set
// the executor took out of the candidates.
func TestMainPassesCallLimit(t *testing.T) {
	re := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"},
		Spec:   v1alpha1.RelayEpochSpec{Node: "worker-a", Block: "ep-1", Incarnation: 1, ClaimUID: "claim-1", PodUID: "pod-1", Epoch: strings.Repeat("e", 32), SetID: 7},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}}
	set := v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 3, Term: 5,
			ClaimUID: "claim-1", Epoch: strings.Repeat("e", 32), Registered: true, Available: true, Drained: true},
		Status: v1alpha1.SetAuthorityStatus{Term: 5, Revision: 3, ReadBack: "Matched"}}
	drains := &interruptDrains{}
	connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		owners: oneOwner{}, epochs: oneEpoch{re}, sets: &interruptSets{sa: set}, requests: drainRequests{}, drains: drains})
	t.Setenv("POD_NAME", "voip-controller-a")
	// Without a write, the process ends in 30 s.
	timer := time.AfterFunc(30*time.Second, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGINT) })
	defer timer.Stop()
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--managed-namespaces=voip-ns1",
		"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-protocol=2", "--call-limit=600s"}, &stderr)
	deadline, err := time.Parse(time.RFC3339, drains.got.Deadline)
	if left := time.Until(deadline); rc != 0 || err != nil || left < 900*time.Second || left > 934*time.Second {
		t.Errorf("exit %d, spec.drain %+v, stderr %q; want 0 and a deadline 934 s after the write", rc, drains.got, stderr.String())
	}
}

// The leader records an Event about a relay that did not drain by its
// deadline.
func TestMainWarnsLateDrain(t *testing.T) {
	re := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"},
		Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: "ep-1", Incarnation: 1, ClaimUID: "claim-1", PodUID: "pod-1", Epoch: strings.Repeat("e", 32), SetID: 7,
			Drain: v1alpha1.Drain{Requested: true, Deadline: "2026-12-01T00:00:00Z"}},
		Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Draining"}}}
	set := v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: "udp:192.0.2.10:25001", Revision: 3, Term: 5,
			ClaimUID: "claim-1", Epoch: strings.Repeat("e", 32), Registered: true, Available: true, Drained: true},
		Status: v1alpha1.SetAuthorityStatus{Term: 5, Revision: 3, ReadBack: "Matched"}}
	var got []string
	warn := func(_ context.Context, re *v1alpha1.RelayEpoch, reason, _ string) error {
		got = append(got, reason+" "+re.Name)
		return syscall.Kill(os.Getpid(), syscall.SIGINT)
	}
	connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: 4}}},
		owners: oneOwner{}, epochs: oneEpoch{re}, sets: &interruptSets{sa: set}, requests: drainRequests{}, warnEpoch: warn})
	t.Setenv("POD_NAME", "voip-controller-a")
	// Without an Event, the process ends in 30 s.
	timer := time.AfterFunc(30*time.Second, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGINT) })
	defer timer.Stop()
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", "--managed-namespaces=voip-ns1",
		"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-protocol=2"}, &stderr)
	if want := []string{"DrainDeadlineReached re-1"}; rc != 0 || !slices.Equal(got, want) {
		t.Errorf("exit %d, Events %q, stderr %q; want 0 and %q", rc, got, stderr.String(), want)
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

// probeClient's watch gets /readyz and /livez from addr, then closes
// hold, if set, and ends.
type probeClient struct {
	fakeClient
	addr  string
	hold  chan struct{}
	codes []int
}

func (p *probeClient) Watch(ctx context.Context) (<-chan controller.Ownership, error) {
	for _, path := range []string{"/readyz", "/livez"} {
		p.codes = append(p.codes, status(ctx, "http://"+p.addr+path))
	}
	if p.hold != nil {
		close(p.hold)
	}
	return p.fakeClient.Watch(ctx)
}

// healthPort sets POD_IP to ip and returns --health-port with a free port
// and the listener's address.
func healthPort(t *testing.T, ip string) (arg, addr string) {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	t.Setenv("POD_IP", ip)
	return fmt.Sprintf("--health-port=%d", l.Addr().(*net.TCPAddr).Port), l.Addr().String()
}

// status returns the status of a GET of url, or 0 if there is none.
func status(ctx context.Context, url string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// With --health-port the controller is ready once the witness watch
// and the relays' informers have listed their objects.
func TestMainServesHealth(t *testing.T) {
	for _, c := range []struct {
		name     string
		synced   bool
		holdPods bool
		want     []int
	}{
		{name: "witness not listed", want: []int{503, 200}},
		{name: "witness listed", synced: true, want: []int{200, 200}},
		{name: "relay Pods not listed", synced: true, holdPods: true, want: []int{503, 200}},
	} {
		health, addr := healthPort(t, "127.0.0.1")
		p := &probeClient{addr: addr}
		kc := connect(t, &clients{c: p, synced: func() bool { return c.synced }})
		args := []string{"--witness-source=none", health}
		if c.holdPods {
			p.hold = make(chan struct{})
			kc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
				<-p.hold
				return false, nil, nil
			})
			args = append(args, "--managed-namespaces=voip-ns1", "--relay-image=r", "--rtpengine-image=e", "--relay-rules=h")
		}
		var stderr bytes.Buffer
		if rc := run(args, &stderr); rc != 1 || !slices.Equal(p.codes, c.want) {
			t.Errorf("%s: exit %d, /readyz and /livez %v, stderr %q; want 1 and %v", c.name, rc, p.codes, &stderr, c.want)
		}
	}
}

// startProbe asks /readyz when the relays send their first Event, while
// they start.
type startProbe struct {
	probeClient
	starting int
}

func (s *startProbe) Warn(ctx context.Context, reason, note string) error {
	if s.starting == 0 {
		s.starting = status(ctx, "http://"+s.addr+"/readyz")
	}
	return s.probeClient.Warn(ctx, reason, note)
}

// The controller is not ready while it registers its readiness checks.
func TestMainNotReadyWhileStarting(t *testing.T) {
	health, addr := healthPort(t, "127.0.0.1")
	s := &startProbe{probeClient: probeClient{addr: addr}}
	connect(t, &clients{c: s, synced: func() bool { return true }})
	args := []string{"--witness-source=none", health, "--managed-namespaces=voip-ns1",
		"--relay-image=r", "--rtpengine-image=e", "--relay-rules=h", "--relay-demo-media"}
	if rc := run(args, io.Discard); rc != 1 || s.starting != 503 {
		t.Errorf("exit %d, /readyz %d while the relays start; want 1 and 503", rc, s.starting)
	}
}

// With --witness-source kamailio the controller is ready once it leads,
// and serves the checks Lead gets, the Lease's liveness among them.
func TestMainReadyWhenLeading(t *testing.T) {
	health, addr := healthPort(t, "127.0.0.1")
	connect(t, &clients{c: &watchless{t: t}, terms: &ackTerms{}})
	t.Setenv("POD_NAME", "voip-controller-a")
	old := lead
	t.Cleanup(func() { lead = old })
	var asked atomic.Bool
	lead = func(ctx context.Context, cfg controller.LeadConfig, leading func(context.Context, int64) error) error {
		cfg.Health.Ready(func() bool {
			asked.Store(true)
			return true
		})
		return old(ctx, cfg, leading)
	}
	ready := make(chan bool, 1)
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for status(t.Context(), "http://"+addr+"/readyz") != 200 && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		ready <- time.Now().Before(deadline)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	rc := run([]string{"--witness-source=kamailio", "--control-term=kamailio-0", health}, io.Discard)
	if ok := <-ready; rc != 0 || !ok || !asked.Load() {
		t.Errorf("exit %d, ready within 10 s: %t, Lead's check asked: %t; want 0, true and true", rc, ok, asked.Load())
	}
}

// The health listener takes an IPv6 POD_IP.
func TestMainServesHealthOnIPv6(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	_ = l.Close()
	health, addr := healthPort(t, "::1")
	p := &probeClient{addr: addr}
	connect(t, &clients{c: p, synced: func() bool { return true }})
	if rc := run([]string{"--witness-source=none", health}, io.Discard); rc != 1 || !slices.Equal(p.codes, []int{200, 200}) {
		t.Errorf("exit %d, /readyz and /livez %v; want 1 and [200 200]", rc, p.codes)
	}
}

// --health-port needs POD_IP to be one address.
func TestMainHealthPortNeedsPodIP(t *testing.T) {
	connect(t, nil)
	for _, c := range []struct {
		podIP, port, want string
	}{
		{"", "8081", `--health-port 8081 with POD_IP "": no IP`},
		{"10.0.0.9:80", "8081", `--health-port 8081 with POD_IP "10.0.0.9:80": ParseAddr`},
		{"0.0.0.0", "8081", `--health-port 8081 with POD_IP "0.0.0.0": not one address and port`},
		{"10.0.0.9", "70000", `--health-port 70000 with POD_IP "10.0.0.9": invalid port`},
	} {
		t.Setenv("POD_IP", c.podIP)
		var stderr bytes.Buffer
		if rc := run([]string{"--witness-source=none", "--health-port=" + c.port}, &stderr); rc != 2 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("POD_IP %q, port %s: exit %d, stderr %q; want 2 and %q", c.podIP, c.port, rc, &stderr, c.want)
		}
	}
}

// A --health-port that cannot be bound stops the start.
func TestMainHealthPortInUse(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	connect(t, &clients{c: &fakeClient{}})
	t.Setenv("POD_IP", "127.0.0.1")
	var stderr bytes.Buffer
	rc := run([]string{"--witness-source=none", fmt.Sprintf("--health-port=%d", held.Addr().(*net.TCPAddr).Port)}, &stderr)
	if got := stderr.String(); rc != 1 || strings.Count(got, "\n") != 1 || !strings.Contains(got, syscall.EADDRINUSE.Error()) {
		t.Errorf("exit %d, stderr %q; want 1 and only %v", rc, got, syscall.EADDRINUSE)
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
