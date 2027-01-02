//go:build linux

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

package node

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	bolt "go.etcd.io/bbolt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/dynamic-resource-allocation/resourceslice"
	registerapi "k8s.io/kubelet/pkg/apis/pluginregistration/v1"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/publish/publishtest"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

func init() { period = 50 * time.Millisecond }

// List gives the record once it has a name, and others, after listHangs
// calls that wait for their ctx to end and listErrs errors.
func (a *fakeAPI) List(ctx context.Context) ([]v1alpha1.EndpointOwnership, error) {
	a.mu.Lock()
	a.lists++
	if a.listHangs > 0 {
		a.listHangs--
		if d, ok := ctx.Deadline(); ok {
			a.hungFor = time.Until(d)
		}
		a.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	defer a.mu.Unlock()
	if a.listErrs > 0 {
		a.listErrs--
		return nil, errors.New("list refused")
	}
	var all []v1alpha1.EndpointOwnership
	if a.eo.Name != "" {
		all = append(all, *a.eo.DeepCopy())
	}
	for _, o := range a.others {
		all = append(all, *o.DeepCopy())
	}
	return all, nil
}

// testRun is Run of a testNode in the background, with its fake API
// server for the kubelet plugin and its /readyz address.
type testRun struct {
	*testNode
	kube      *publishtest.HungClient
	readyz    string
	pluginDir string
	registrar string
	done      chan error
	stop      func() error  // ends Run and returns its error, once
	listens   atomic.Int32  // calls of Config.Listen
	began     time.Duration // since tn.epoch, when Run started

	// The ResourceSlice writes, each at its time in Run with its error.
	mu     sync.Mutex
	writes []string
}

// startRun starts Run on a fresh state directory; the record is served
// once tn.api has a name.
func startRun(t *testing.T, tn *testNode) *testRun {
	t.Helper()
	return startRunIn(t, tn, t.TempDir())
}

// startRunIn is startRun on the state directory dir, with each of opts
// applied to Run's Config. It first waits until the lock of an earlier run
// is free.
func startRunIn(t *testing.T, tn *testNode, dir string, opts ...func(*Config)) *testRun {
	t.Helper()
	waitUnlocked(t, dir)
	return startRunNow(t, tn, dir, opts...)
}

// waitUnlocked waits until the test's socket and the lock file in dir are
// free. A child that another test starts has copies of both until its exec
// closes them. The wait binds no socket, as a child could copy that too.
func waitUnlocked(t *testing.T, dir string) {
	t.Helper()
	held := func() error {
		c, err := net.Dial("unix", testSocket(t))
		if err == nil {
			_ = c.Close()
			return errors.New("the socket still answers")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return err
		}
		f, err := os.Open(filepath.Join(dir, filepath.Base(state.LockPath)))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("flock: %w", err)
		}
		// Unlocks the copies too.
		return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	for deadline := time.Now().Add(publishWait); ; time.Sleep(time.Millisecond) {
		err := held()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lock of an earlier run is not free after %s: %v", publishWait, err)
		}
	}
}

// startRunNow is startRunIn without the wait, for a test that holds the lock.
func startRunNow(t *testing.T, tn *testNode, dir string, opts ...func(*Config)) *testRun {
	t.Helper()
	short := func() string {
		d, err := os.MkdirTemp("", "dv")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(d) })
		return d
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &testRun{testNode: tn, readyz: "http://" + l.Addr().String() + "/readyz", done: make(chan error, 1),
		kube: publishtest.NewHungClient(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: tn.NodeName, UID: "4f1c"}})}
	ctx, cancel := context.WithCancel(t.Context())
	r.pluginDir, r.registrar = short(), short()
	// Run makes the claims and journal directories.
	tn.Claims, tn.Journal = filepath.Join(dir, "claims"), filepath.Join(dir, "journal")
	run := filepath.Join(dir, "run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{StateDir: dir, RunDir: run, Socket: testSocket(t), MachineUUID: testMachine, WitnessSource: "none",
		Store: &tn.api, Kube: r.kube, PluginDir: r.pluginDir, RegistrarDir: r.registrar,
		Listen: func() (net.Listener, error) { r.listens.Add(1); return l, nil }}
	for _, o := range opts {
		o(&cfg)
	}
	// It runs the reactors already there, opts' too, and records their result.
	chain := r.kube.ReactionChain
	r.kube.PrependReactor("*", "resourceslices", func(a k8stesting.Action) (handled bool, ret runtime.Object, err error) {
		for _, c := range chain {
			if handled {
				break
			}
			if c.Handles(a) {
				handled, ret, err = c.React(a)
			}
		}
		if v := a.GetVerb(); v != "list" && v != "watch" {
			w := v + " " + r.at(time.Since(r.epoch))
			if err != nil {
				w += " refused: " + err.Error()
			}
			r.mu.Lock()
			r.writes = append(r.writes, w)
			r.mu.Unlock()
		}
		return handled, ret, err
	})
	r.began = time.Since(tn.epoch)
	go func() { r.done <- Run(ctx, tn.Node, cfg) }()
	r.stop = sync.OnceValue(func() error {
		cancel()
		return <-r.done
	})
	t.Cleanup(func() {
		if err := r.stop(); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("Run after cancel: %v", err)
		}
	})
	return r
}

// publishWait bounds a wait for what Run publishes or for its end, a VM
// stall and a slow disk included.
const publishWait = time.Minute

// devices waits until the node's slices hold n devices and returns them.
func (r *testRun) devices(t *testing.T, n int) []resourceapi.Device {
	t.Helper()
	for deadline := time.Now().Add(publishWait); ; time.Sleep(20 * time.Millisecond) {
		list, err := r.kube.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []resourceapi.Device
		for _, s := range list.Items {
			got = append(got, s.Spec.Devices...)
		}
		if len(list.Items) > 0 && len(got) == n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("slices %+v at %s, want %d devices within %s; %s", list.Items, r.at(time.Since(r.epoch)), n, publishWait, r.publications())
		}
	}
}

// at returns the time d since tn.epoch as one since Run started, as +1.234s.
func (r *testRun) at(d time.Duration) string {
	return fmt.Sprintf("%+.3fs", (d - r.began).Seconds())
}

// publications ends Run and returns its error, the events of its record
// on the plugin and what it published, and the API's ResourceSlice
// writes, each at its time since Run started. A write that comes after
// Run ends here is missing.
func (r *testRun) publications() string {
	var b strings.Builder
	b.WriteString("Run: " + fmt.Sprint(r.stop()) + "; events:\n")
	for l := range strings.Lines(r.log.String()) {
		if !strings.Contains(l, `"kind":"register`) && !strings.Contains(l, `"kind":"publish-resources"`) && !strings.Contains(l, `"kind":"slice-seen"`) {
			continue
		}
		var e events.Event
		_, j, _ := strings.Cut(l, " ")
		if json.Unmarshal([]byte(j), &e) == nil {
			b.WriteString(r.at(time.Duration(e.Boottime)) + " ")
		}
		b.WriteString(l)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b.WriteString("ResourceSlice writes: " + strings.Join(r.writes, ", "))
	return b.String()
}

func readyz(url string) int {
	resp, err := http.Get(url)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// A wait for slices that times out gives Run's error, the node's events
// on what it published and the API's slice writes, each at its time
// since Run started, without the rest. The create comes a second after
// publish-resources by itself, and here the API delays it by two more.
func TestRunPublications(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRunIn(t, tn, t.TempDir(), func(cfg *Config) {
		cfg.Kube.(*publishtest.HungClient).PrependReactor("create", "resourceslices", func(k8stesting.Action) (bool, runtime.Object, error) {
			time.Sleep(2 * time.Second)
			return false, nil, nil
		})
	})
	r.devices(t, 1)
	got := r.publications()
	for _, want := range []string{"Run: <nil>", `"kind":"register"`, `"kind":"register-result"`,
		`"kind":"publish-resources","data":{"devices":{"` + testBlock, "writes: create +"} {
		if !strings.Contains(got, want) {
			t.Errorf("publications %q, want %s in it", got, want)
		}
	}
	if strings.Contains(got, `"kind":"self-check"`) {
		t.Errorf("publications %q, want no self-check", got)
	}
	times := regexp.MustCompile(`(?s)\n(\S+) dravoip-event [^\n]*"kind":"publish-resources".*writes: create ([^\s,]+)`).FindStringSubmatch(got)
	if times == nil {
		t.Fatalf("publications %q, want a time on publish-resources and on the create", got)
	}
	published, err := time.ParseDuration(times[1])
	created, err2 := time.ParseDuration(times[2])
	if err := errors.Join(err, err2); err != nil || published <= 0 || created-published < 2*time.Second {
		t.Errorf("publications %q: publish-resources at %s, create at %s (%v), want the create two seconds later", got, published, created, err)
	}
}

// A create that the API refuses is among the writes, with its error.
func TestRunPublicationsRefused(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRunIn(t, tn, t.TempDir(), func(cfg *Config) {
		cfg.Kube.(*publishtest.HungClient).PrependReactor("create", "resourceslices", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("create refused")
		})
	})
	for deadline := time.Now().Add(publishWait); !slices.ContainsFunc(r.kube.Actions(), func(a k8stesting.Action) bool {
		return a.Matches("create", "resourceslices")
	}); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no ResourceSlice create within %s", publishWait)
		}
	}
	if got := r.publications(); !regexp.MustCompile(`writes: create \+\S+s refused: create refused`).MatchString(got) {
		t.Errorf("publications %q, want the refused create", got)
	}
}

// A node whose ctx ends, as on SIGTERM, ends its record with a stop event
// without an error.
func TestRunEndsRecordWithStop(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}
	ls := strings.Split(strings.TrimSuffix(tn.log.String(), "\n"), "\n")
	if want := `"kind":"stop","data":{}}`; !strings.HasSuffix(ls[len(ls)-1], want) {
		t.Errorf("last event %q, want one ending in %s", ls[len(ls)-1], want)
	}
}

// A record made for a node that owns none is served before the next
// round would list it.
func TestRunWatchesForItsRecord(t *testing.T) {
	setVar(t, &period, time.Hour)
	tn := newTestNode(t)
	tn.api.eo = v1alpha1.EndpointOwnership{}
	r := startRun(t, tn)
	r.devices(t, 0)
	tn.api.mu.Lock()
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.api.mu.Unlock()
	if d := r.devices(t, 1); d[0].Name != testBlock {
		t.Errorf("device %+v, want %s", d[0], testBlock)
	}
}

// A start that finds no record of its own reports a record state.db
// holds and the API server does not have (row 1).
func TestRunReportsGoneRecord(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.api.mu.Lock()
	tn.api.eo = v1alpha1.EndpointOwnership{}
	tn.api.mu.Unlock()
	r = startRunIn(t, tn, dir)
	r.devices(t, 0)
	want := endpoint.EnrollReport(testRecord, testMachine, 1)
	if got := nodeEvents(t, r.kube, endpoint.ReenrollReason); len(got) != 1 || got[0] != want {
		t.Errorf("%s Events %q, want %q", endpoint.ReenrollReason, got, want)
	}
}

// A report of records gone that cannot read state.db is logged, and the
// start goes on.
func TestRunGoneReportUnread(t *testing.T) {
	logs := captureLog(t)
	var calls atomic.Int32
	again := make(chan struct{})
	setVar(t, &viewGone, func(db *bolt.DB, f func(*state.LocalTx) error) error {
		switch calls.Add(1) {
		case 1:
			return errors.New("view refused")
		case 2:
			close(again)
		}
		return state.View(db, f)
	})
	tn := newTestNode(t)
	tn.api.eo = v1alpha1.EndpointOwnership{}
	r := startRun(t, tn)
	select {
	case <-again:
	case err := <-r.done:
		r.done <- err
		t.Fatalf("Run = %v before its second round, want it to go on", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not read state.db a second time")
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for l := range strings.Lines(logs.String()) {
		if strings.Contains(l, "state.db not read to report records gone") {
			got = append(got, l)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], "view refused") {
		t.Errorf("log lines %q, want one with the error", got)
	}
}

// A start reports only a record that state.db has acked, as isolate may
// leave one unacked, and that the API server lists under no owner.
func TestReportGone(t *testing.T) {
	transferred := testEO()
	transferred.Spec.Owners = append(transferred.Spec.Owners,
		v1alpha1.Owner{MachineUUID: "0d9e8f7a-6b5c-4d3e-8f2a-1b0c9d8e7f6a", NodeName: "worker-b", Incarnation: 2})
	for _, tc := range []struct {
		name  string
		acked bool
		all   []v1alpha1.EndpointOwnership
		want  []string
	}{
		{"gone", true, nil, []string{endpoint.EnrollReport(testRecord, testMachine, 1)}},
		{"not acked", false, nil, nil},
		{"owned by another node", true, []v1alpha1.EndpointOwnership{transferred}, nil},
	} {
		tn := newTestNode(t)
		if tc.acked {
			err := state.Update(tn.Ledger.DB, func(l *state.LocalTx) error {
				return l.ChangeGen(testRecord, func(g *state.Gen) error { g.LocalGen, g.AckedGen = 1, 1; return nil })
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		tn.reportGone(t.Context(), tn.Ledger.DB, tc.all, testMachine)
		if got := nodeEvents(t, tn.kube, endpoint.ReenrollReason); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %s Events %q, want %q", tc.name, endpoint.ReenrollReason, got, tc.want)
		}
	}
}

// A start that fails after it wrote the record ends the watch and is
// retried a period later, not at once on that write.
func TestRunRetriesFailedStartAfterPeriod(t *testing.T) {
	setVar(t, &period, time.Hour)
	tn := newTestNode(t)
	tn.api.eo = v1alpha1.EndpointOwnership{}
	r := startRun(t, tn)
	r.devices(t, 0)
	tn.api.mu.Lock()
	before := tn.api.lists
	tn.api.eo = testEO()
	tn.api.lostCAS = 1
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.api.mu.Unlock()
	for deadline := time.Now().Add(publishWait); ; time.Sleep(20 * time.Millisecond) {
		tn.api.mu.Lock()
		watchers, lost := len(tn.api.watchers), tn.api.lostCAS
		tn.api.mu.Unlock()
		if watchers == 0 && lost == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d watchers and %d lost CASes left after %s, want none", watchers, lost, publishWait)
		}
	}
	if err := r.stop(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Run after cancel: %v", err)
	}
	if got := tn.api.lists - before; got != 1 {
		t.Errorf("%d lists after the record was made, want 1", got)
	}
}

// A watch that fails, or ends at once, is opened again once a period.
func TestWatchOwnedRetries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		errs, ends int
	}{
		{name: "fails", errs: 100},
		{name: "ends", ends: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := &fakeAPI{watchErrs: tc.errs, watchEnds: tc.ends}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					defer close(done)
					watchOwned(ctx, api, "worker-a", make(chan struct{}, 1))
				}()
				time.Sleep(3*period + period/2)
				synctest.Wait()
				api.mu.Lock()
				got := api.watches
				api.mu.Unlock()
				cancel()
				<-done
				if got != 4 {
					t.Errorf("%d watches in 3.5 periods, want 4", got)
				}
			})
		})
	}
}

// Only a record of the node wakes its rounds.
func TestWatchOwnedFiltersRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var api fakeAPI
		api.eo = testEO()
		api.eo.Spec.Owners[0].NodeName = "worker-b"
		ctx, cancel := context.WithCancel(t.Context())
		wake := make(chan struct{}, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			watchOwned(ctx, &api, "worker-a", wake)
		}()
		synctest.Wait()
		other := len(wake)
		api.mu.Lock()
		api.eo = testEO()
		api.put(v1alpha1.EndpointOwnershipStatus{})
		api.mu.Unlock()
		synctest.Wait()
		mine := len(wake)
		cancel()
		<-done
		if other != 0 || mine != 1 {
			t.Errorf("wakes after another node's record %d, after this node's %d; want 0 and 1", other, mine)
		}
	})
}

// The node is ready with an empty pool before it owns a record, then
// initializes the record and publishes its block.
func TestRunServesRecordWhenItAppears(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = v1alpha1.EndpointOwnership{}
	r := startRun(t, tn)
	r.devices(t, 0)
	// Watch compares the slices every second.
	for deadline := time.Now().Add(5 * time.Second); readyz(r.readyz) != http.StatusOK; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("/readyz with the empty pool published: %d after 5 s, want 200", readyz(r.readyz))
		}
	}
	tn.api.mu.Lock()
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.api.mu.Unlock()
	d := r.devices(t, 1)
	if d[0].Name != testBlock || len(d[0].Taints) != 0 {
		t.Errorf("device %+v, want %s without taints", d[0], testBlock)
	}
	tn.api.mu.Lock()
	st := tn.api.eo.Status
	tn.api.mu.Unlock()
	if st.Generation != 1 {
		t.Errorf("external generation %d after the start, want 1", st.Generation)
	}
}

// A corrupt state.db is archived at start, and a Warning Event about the
// Node names the archive.
func TestRunEventNamesArchive(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo.Name = ""
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, state.DBName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := startRunIn(t, tn, dir)
	arch, _ := filepath.Glob(filepath.Join(dir, "archive", "*"))
	for deadline := time.Now().Add(publishWait); ; time.Sleep(20 * time.Millisecond) {
		evs, err := r.kube.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(evs.Items) == 1 && len(arch) == 1 {
			e := evs.Items[0]
			if e.Reason != "StateArchived" || e.InvolvedObject.Name != tn.NodeName || !strings.Contains(e.Message, arch[0]) {
				t.Errorf("event %s about %s: %q, want StateArchived naming %s", e.Reason, e.InvolvedObject.Name, e.Message, arch[0])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("events %+v, archive %q; want one Event naming the archive", evs.Items, arch)
		}
		arch, _ = filepath.Glob(filepath.Join(dir, "archive", "*"))
	}
}

// An Event that the node sends once goes again in a later round after the
// API server refused it, with a record of the node's own and without one.
func TestRunResendsEvent(t *testing.T) {
	t.Parallel()
	for name, eo := range map[string]v1alpha1.EndpointOwnership{"record": testEO(), "no record": {}} {
		t.Run(name, func(t *testing.T) {
			tn := newTestNode(t)
			tn.api.eo = eo
			tn.api.put(v1alpha1.EndpointOwnershipStatus{})
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, state.DBName), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			var refused atomic.Bool
			r := startRunIn(t, tn, dir, func(cfg *Config) {
				cfg.Kube.(*publishtest.HungClient).PrependReactor("create", "events", func(a k8stesting.Action) (bool, runtime.Object, error) {
					ev := a.(k8stesting.CreateAction).GetObject().(*corev1.Event)
					return ev.Reason == "StateArchived" && refused.CompareAndSwap(false, true), nil, errors.New("no API server")
				})
			})
			for deadline := time.Now().Add(publishWait); len(nodeEvents(t, r.kube, "StateArchived")) == 0; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("no StateArchived Event, refused before: %v", refused.Load())
				}
			}
			if !refused.Load() {
				t.Error("StateArchived was not refused first")
			}
		})
	}
}

// A state.db whose claimepochs has an epoch's key under another claim is
// archived at start, so no AuthorizeStart is answered from it: without
// the key the claim would be authorized a second time.
func TestRunArchivesEpochUnderAnotherClaim(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo.Name = ""
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	path, epoch := filepath.Join(dir, state.DBName), ids.EpochID{0xe1}
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		return errors.Join(tx.CreateRecord(testRecord, state.Gen{Incarnation: 1}),
			tx.AddEpoch(testRecord, epoch, state.Epoch{Block: testBlock, ClaimUID: testUID, BootID: testUID}))
	})
	index := [][]byte{[]byte("rec"), []byte(testRecord), []byte("claimepochs")}
	own, _ := state.UIDKey(testUID)
	other, _ := state.UIDKey("6d2e9a1c-0b3f-4c8d-9e7a-5f4b3c2d1e0f")
	own, other = append(own, epoch[:]...), append(other, epoch[:]...)
	moved := db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(index[0]).Bucket(index[1]).Bucket(index[2])
		v := state.Seal(index, other, state.Header{Kind: state.KindClaimEpoch, Version: 1, Encoding: state.Binary}, nil)
		return errors.Join(b.Delete(own), b.Put(other, v))
	})
	if err := errors.Join(err, moved, db.Close()); err != nil {
		t.Fatal(err)
	}
	r := startRunIn(t, tn, dir)
	var arch []string
	for deadline := time.Now().Add(publishWait); len(arch) != 1; time.Sleep(20 * time.Millisecond) {
		if arch, _ = filepath.Glob(filepath.Join(dir, "archive", "*", state.DBName)); time.Now().After(deadline) {
			t.Fatalf("archived %q, want the one state.db; %s", arch, r.publications())
		}
	}
	if err := r.stop(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if db, err = bolt.Open(path, 0o600, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	err = state.View(db, func(tx *state.LocalTx) error {
		_, ok, err := tx.Epoch(testRecord, epoch)
		if got, cerr := tx.ClaimEpochs(testRecord, testUID); ok || len(got) != 0 || err != nil || cerr != nil {
			t.Errorf("the state.db after the start: epoch stored %t, ClaimEpochs %v, %v, %v; want a new database", ok, got, err, cerr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A record on a row the node does not handle ends Run before it
// registers.
func TestRunRefusesRow(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	select {
	case err := <-r.done:
		r.done <- nil
		if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 3 {
			t.Fatalf("Run = %v, want row 3", err)
		}
	case <-time.After(publishWait):
		t.Fatal("Run did not end")
	}
	if list, _ := r.kube.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{}); len(list.Items) != 0 {
		t.Errorf("%d slices published by a refused start", len(list.Items))
	}
}

// A record this machine served and that another machine's node owns after
// a restart is refused as row 3, with its block Quarantined and its relay
// killed: at the start, or at a later round once the record is back, also
// when that machine enrolled it again with a lower incarnation. A note of
// a lost commit is kept for the node's own record.
func TestRunIsolatesRecordOfAnotherNode(t *testing.T) {
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	other := v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2}
	for _, tc := range []struct {
		name     string
		start    bool // the record is there at the restart
		enrolled bool // enrolled again with incarnation 1, not transferred
		lost     bool // state.db may have lost its last commit
	}{
		{"transferred, at the start", true, false, false},
		{"transferred, at a round", false, false, false},
		{"enrolled again, at the start", true, true, false},
		{"transferred, a commit lost", true, false, true},
	} {
		tn := newTestNode(t)
		tn.api.eo = testEO()
		if tc.enrolled {
			tn.api.eo.Spec.Owners[0].Incarnation = 3
		}
		tn.api.put(v1alpha1.EndpointOwnershipStatus{})
		dir := t.TempDir()
		r := startRunIn(t, tn, dir)
		r.devices(t, 1)
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		relay, a := heldSocket(t)
		tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{
			{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001"), Inode: a}}}})
		tn.api.mu.Lock()
		eo := tn.api.eo.DeepCopy()
		eo.Spec.Owners = append(eo.Spec.Owners, other)
		if tc.enrolled {
			fresh := testEO()
			eo = &fresh
			eo.Spec.Owners[0] = v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 1}
		}
		tn.api.eo = *eo
		tn.api.put(eo.Status)
		if !tc.start {
			tn.api.eo = v1alpha1.EndpointOwnership{}
		}
		tn.api.mu.Unlock()
		if tc.lost {
			if err := os.RemoveAll(filepath.Join(dir, "run")); err != nil {
				t.Fatal(err)
			}
			loseLastCommit(t, dir)
		}
		r = startRunIn(t, tn, dir)
		if !tc.start {
			r.devices(t, 0)
			tn.api.mu.Lock()
			tn.api.eo = *eo
			tn.api.put(eo.Status)
			tn.api.mu.Unlock()
		}
		select {
		case err := <-r.done:
			r.done <- nil
			if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 3 {
				t.Errorf("%s: Run = %v, want row 3", tc.name, err)
			}
		case <-time.After(publishWait):
			t.Errorf("%s: Run did not end", tc.name)
			_ = r.stop()
		}
		err := waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
			t.Errorf("%s: relay ended with %v, want SIGKILL", tc.name, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "run", filepath.Base(state.LostCommitPath))); tc.lost && err != nil {
			t.Errorf("%s: the note of a lost commit: %v, want it kept", tc.name, err)
		}
		db, err := state.OpenDB(filepath.Join(dir, state.DBName))
		if err != nil {
			t.Fatal(err)
		}
		var b state.BlockRecord
		err = errors.Join(state.View(db, func(tx *state.LocalTx) (err error) { b, _, err = tx.Block(testRecord, testBlock); return err }), db.Close())
		if err != nil || b.State != "Quarantined" {
			t.Errorf("%s: block %s is %q, %v; want Quarantined", tc.name, testBlock, b.State, err)
		}
		tn.api.mu.Lock()
		if c := tn.api.eo.Status.Conflicts; len(c) != 1 || c[0].Reason != "ForeignMachine" {
			t.Errorf("%s: conflicts %+v, want one ForeignMachine", tc.name, c)
		}
		tn.api.mu.Unlock()
	}
}

// A refused record whose conflict of this boot is acknowledged gets no new
// one at a later start for the same last owner that completes, and its
// relays are killed all the same. Otherwise it gets a new conflict.
func TestRunRefusalAfterAck(t *testing.T) {
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	var first v1alpha1.Conflict // of this machine and boot
	for i, step := range []struct {
		name       string
		owner      v1alpha1.Owner // appended, when set
		ack        bool
		incomplete bool // the socket scan is not complete
		// keep gives the only conflict left, acked, as after an etcd
		// restore.
		keep func(c v1alpha1.Conflict) v1alpha1.Conflict
		want int // conflicts
	}{
		{name: "transferred", owner: v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2}, want: 1},
		{name: "acknowledged", ack: true, want: 1},
		{name: "acknowledged, scan incomplete", incomplete: true, want: 2},
		{name: "another machine's conflict left", keep: func(c v1alpha1.Conflict) v1alpha1.Conflict { c.MachineUUID = testUID; return c }, want: 2},
		{name: "a conflict of another reason left", keep: func(c v1alpha1.Conflict) v1alpha1.Conflict { c.Reason = "LocalStateUntrusted"; return c }, want: 2},
		{name: "a conflict of another boot left", keep: func(c v1alpha1.Conflict) v1alpha1.Conflict {
			c.BootNonce = "0123456789abcdef0123456789abcdef"
			return c
		}, want: 2},
		{name: "transferred again", owner: v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-c", Incarnation: 3}, ack: true, want: 3},
	} {
		tn.api.mu.Lock()
		if step.owner.MachineUUID != "" {
			tn.api.eo.Spec.Owners = append(tn.api.eo.Spec.Owners, step.owner)
		}
		if step.ack {
			tn.api.eo.Spec.ConflictAck = int64(len(tn.api.eo.Status.Conflicts))
		}
		if step.keep != nil {
			tn.api.eo.Spec.ConflictAck = 1
			tn.api.eo.Status.Conflicts = []v1alpha1.Conflict{step.keep(first)}
		}
		tn.api.put(tn.api.eo.Status)
		tn.api.mu.Unlock()
		relay, a := heldSocket(t)
		tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: !step.incomplete, Sockets: []sockdiag.Socket{
			{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001"), Inode: a}}}})
		r = startRunIn(t, tn, dir)
		select {
		case err := <-r.done:
			r.done <- nil
			if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 3 {
				t.Errorf("%s: Run = %v, want row 3", step.name, err)
			}
		case <-time.After(publishWait):
			t.Errorf("%s: Run did not end", step.name)
			_ = r.stop()
		}
		if step.incomplete {
			// The relay is left, and the conflict added unacked.
			if err := relay.Process.Signal(syscall.Signal(0)); err != nil {
				t.Errorf("%s: relay %v, want it running", step.name, err)
			}
			_ = relay.Process.Kill()
		}
		err := waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !step.incomplete && (!ok || st.Signal() != syscall.SIGKILL) {
			t.Errorf("%s: relay ended with %v, want SIGKILL", step.name, err)
		}
		tn.api.mu.Lock()
		c, ack := tn.api.eo.Status.Conflicts, tn.api.eo.Spec.ConflictAck
		if len(c) != step.want || step.incomplete && int64(len(c))-ack != 1 {
			t.Errorf("%s (start %d): conflicts %+v, %d acked; want %d", step.name, i+2, c, ack, step.want)
		}
		if i == 0 && len(c) > 0 {
			first = c[0]
		}
		tn.api.mu.Unlock()
	}
}

// A record that another machine enrolled again on this node, with a lower
// incarnation, is row 2: the start stops, the block stays Available and
// one conflict is added.
func TestRunRecordEnrolledAgainOnThisNode(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.eo.Spec.Owners[0].Incarnation = 3
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	eo := testEO()
	eo.Spec.Owners[0] = v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-a", Incarnation: 1}
	tn.api.mu.Lock()
	tn.api.eo = eo
	tn.api.put(eo.Status)
	tn.api.mu.Unlock()
	r = startRunIn(t, tn, dir)
	select {
	case err := <-r.done:
		r.done <- nil
		if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 2 {
			t.Errorf("Run = %v, want row 2", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("Run did not end")
		_ = r.stop()
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	var b state.BlockRecord
	err = errors.Join(state.View(db, func(tx *state.LocalTx) (err error) { b, _, err = tx.Block(testRecord, testBlock); return err }), db.Close())
	if err != nil || b.State != "Available" {
		t.Errorf("block %s is %q, %v; want Available", testBlock, b.State, err)
	}
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	if c := tn.api.eo.Status.Conflicts; len(c) != 1 || c[0].Reason != "OlderOwner" {
		t.Errorf("conflicts %+v, want one OlderOwner", c)
	}
}

// tainted waits until the node publishes its one device with a taint.
func (r *testRun) tainted(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(publishWait); len(r.devices(t, 1)[0].Taints) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the device was not published with a taint")
		}
	}
}

// A start in row 9 goes on with the block Quarantined: it is published
// with a taint.
func TestRunIsolatesRow9(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{Generation: 3, WriterIncarnation: 1})
	startRun(t, tn).tainted(t)
}

func TestOwnedLastOwner(t *testing.T) {
	ours := v1alpha1.Owner{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 1}
	other := v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2}
	mk := func(name string, owners ...v1alpha1.Owner) v1alpha1.EndpointOwnership {
		var eo v1alpha1.EndpointOwnership
		eo.Name, eo.Spec.Owners = name, owners
		return eo
	}
	for _, c := range []struct {
		name string
		eos  []v1alpha1.EndpointOwnership
		want string
	}{
		{"none", nil, ""},
		{"transferred away", []v1alpha1.EndpointOwnership{mk("a", ours, other)}, ""},
		{"ours after a transfer", []v1alpha1.EndpointOwnership{mk("a", ours, other), mk("b", other, ours)}, "b"},
		{"two", []v1alpha1.EndpointOwnership{mk("a", ours), mk("b", ours)}, "error"},
	} {
		got, err := owned(c.eos, "worker-a")
		name := "error"
		switch {
		case err == nil && got == nil:
			name = ""
		case err == nil:
			name = got.Name
		}
		if name != c.want {
			t.Errorf("%s: owned = %v, %v; want %q", c.name, got, err, c.want)
		}
	}
}

// A node that serves its own record also refuses, as row 3, a record it
// served before and that another machine's node now owns: that record's
// block is Quarantined, its relay killed and a conflict added to it. A
// refusal with a step that fails is tried again before the node's own
// record is published.
func TestRunIsolatesRecordBesideItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(tn *testNode, runDir string)
	}{
		// Each fails at the start and at the first round after it. The
		// start tries the BlockQuarantine twice, the round once.
		{"the conflict is not added", func(tn *testNode, _ string) { tn.api.statusErrs = 2 }},
		{"the BlockQuarantine is not created", func(tn *testNode, _ string) { tn.bqs.fails = 3 }},
	} {
		t.Run(tc.name, func(t *testing.T) { isolateBesideOwn(t, tc.fail) })
	}
}

// A node whose own record fails its start, and is then deleted, stops as
// a node with no record of its own does, once it refused another
// machine's record.
func TestRunOwnRecordGoneBesideRefused(t *testing.T) {
	s := startBesideOwn(t, func(tn *testNode, _ string) {
		tn.api.casErrs = 1
		tn.api.onCAS = func() { tn.api.eo = v1alpha1.EndpointOwnership{} }
	})
	select {
	case err := <-s.r.done:
		s.r.done <- nil
		if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 3 {
			t.Errorf("Run = %v, want row 3", err)
		}
	case <-time.After(publishWait):
		t.Error("Run did not end")
		_ = s.r.stop()
	}
}

// A refusal whose note in the run directory is not written is not done:
// the node's own record is not published.
func TestRunRefusalNoteNotWritten(t *testing.T) {
	s := startBesideOwn(t, func(_ *testNode, runDir string) {
		if err := os.Mkdir(filepath.Join(runDir, testRecord+".refused"), 0o700); err != nil {
			t.Fatal(err)
		}
	})
	for deadline := time.Now().Add(10 * time.Second); len(nodeEvents(t, s.r.kube, "RecordNotRefused")) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no RecordNotRefused Event")
		}
	}
	if list, _ := s.r.kube.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{}); len(list.Items) != 0 {
		t.Errorf("%d slices published", len(list.Items))
	}
	if err := s.r.stop(); err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run: %v", err)
	}
}

// A node does not register while its own record is not served, even with
// no devices: a held claim's files may not be rebuilt yet (design L227).
func TestRunRegistersAfterOwnRecord(t *testing.T) {
	for _, tc := range []struct {
		name string
		// fail makes each round fail until undo is called.
		fail func(tn *testNode, runDir string) (undo func() error)
	}{
		{"own record not written", func(tn *testNode, _ string) func() error {
			tn.api.others, tn.api.statusErrs = nil, 1<<30
			return func() error {
				tn.api.mu.Lock()
				defer tn.api.mu.Unlock()
				tn.api.statusErrs = 0
				return nil
			}
		}},
		{"other record not refused", func(_ *testNode, runDir string) func() error {
			note := filepath.Join(runDir, testRecord+".refused")
			if err := os.Mkdir(note, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() error { return os.Remove(note) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var undo func() error
			s := startBesideOwn(t, func(tn *testNode, runDir string) {
				tn.api.lists = 0
				undo = tc.fail(tn, runDir)
			})
			// The third List comes after the second failed round, which
			// would have registered.
			for deadline := time.Now().Add(publishWait); ; time.Sleep(5 * time.Millisecond) {
				s.tn.api.mu.Lock()
				lists := s.tn.api.lists
				s.tn.api.mu.Unlock()
				if lists >= 3 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%d lists after %s, want 3", lists, publishWait)
				}
			}
			if _, err := os.Lstat(filepath.Join(s.r.pluginDir, "dra.sock")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("dra.sock before the node's own record is served: %v, want none", err)
			}
			if err := undo(); err != nil {
				t.Fatal(err)
			}
			s.r.devices(t, 1)
		})
	}
}

// Row 3 counts as refused only without another error beside it: a step
// that failed may have left the other machine's record not isolated.
func TestOnlyRow3(t *testing.T) {
	row3, row9, failed := &RowError{testRecord, 3}, &RowError{testRecord, 9}, errors.New("not written")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"no error", nil, false},
		{"row 3", row3, true},
		{"row 3 joined alone", errors.Join(row3), true},
		{"row 9", row9, false},
		{"row 9 joined alone", errors.Join(row9), false},
		{"failed step", failed, false},
		{"row 3 before a failed step", errors.Join(row3, failed), false},
		{"row 3 after a failed step", errors.Join(failed, row3), false},
	} {
		if got := onlyRow3(tc.err); got != tc.want {
			t.Errorf("%s: onlyRow3(%v) = %t, want %t", tc.name, tc.err, got, tc.want)
		}
	}
}

// besideOwn is a node restarted with a record of its own, on 10.77.0.12,
// and testRecord, which it served before and which another machine's
// node now owns, with a relay on it.
type besideOwn struct {
	tn         *testNode
	r          *testRun
	relay      *exec.Cmd
	moved, own *v1alpha1.EndpointOwnership
	blk, dir   string // own's device; the state directory
}

// startBesideOwn calls fail with the node's run directory, then starts the
// node.
func startBesideOwn(t *testing.T, fail func(tn *testNode, runDir string)) *besideOwn {
	t.Helper()
	tn := newTestNode(t)
	// The killed relay's socket is gone.
	setVar(t, &podUIDs, func(int) ([]string, error) {
		tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true}})
		return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil
	})
	tn.Addresses = func() ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.12")}, nil
	}
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	relay, a := heldSocket(t)
	tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{
		{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001"), Inode: a}}}})
	own := otherEO(t)
	tn.api.mu.Lock()
	moved := tn.api.eo.DeepCopy()
	moved.Spec.Owners = append(moved.Spec.Owners, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2})
	tn.api.others = []*v1alpha1.EndpointOwnership{moved}
	tn.api.eo = own
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.api.mu.Unlock()
	fail(tn, filepath.Join(dir, "run"))
	return &besideOwn{tn: tn, r: startRunIn(t, tn, dir), relay: relay, moved: moved, own: &own, blk: own.Spec.Blocks[0].Name, dir: dir}
}

// otherEO is testEO on 10.77.0.12.
func otherEO(t *testing.T) v1alpha1.EndpointOwnership {
	t.Helper()
	eo := testEO()
	blk := &eo.Spec.Blocks[0]
	b, err := endpoint.ParseBlockEntry(eo.Spec, *blk)
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("10.77.0.12")
	b.LocalIP, b.AdvertisedIP, b.GateIngress.BindIP = ip, ip, ip
	eo.Name, eo.Spec.LocalIP = "lab.10.77.0.12", ip.String()
	blk.AdvertisedIP, blk.GateIngress.BindIP, blk.Name = ip.String(), ip.String(), endpoint.DeviceName(b)
	return eo
}

func isolateBesideOwn(t *testing.T, fail func(tn *testNode, runDir string)) {
	s := startBesideOwn(t, fail)
	tn, r, relay, moved, own, dir := s.tn, s.r, s.relay, s.moved, s.own, s.dir
	if got := r.devices(t, 1); got[0].Name != s.blk {
		t.Errorf("published %s, want %s", got[0].Name, s.blk)
	}
	if got := nodeEvents(t, r.kube, "RecordNotRefused"); len(got) != 1 {
		t.Errorf("RecordNotRefused Events %q, want 1", got)
	}
	tn.api.mu.Lock()
	if c := moved.Status.Conflicts; len(c) != 1 || c[0].Reason != "ForeignMachine" {
		t.Errorf("conflicts of %s %+v at the publish, want one ForeignMachine", testRecord, c)
	}
	tn.api.mu.Unlock()
	tn.bqs.mu.Lock()
	if n := len(tn.bqs.objs); n != 1 {
		t.Errorf("%d BlockQuarantines at the publish, want 1", n)
	}
	tn.bqs.mu.Unlock()
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
	if err := r.stop(); err != nil {
		t.Errorf("Run: %v", err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	var moving state.BlockRecord
	err = errors.Join(state.View(db, func(tx *state.LocalTx) (err error) { moving, _, err = tx.Block(testRecord, testBlock); return err }), db.Close())
	if err != nil || moving.State != "Quarantined" {
		t.Errorf("block %s is %q, %v; want Quarantined", testBlock, moving.State, err)
	}
	tn.api.mu.Lock()
	if c := moved.Status.Conflicts; len(c) != 1 || c[0].Reason != "ForeignMachine" {
		t.Errorf("conflicts of %s %+v, want one ForeignMachine", testRecord, c)
	}
	if c := tn.api.eo.Status.Conflicts; len(c) != 0 {
		t.Errorf("conflicts of %s %+v, want none", own.Name, c)
	}
	tn.api.mu.Unlock()
	// After a reboot, a start that finds state.db may have lost its last
	// commit isolates the node's own record too.
	if err := os.RemoveAll(filepath.Join(dir, "run")); err != nil {
		t.Fatal(err)
	}
	loseLastCommit(t, dir)
	r = startRunIn(t, tn, dir)
	r.tainted(t)
	if err := r.stop(); err != nil {
		t.Errorf("Run after a lost commit: %v", err)
	}
}

// ownedElsewhere takes a record that state.db has acked and whose last
// owner is another machine on another node.
func TestOwnedElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name  string
		acked bool
		owner v1alpha1.Owner // the last
		want  bool
	}{
		{"another machine", true, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2}, true},
		{"not acked", false, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2}, false},
		{"this machine", true, v1alpha1.Owner{MachineUUID: testMachine, NodeName: "worker-b", Incarnation: 2}, false},
		{"this node", true, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-a", Incarnation: 2}, false},
	} {
		tn := newTestNode(t)
		if tc.acked {
			err := state.Update(tn.Ledger.DB, func(l *state.LocalTx) error {
				return l.ChangeGen(testRecord, func(g *state.Gen) error { g.LocalGen, g.AckedGen = 1, 1; return nil })
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		eo := testEO()
		eo.Spec.Owners = append(eo.Spec.Owners, tc.owner)
		got, err := ownedElsewhere(tn.Ledger.DB, []v1alpha1.EndpointOwnership{eo}, "worker-a", testMachine)
		if err != nil || (len(got) == 1) != tc.want {
			t.Errorf("%s: ownedElsewhere found %d, %v; want %t", tc.name, len(got), err, tc.want)
		}
	}
}

// count counts the fake API server's requests of verb on resource.
func (r *testRun) count(verb, resource string) int {
	c := 0
	for _, a := range r.kube.Actions() {
		if a.GetVerb() == verb && a.GetResource().Resource == resource {
			c++
		}
	}
	return c
}

// Rounds that find the blocks and the Node unchanged publish nothing.
func TestRunPublishesChangesOnly(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	writes := r.count("update", "resourceslices") + r.count("create", "resourceslices")
	rounds := r.count("get", "nodes")
	for deadline := time.Now().Add(publishWait); r.count("get", "nodes") < rounds+10; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d rounds in %v, want 10", r.count("get", "nodes")-rounds, publishWait)
		}
	}
	if got := r.count("update", "resourceslices") + r.count("create", "resourceslices"); got != writes {
		t.Errorf("%d slice writes in 10 rounds without a change, want none", got-writes)
	}
}

// A block added to the record of a running node is published without a
// taint, next to the one it had, with no restart.
func TestRunPublishesAddedBlock(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	eo, b := grownEO(t, 20256)
	tn.api.mu.Lock()
	tn.api.eo.Spec = eo.Spec
	tn.api.put(tn.api.eo.Status)
	tn.api.mu.Unlock()
	got := map[string]int{}
	for _, d := range r.devices(t, 2) {
		got[d.Name] = len(d.Taints)
	}
	if want := map[string]int{testBlock: 0, endpoint.DeviceName(b): 0}; !reflect.DeepEqual(got, want) {
		t.Errorf("devices and their taints %v, want %v", got, want)
	}
}

// The kubelet deletes the node's slices while the API server answers no
// Node Get: /readyz turns to 503 once they have differed for over 10 s,
// and back to 200 once they are back, while the republication still
// gets no answer.
func TestRunReadyzWhileNodeGetWaits(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	r.waitReadyz(t, http.StatusOK, 10*time.Second)
	list, err := r.kube.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r.kube.HangGets.Store(true)
	for _, s := range list.Items {
		if err := r.kube.ResourceV1().ResourceSlices().Delete(t.Context(), s.Name, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	r.waitReadyz(t, http.StatusServiceUnavailable, 15*time.Second)
	for _, s := range list.Items {
		s.ResourceVersion = ""
		// The publisher puts a deleted slice back after its sync delay; the fake
		// client ignores GenerateName, so its copy has the same empty name.
		if _, err := r.kube.ResourceV1().ResourceSlices().Create(t.Context(), &s, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	r.waitReadyz(t, http.StatusOK, 5*time.Second)
}

// Each of these calls of a round lasts TAPI, not longer, while the API
// server accepts the connection and does not answer.
func TestRoundCallsUnanswered(t *testing.T) {
	t.Parallel()
	cfg := unanswered(t, nil)
	client, err := kubernetes.NewForConfig(cfg)
	releases, err1 := kube.NewHolderReleases(cfg)
	if err := errors.Join(err, err1); err != nil {
		t.Fatal(err)
	}
	tn := newTestNode(t)
	tn.HolderReleases = releases
	pb, _ := publisher(t, tn, nil)
	for name, call := range map[string]func(context.Context){
		"Node read":          func(ctx context.Context) { _ = pb.publish(ctx, client, nil, tn.NodeName) },
		"HolderRelease list": func(ctx context.Context) { _ = tn.AnswerHolderReleases(ctx, client) },
		"Event post": func(ctx context.Context) {
			publish.NewNodeEvents(client.CoreV1(), tn.NodeName).Send(ctx, corev1.EventTypeWarning, "BlockNotInRecord", testBlock, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lastsTAPI(t, call)
		})
	}
}

// unanswered returns the config of an API server that answers the methods
// in answers, each with its object, and accepts other requests unanswered.
func unanswered(t *testing.T, answers map[string]runtime.Object) *rest.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o, ok := answers[r.Method]
		if !ok {
			_, _ = io.Copy(io.Discard, r.Body) // the server sees the client go only after the body
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if s, ok := o.(*metav1.Status); ok {
			w.WriteHeader(int(s.Code))
		}
		_ = json.NewEncoder(w).Encode(o)
	}))
	t.Cleanup(srv.Close)
	return &rest.Config{Host: srv.URL}
}

// lastsTAPI checks that call ends after TAPI, with a ctx of twice that.
func lastsTAPI(t *testing.T, call func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*reconcile.TAPI)
	defer cancel()
	start := time.Now()
	call(ctx)
	if d := time.Since(start); d < reconcile.TAPI || d >= 2*reconcile.TAPI {
		t.Errorf("ended after %s, want %s", d, reconcile.TAPI)
	}
}

// waitReadyz waits up to d for Run's /readyz to answer code.
func (r *testRun) waitReadyz(t *testing.T, code int, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); readyz(r.readyz) != code; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("/readyz %d after %s, want %d", readyz(r.readyz), d, code)
		}
	}
}

// Slices the kubelet deletes while it registers the plugin again are
// published again in the next round, the same, through the real helper,
// with no data race against the registration.
func TestRunRepublishesDeletedSlices(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	before := r.devices(t, 1)
	socks, err := filepath.Glob(filepath.Join(r.registrar, "*-reg.sock"))
	if err != nil || len(socks) != 1 {
		t.Fatalf("registrar sockets %q, %v; want one", socks, err)
	}
	conn, err := grpc.NewClient("unix://"+socks[0], grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	kubelet := registerapi.NewRegistrationClient(conn)
	ctx, stop := context.WithCancel(t.Context())
	var registering sync.WaitGroup
	registering.Go(func() {
		for ctx.Err() == nil {
			_, _ = kubelet.GetInfo(ctx, &registerapi.InfoRequest{})
			_, _ = kubelet.NotifyRegistrationStatus(ctx, &registerapi.RegistrationStatus{PluginRegistered: true})
		}
	})
	defer func() {
		stop()
		registering.Wait()
	}()
	list, err := r.kube.ResourceV1().ResourceSlices().List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Items {
		if err := r.kube.ResourceV1().ResourceSlices().Delete(t.Context(), s.Name, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	// devices gives up after 10 s, the helper's own resync after 30 s.
	if after := r.devices(t, 1); !reflect.DeepEqual(after, before) {
		t.Errorf("devices published again after %s: %+v, want %+v", time.Since(start), after, before)
	}
}

// A state.db removed within a boot, its generation mirror still there, is
// row 13 at start (design L405): the block is Quarantined as stale.
func TestRunMirrorAheadIsRow13(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, state.DBName)); err != nil {
		t.Fatal(err)
	}
	startRunIn(t, tn, dir).tainted(t)
	tn.bqs.mu.Lock()
	defer tn.bqs.mu.Unlock()
	for _, bq := range tn.bqs.objs {
		if bq.Spec.Reason != "LocalStateStale" {
			t.Errorf("BlockQuarantine for %s, want LocalStateStale", bq.Spec.Reason)
		}
	}
	if len(tn.bqs.objs) != 1 {
		t.Errorf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
	}
}

// servedThenCorrupt is a node that served its record in dir, so this
// boot's mirror is there, and then found its state.db corrupt.
func servedThenCorrupt(t *testing.T) (*testNode, string) {
	t.Helper()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, state.DBName), bytes.Repeat([]byte("x"), 9000), 0o600); err != nil {
		t.Fatal(err)
	}
	return tn, dir
}

// archivedRow9 checks a start of a new database of a corruption path once
// it published the device tainted and ended: one Event naming the
// archive, and row 9 with its conflict.
func (r *testRun) archivedRow9(t *testing.T, dir string) {
	t.Helper()
	r.tainted(t)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	arch, _ := filepath.Glob(filepath.Join(dir, "archive", "*", state.DBName))
	if got := nodeEvents(t, r.kube, "StateArchived"); len(arch) != 1 || len(got) != 1 || !strings.Contains(got[0], filepath.Dir(arch[0])) {
		t.Errorf("archived %q, StateArchived Events %q; want one naming the one archive", arch, got)
	}
	if c := r.api.eo.Status.Conflicts; len(c) != 1 || c[0].Reason != "LocalStateUntrusted" {
		t.Errorf("conflicts %+v, want row 9's", c)
	}
	for _, bq := range r.bqs.objs {
		if bq.Spec.Reason != "LocalStateUntrusted" {
			t.Errorf("BlockQuarantine %s for %s, want row 9's", bq.Name, bq.Spec.Reason)
		}
	}
}

// A corrupt state.db archived while this boot's mirror is there is row 9
// (design L407), also when the start that archived it stopped before its
// conflict was written.
func TestRunArchivedWithMirror(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		stop bool
	}{{"uninterrupted", false}, {"stopped before its conflict", true}} {
		t.Run(c.name, func(t *testing.T) {
			tn, dir := servedThenCorrupt(t)
			if c.stop {
				stopBeforeConflict(t, tn, dir)
			}
			startRunIn(t, tn, dir).archivedRow9(t, dir)
		})
	}
}

// A value that does not open stops the ledger once: every later
// transaction fails with that error and does not run. An error about a
// value that opens, or is not there, stops nothing: a start does not find it.
func TestLedgerStopsAtDamagedValue(t *testing.T) {
	var stops []error
	tn := newTestNode(t)
	tn.Ledger.Stop = func(err error) { stops = append(stops, err) }
	for _, key := range []string{testBlock, "ep-none"} {
		differs := &state.ValueError{Verdict: state.Corrupt, Path: [][]byte{[]byte("rec"), []byte(testRecord), []byte("blocks"), []byte(key)}}
		if err := tn.Ledger.Update(func(reconcile.Tx) error { return differs }); !errors.Is(err, differs) || len(stops) != 0 {
			t.Errorf("value at %s: %v, stops %v; want its error and none", key, err, stops)
		}
	}
	tn.spoil(t, "blocks", []byte(testBlock))
	err := tn.Ledger.Update(func(tx reconcile.Tx) error { _, err := tx.Holdings(); return err })
	if ve, ok := errors.AsType[*state.ValueError](err); !ok || ve.Verdict != state.Corrupt {
		t.Fatalf("Update: %v, want a corrupt value", err)
	}
	ran := false
	if again := tn.Ledger.Update(func(reconcile.Tx) error { ran = true; return nil }); ran || !errors.Is(again, err) {
		t.Errorf("Update after it: ran %t, %v; want %v without running", ran, again, err)
	}
	if len(stops) != 1 || !errors.Is(stops[0], err) {
		t.Errorf("Stop called with %v, want once with %v", stops, err)
	}
}

// A gen that does not open stops the ledger at the first transaction, which
// then stores nothing, also one that waits for the generation mirror.
func TestLedgerStopsAtDamagedGen(t *testing.T) {
	for _, behind := range []bool{false, true} {
		tn := newTestNode(t)
		tn.unprepared(t)
		stops := 0
		tn.Ledger.Stop = func(error) { stops++ }
		if behind {
			tn.Ledger.Mirror, tn.Ledger.behind = t.TempDir(), true
		}
		tn.spoil(t, "", []byte("gen"))
		tn.reboot(t) // Clean writes the block's new boot
		err := tn.Clean(t.Context())
		if _, ok := errors.AsType[*state.ValueError](err); !ok || stops != 1 {
			t.Errorf("mirror behind %t: Clean = %v, %d stops; want a corrupt value and 1", behind, err, stops)
		}
		if b := tn.block(t); b.State != "Cleaning" || b.StateBootID != testUID {
			t.Errorf("mirror behind %t: block %s of boot %s, want Cleaning of %s", behind, b.State, b.StateBootID, testUID)
		}
	}
	for _, c := range []struct {
		name string
		row  int
		run  func(*testNode) error
	}{
		{"round", 10, func(tn *testNode) error { return tn.reconcileRound(t.Context()) }},
		{"round", 6, func(tn *testNode) error { return tn.reconcileRound(t.Context()) }},
		{"start", 10, func(tn *testNode) error { return tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()) }},
		{"isolation", 10, func(tn *testNode) error { return tn.isolate(t.Context(), tn.api.eo.DeepCopy(), nil, 10) }},
		{"initialization", 6, func(tn *testNode) error { return tn.initialize(t.Context(), new(testEO()), nil) }},
		{"transfer", 10, func(tn *testNode) error { return tn.transfer(t.Context(), tn.api.eo.DeepCopy()) }},
	} {
		tn := newStartNode(t)
		if c.row == 10 {
			tn, _ = isolating(t, 10)
		} else if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		} else {
			tn.api.put(v1alpha1.EndpointOwnershipStatus{}) // as never written
		}
		stops := 0
		tn.Ledger.Stop = func(error) { stops++ }
		tn.spoil(t, "", []byte("gen"))
		if err := c.run(tn); err == nil || stops != 1 {
			t.Errorf("%s on row %d = %v, %d stops; want an error and 1", c.name, c.row, err, stops)
		}
	}
}

// A read-only transaction that meets a value that does not open stops the
// ledger too, once, also while writes are frozen.
func TestReadStopsAtDamagedValue(t *testing.T) {
	for _, c := range []struct {
		name   string
		bucket string // of the value, "" for gen
		read   func(*testNode) error
	}{
		{"events", "events", func(tn *testNode) error { return tn.SyncBlockQuarantines(t.Context()) }},
		{"metrics", "events", func(tn *testNode) error { return tn.countBlocks() }},
		{"round", "", func(tn *testNode) error { return tn.reconcileRound(t.Context()) }},
	} {
		for _, frozen := range []bool{false, true} {
			tn := newTestNode(t)
			tn.quarantineLate(t)
			stops := 0
			tn.Ledger.Stop = func(error) { stops++ }
			key := []byte("gen")
			for _, bq := range tn.bqs.objs {
				if c.bucket == "events" {
					id, err := ids.ParseEventID(bq.Spec.EventID)
					if err != nil {
						t.Fatal(err)
					}
					key = id[:]
				}
			}
			tn.spoil(t, c.bucket, key)
			if frozen {
				tn.Ledger.frozen = time.Now().Add(time.Hour)
			}
			for range 2 {
				err := c.read(tn)
				if _, ok := errors.AsType[*state.ValueError](err); !ok || stops != 1 {
					t.Errorf("%s, frozen %t: %v, %d stops; want a corrupt value and 1", c.name, frozen, err, stops)
				}
			}
			if err := tn.Ledger.Update(func(reconcile.Tx) error { return nil }); err == nil || errors.Is(err, reconcile.ErrRetry) {
				t.Errorf("%s, frozen %t: Update after it: %v, want the corrupt value", c.name, frozen, err)
			}
		}
	}
}

// A value of state.db that does not open ends a node that runs, with an
// Event and the exit status of a corrupt database. The next start archives
// the database, and row 9 isolates every block.
func TestRunEndsAtDamagedValue(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	r.spoil(t, "blocks", []byte(testBlock))
	err := r.ended(t)
	if _, ok := errors.AsType[*CorruptError](err); !ok {
		t.Errorf("Run = %v, want a CorruptError", err)
	}
	if got := nodeEvents(t, r.kube, "StateCorrupt"); len(got) != 1 || !strings.Contains(got[0], testBlock) {
		t.Errorf("StateCorrupt Events %q, want one naming the value of %s", got, testBlock)
	}
	startRunIn(t, tn, dir).archivedRow9(t, dir)
}

// freeze has tn's state.db writes wait until at, also while the node runs.
func (tn *testNode) freeze(t *testing.T, at time.Time) {
	t.Helper()
	_, release, err := locks.Acquire(t.Context(), locks.Local, localLock, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tn.Ledger.frozen = at
}

// A round of a node that runs stores a quarantine that was not stored.
func TestRunRetriesQuarantine(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.waitTaint(t, "Available")
	tn.freeze(t, time.Now().Add(time.Hour))
	if err := tn.quarantine(t.Context(), testBlock, "Available", "WitnessMismatch"); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("quarantine: %v, want ErrRetry", err)
	}
	tn.freeze(t, time.Time{})
	if got := r.waitTaint(t, "Quarantined"); got != "Quarantined" {
		t.Errorf("block %s, want Quarantined", got)
	}
}

// A start stores the quarantine that an earlier process of the boot did
// not, and stops at a note of them that it cannot read.
func TestRunStoresNotedQuarantine(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.waitTaint(t, "Available")
	tn.freeze(t, time.Now().Add(time.Hour))
	if err := tn.quarantine(t.Context(), testBlock, "Available", "WitnessMismatch"); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("quarantine: %v, want ErrRetry", err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.unstored = nil // as in a new process
	r = startRunIn(t, tn, dir)
	if got := r.waitTaint(t, "Quarantined"); got != "Quarantined" {
		t.Errorf("block %s after the restart, want Quarantined", got)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if len(tn.bqs.objs) != 1 {
		t.Errorf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if bq.Spec.Reason != "WitnessMismatch" {
			t.Errorf("BlockQuarantine for %s, want WitnessMismatch", bq.Spec.Reason)
		}
	}
	note := filepath.Join(dir, "run", filepath.Base(state.UnstoredPath))
	if err := os.WriteFile(note, []byte("v1 x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = startRunIn(t, tn, dir)
	if err := r.ended(t); err == nil || !strings.Contains(err.Error(), note) {
		t.Errorf("Run with a note it cannot read: %v, want an error naming %s", err, note)
	}
}

// Stored files that differ from their recorded SHA-256 end a start with an
// error of its own: no verification finds them, so nothing is archived.
func TestStartStoredFilesDiffer(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.EndpointSHA256 = b.CDISHA256; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	r = startRunIn(t, tn, dir)
	err = r.ended(t)
	if _, corrupt := errors.AsType[*CorruptError](err); err == nil || corrupt {
		t.Errorf("Run = %v, want an error that is no CorruptError", err)
	}
	arch, _ := filepath.Glob(filepath.Join(dir, "archive", "*"))
	if got := nodeEvents(t, r.kube, "StateCorrupt"); len(got) != 0 || len(arch) != 0 {
		t.Errorf("StateCorrupt Events %q, archives %q; want none", got, arch)
	}
}

// stopBeforeConflict starts the node in dir and stops it once it tried
// to write a conflict, which the API server refuses.
func stopBeforeConflict(t *testing.T, tn *testNode, dir string) {
	t.Helper()
	const refused = 1000
	tn.api.mu.Lock()
	tn.api.statusErrs = refused
	tn.api.mu.Unlock()
	r := startRunIn(t, tn, dir)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		tn.api.mu.Lock()
		tried := tn.api.statusErrs < refused
		tn.api.mu.Unlock()
		if tried {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the start wrote no conflict in 10 s")
		}
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.api.statusErrs = 0
}

// Every start of one boot uses the bootNonce of its first start, so a
// restart finds the record in step; a bootNonce the node never stored is
// row 10, which Quarantines the block.
func TestRunRestartsInOneBoot(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	for i := range 3 {
		r := startRunIn(t, tn, dir)
		r.devices(t, 1)
		if err := r.stop(); err != nil {
			t.Fatalf("start %d: %v", i+1, err)
		}
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	var boots []state.BootEntry
	err = errors.Join(state.Update(db, func(tx *state.LocalTx) (err error) { boots, err = tx.Boots(); return err }), db.Close())
	tn.api.mu.Lock()
	ext := tn.api.eo.Status.BootNonce
	tn.api.eo.Status.BootNonce = (ids.Nonce{7}).String()
	tn.api.mu.Unlock()
	if err != nil || len(boots) != 1 || boots[0].BootID != testUID || boots[0].Nonce.String() != ext {
		t.Fatalf("boots %+v, %v; want one, boot %s with the external bootNonce %s", boots, err, testUID, ext)
	}
	startRunIn(t, tn, dir).tainted(t)
}

// Every start of one boot uses the boot's bootNonce, and the first start
// of a new boot writes the new one (design L393): a grant then needs it.
func TestRunNewBootWritesNonce(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	var used []ids.Nonce
	for i, boot := range []string{testUID, testUID, "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"} {
		tn.BootID = boot
		r := startRunIn(t, tn, dir)
		r.devices(t, 1)
		used = append(used, tn.Reconcile.BootNonce)
		if i == 2 {
			if _, err := tn.prepare(t); err != nil {
				t.Errorf("Prepare in a new boot: %v", err)
			}
		}
		if err := r.stop(); err != nil {
			t.Fatalf("start %d: %v", i+1, err)
		}
	}
	if used[1] != used[0] || used[2] == used[0] {
		t.Errorf("bootNonces %v, want the first two equal and the third new", used)
	}
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	if ext := tn.api.eo.Status.BootNonce; ext != used[2].String() {
		t.Errorf("external bootNonce %s, want %s", ext, used[2])
	}
}

// A restore of etcd to before the boot puts the earlier boot's bootNonce
// back, and the next round writes this boot's again (design L394).
func TestRunWritesBackNonce(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.api.mu.Lock()
	before := tn.api.eo.Status
	tn.api.mu.Unlock()
	tn.BootID = otherUID
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	tn.api.mu.Lock()
	tn.api.put(before)
	tn.api.mu.Unlock()
	want := tn.Reconcile.BootNonce.String()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		tn.api.mu.Lock()
		got := tn.api.eo.Status.BootNonce
		tn.api.mu.Unlock()
		if got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("record's bootNonce %s after 10 s, want this boot's %s", got, want)
		}
	}
}

// A served record gets a heartbeat, a new writeID and nothing else, from
// reconcile.Periodic.
func TestRunWritesHeartbeat(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.api.mu.Lock()
	before := tn.api.eo.Status
	tn.api.mu.Unlock()
	for deadline := time.Now().Add(publishWait); ; time.Sleep(10 * time.Millisecond) {
		tn.api.mu.Lock()
		after := tn.api.eo.Status
		tn.api.mu.Unlock()
		if after.WriteID != before.WriteID {
			after.WriteID = before.WriteID
			if !reflect.DeepEqual(after, before) {
				t.Errorf("status %+v after a heartbeat, want %+v with a new writeID", after, before)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no heartbeat within %s", publishWait)
		}
	}
}

// leaveIntent starts and stops a node on dir, then leaves in open in its
// state.db, sent once unless it is Written, as a process that ended
// would; without a base, its base is the record as the node left it.
func leaveIntent(t *testing.T, tn *testNode, dir string, in reconcile.Intent) {
	t.Helper()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	tn.Ledger = &Ledger{DB: db, Record: tn.api.eo.Name, Now: time.Now, GrantFiles: tn.grantFiles}
	in.BaseRV = cmp.Or(in.BaseRV, tn.api.eo.ResourceVersion)
	err = tn.Ledger.Update(func(tx reconcile.Tx) error {
		local, acked, err := tx.Gens()
		if err != nil {
			return err
		}
		in.TargetGen = local + 1
		if err := tx.SetGens(in.TargetGen, acked); err != nil {
			return err
		}
		if err := tx.WriteIntent(in); err != nil || in.State == reconcile.Written {
			return err
		}
		w, err := tx.NextWriteID()
		if err != nil {
			return err
		}
		return tx.AddAttempt(in.TxnID, w)
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

// sentGrant is testUID's grant intent, sent.
var sentGrant = reconcile.Intent{TxnID: ids.TxnID{5}, Kind: reconcile.Grant, State: reconcile.Sent,
	Body: reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID, PodUID: testPod}}

// An intent an earlier process left open is settled at the next start
// (decision 8): one never sent is abandoned, and a sent one goes through
// RetryCAS, so that a later Prepare grants.
func TestRunSettlesLeftIntents(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		st      reconcile.IntentState
		stale   bool // the base resourceVersion moved since the CAS
		grant   bool
		newBoot bool
	}{
		{"never sent", reconcile.Written, false, false, false},
		{"sent on a base that moved", reconcile.Sent, true, false, false},
		{"grant sent on its base", reconcile.Sent, false, true, false},
		{"grant sent, new boot", reconcile.Sent, false, true, true},
	} {
		tn := newTestNode(t)
		tn.api.eo = testEO()
		tn.api.put(v1alpha1.EndpointOwnershipStatus{})
		dir := t.TempDir()
		in := reconcile.Intent{TxnID: ids.TxnID{5}, Kind: reconcile.CoolingToAvailable, State: c.st,
			Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
		if c.grant {
			in = sentGrant
		}
		if c.stale {
			in.BaseRV = "1"
		}
		leaveIntent(t, tn, dir, in)
		if c.newBoot {
			tn.BootID = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
		}
		r := startRunIn(t, tn, dir)
		// Published once the record is reconciled and synced.
		r.devices(t, 1)
		if _, err := tn.prepare(t); err != nil {
			t.Errorf("%s: Prepare after the restart: %v", c.name, err)
		}
		// The grant's CAS, not a write under it, carries a new bootNonce.
		tn.api.mu.Lock()
		if ext, want := tn.api.eo.Status.BootNonce, tn.Reconcile.BootNonce.String(); ext != want {
			t.Errorf("%s: external bootNonce %s, want %s", c.name, ext, want)
		}
		tn.api.mu.Unlock()
		if err := r.stop(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// A relaxation that took effect at start on a block that is not cooling
// in this boot is row 5 the node does not complete. It stops the start:
// left open, it would refuse every relaxation.
func TestRunStopsOnConfirmedRelax(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	leaveIntent(t, tn, dir, reconcile.Intent{TxnID: ids.TxnID{5}, Kind: reconcile.CoolingToAvailable, State: reconcile.Sent,
		Body: reconcile.Body{Block: testBlock, ToState: "Available"}})
	r := startRunIn(t, tn, dir)
	select {
	case err := <-r.done:
		r.done <- nil
		if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 5 {
			t.Errorf("Run = %v, want row 5", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run with a relaxation that took effect did not end")
	}
}

// A relaxation of this boot whose CAS the record shows, left uncommitted
// by the process that sent it, is completed at the next start (row 5): a
// grant gets its files and holds the block, a cooled block is offered.
func TestRunCompletesRow5(t *testing.T) {
	t.Parallel()
	cooled := reconcile.Intent{TxnID: ids.TxnID{5}, Kind: reconcile.CoolingToAvailable, State: reconcile.Sent,
		Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
	for _, c := range []struct {
		name  string
		in    reconcile.Intent
		state string // of the block as the process ended
		shown bool   // the record shows the CAS; else RetryCAS sends it
		want  string
	}{
		{"grant", sentGrant, "Available", true, "Prepared"},
		{"cooled block", cooled, "Cooling", true, "Available"},
		{"cooled block, CAS sent again", cooled, "Cooling", false, "Available"},
	} {
		t.Run(c.name, func(t *testing.T) { completesRow5(t, c.in, c.state, c.shown, c.want) })
	}
}

// completesRow5 leaves in with the block in state left, and with its CAS
// on the record if shown, and checks that the block is want after a
// restart.
func completesRow5(t *testing.T, in reconcile.Intent, left string, shown bool, want string) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	leaveIntent(t, tn, dir, in)
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.StateBootID = left, tn.BootID
			return nil
		})
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if shown {
		showCAS(t, tn, dir, in.TxnID)
	}
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if b := tn.block(t); b.State != want {
		t.Errorf("block %s after the restart, want %s", b.State, want)
	}
	if _, err := tn.prepare(t); err != nil {
		t.Errorf("Prepare after the restart: %v", err)
	}
	if err := r.stop(); err != nil {
		t.Error(err)
	}
}

// The round that offers a cooled block again writes Ended to the
// RelayEpoch of the block's last epoch.
func TestRunEndsEpochOfCooledBlock(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.Boottime = func() int64 { return int64(CoolingTime) }
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	epoch := ids.EpochID{3}
	name := v1alpha1.RelayEpochName("worker-a", testBlock, epoch.String(), false)
	err = state.Update(db, func(tx *state.LocalTx) error {
		return errors.Join(tx.AddEpoch(testRecord, epoch, state.Epoch{Block: testBlock, ClaimUID: testUID, BootID: testUID, RelayEpoch: name, End: "PlannedEnd"}),
			tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State, b.StateBootID, b.StateBoottime, b.Epoch = "Cooling", tn.BootID, 0, epoch
				return nil
			}))
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	tn.res.objs = map[string]*v1alpha1.RelayEpoch{name: {ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.RelayEpochSpec{Epoch: epoch.String()}}}
	r = startRunIn(t, tn, dir)
	if got := r.waitTaint(t, "Available"); got != "Available" {
		t.Fatalf("block shows %s, want Available", got)
	}
	re, err := tn.res.Get(t.Context(), name)
	if err != nil || re.Status.Node.Phase != "Ended" {
		t.Errorf("RelayEpoch %+v, %v; want phase Ended", re, err)
	}
}

// showCAS puts on the record the CAS of intent txn, which dir's state.db
// holds sent once.
func showCAS(t *testing.T, tn *testNode, dir string, txn ids.TxnID) {
	t.Helper()
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	var w []ids.WriteID
	var in state.Intent
	err = state.Update(db, func(tx *state.LocalTx) (err error) {
		if in, _, err = tx.Intent(testRecord, txn); err != nil {
			return err
		}
		w, err = tx.Attempts(testRecord, txn)
		return err
	})
	if err := errors.Join(err, db.Close()); err != nil || len(w) != 1 {
		t.Fatalf("attempts %v, %v", w, err)
	}
	st := tn.api.eo.Status
	st.TxnID, st.WriteID, st.Generation = txn.String(), w[0].String(), int64(in.TargetGen)
	tn.api.put(st)
}

// A relaxation that adds a block, left uncommitted after its CAS took
// effect, is completed at the next start from the record's block (row
// 5): Available, Retired if the record retired it since, or not stored
// if the record does not list it. The node serves its record after that
// start and the one after it.
func TestRunCompletesAddedBlock(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		shown, retired bool
		listed         bool
		want           string // the block's state, "" if not stored
	}{
		{"CAS on the record", true, false, true, "Available"},
		{"CAS sent again", false, false, true, "Available"},
		{"retired since", true, true, true, "Retired"},
		{"not listed", true, false, false, ""},
	} {
		tn := newTestNode(t)
		tn.api.eo = testEO()
		tn.api.put(v1alpha1.EndpointOwnershipStatus{})
		eo, b := grownEO(t, 20256)
		name := endpoint.DeviceName(b)
		dir := t.TempDir()
		in := reconcile.Intent{TxnID: ids.TxnID{5}, Kind: reconcile.AddBlock, State: reconcile.Sent,
			Body: reconcile.Body{Block: name, ToState: "Available"}}
		leaveIntent(t, tn, dir, in)
		if c.listed {
			tn.api.eo.Spec = eo.Spec
			tn.api.eo.Spec.Blocks[1].Retired = c.retired
		}
		if c.shown {
			showCAS(t, tn, dir, in.TxnID)
		}
		devices := 1
		if c.want == "Available" {
			devices = 2
		}
		for range 2 {
			r := startRunIn(t, tn, dir)
			d := r.devices(t, devices)
			if i := slices.IndexFunc(d, func(d resourceapi.Device) bool { return d.Name == name }); (i >= 0) != (devices == 2) || i >= 0 && len(d[i].Taints) != 0 {
				t.Errorf("%s: devices %+v, want %s published without taints only if Available", c.name, d, name)
			}
			if got, ok := tn.stored(t, name); got.State != c.want || ok != (c.want != "") {
				t.Errorf("%s: block %+v, stored %v; want %q", c.name, got, ok, c.want)
			}
			tn.noIntent(t, c.name)
			if err := r.stop(); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
}

// A grant left Sent stays for the claim's next Prepare, which settles and
// commits it in one call: a start before that Prepare leaves it as it is,
// so that the start after it does not find the CAS on the record (row 5).
func TestRunRestartsWithSentGrant(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	leaveIntent(t, tn, dir, sentGrant)
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Errorf("Prepare after two starts: %v", err)
	}
}

// Run goes on, with its block published Frozen, after a start that finds a
// grant's CAS on the record below an unacked conflict.
func TestRunStartsBelowRow4(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	tn.api.mu.Lock()
	tn.api.lostCAS = 1
	tn.api.mu.Unlock()
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("prepare: %v, want an unknown CAS outcome", err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.unackedConflict()
	r = startRunIn(t, tn, dir)
	r.tainted(t)
	if err := r.stop(); err != nil {
		t.Errorf("Run: %v", err)
	}
}

// failInit starts a node on dir whose writes of the record's status fail
// until statusErrs is 0 again, and waits for the first.
func failInit(t *testing.T, tn *testNode, dir string) *testRun {
	t.Helper()
	const failing = 1 << 30
	tn.api.statusErrs = failing
	r := startRunIn(t, tn, dir)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		tn.api.mu.Lock()
		failed := tn.api.statusErrs < failing
		tn.api.mu.Unlock()
		if failed {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatal("no status write within 10 s")
		}
	}
}

// A start after first initializations that all failed before their CAS
// initializes the record.
func TestRunInitializesAfterFailedInit(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := failInit(t, tn, dir)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.api.statusErrs = 0
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	if gen := tn.api.eo.Status.Generation; gen != 1 {
		t.Errorf("external generation %d, want 1", gen)
	}
}

// A record that takes the place of one whose start failed gets a state
// of its own in state.db.
func TestRunReplacesRecordAfterFailedInit(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.Addresses = func() ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.12")}, nil
	}
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := failInit(t, tn, dir)
	eo := otherEO(t)
	tn.api.mu.Lock()
	tn.api.eo, tn.api.statusErrs = eo, 0
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.api.mu.Unlock()
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	var g state.Gen
	var b state.BlockRecord
	err = errors.Join(state.View(db, func(tx *state.LocalTx) (err error) {
		if g, err = tx.Gen(eo.Name); err == nil {
			b, _, err = tx.Block(eo.Name, eo.Spec.Blocks[0].Name)
		}
		return err
	}), db.Close())
	if err != nil || g.AckedGen != 1 || b.State != "Available" {
		t.Errorf("record %s has ackedGen %d and a block %q, %v; want 1 and Available", eo.Name, g.AckedGen, b.State, err)
	}
}

// startWaiting starts a node that ran before, with testBlock as change left
// it in this boot and an hour between the periodic rounds.
func startWaiting(t *testing.T, tn *testNode, change func(b *state.BlockRecord)) *testRun {
	t.Helper()
	setVar(t, &period, time.Hour)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	begin := time.Now()
	tn.Boottime = func() int64 { return int64(CoolingTime + time.Since(begin)) }
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.StateBootID = tn.BootID
			change(b)
			return nil
		})
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	return startRunIn(t, tn, dir)
}

// A block whose Cooling ends between two periodic rounds is offered then.
func TestRunOffersCooledBlock(t *testing.T) {
	tn := newTestNode(t)
	r := startWaiting(t, tn, func(b *state.BlockRecord) {
		b.State, b.StateBoottime = "Cooling", tn.Boottime()-int64(CoolingTime-3*time.Second)
	})
	if got := r.waitTaint(t, "Available"); got != "Available" {
		t.Errorf("block shows %s, want Available", got)
	}
}

// A cooled block whose offer the API server refuses, and one whose quiet
// window ended with its counter unread, wait for the next periodic round.
func TestRunLeavesEndedWait(t *testing.T) {
	for _, c := range []struct {
		state string
		stay  func(tn *testNode, b *state.BlockRecord)
	}{
		{"Cooling", func(tn *testNode, b *state.BlockRecord) {
			b.StateBoottime = tn.Boottime() - int64(CoolingTime)
			tn.api.statusErrs = math.MaxInt
		}},
		{"Cleaning", func(tn *testNode, b *state.BlockRecord) {
			b.StateBoottime = tn.Boottime() - int64(QuietWindow)
			b.QuietBootID, b.QuietBoottime, b.QuietFloor = tn.BootID, b.StateBoottime, tn.Monotonic()
			tn.Media = func(context.Context, string) (MediaCount, error) { return MediaCount{}, errors.New("no table") }
		}},
	} {
		t.Run(c.state, func(t *testing.T) {
			tn := newTestNode(t)
			r := startWaiting(t, tn, func(b *state.BlockRecord) {
				b.State = c.state
				c.stay(tn, b)
			})
			r.devices(t, 1)
			rounds := r.count("get", "nodes")
			time.Sleep(3 * time.Second)
			if got := r.count("get", "nodes") - rounds; got > 1 || r.taint(t) != c.state {
				t.Errorf("%d rounds in the 3 s after the first publication, block %s; want 1 at most, %s", got, r.taint(t), c.state)
			}
		})
	}
}

// A block that an Unprepare frees between two periodic rounds is cleaned then.
func TestRunCleansUnpreparedBlock(t *testing.T) {
	setVar(t, &period, time.Hour)
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.mustPrepare(t)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if got := r.waitTaint(t, "Cooling"); got != "Cooling" {
		t.Errorf("block shows %s, want Cooling", got)
	}
}

// A SIGTERM while a cooled block's relaxation is at its CAS still commits
// it, so that the next start does not find a relaxation that took effect
// and was never committed.
func TestRunStopDuringCoolingRelax(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	var boottime atomic.Int64
	tn.Boottime = boottime.Load
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.StateBootID, b.StateBoottime = "Cooling", tn.BootID, 0
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	tn.api.mu.Lock()
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		go func() { stopped <- r.stop() }()
		select {
		case err := <-stopped:
			stopped <- err
		case <-time.After(time.Second): // within the CAS's TAPI
		}
	}
	tn.api.mu.Unlock()
	boottime.Store(int64(CoolingTime))
	if err := <-stopped; err != nil {
		t.Fatalf("Run: %v", err)
	}
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	if got := r.waitTaint(t, "Available"); got != "Available" {
		t.Errorf("block shows %s after the restart, want Available", got)
	}
}

// A SIGTERM while the first initialization is at its CAS still commits
// it, so that the next start finds the record initialized.
func TestRunStopDuringInit(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	stops := make(chan func() error, 1)
	stopped := make(chan error, 1)
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		stop := <-stops
		go func() { stopped <- stop() }()
		select {
		case err := <-stopped:
			stopped <- err
		case <-time.After(time.Second): // within the CAS's TAPI
		}
	}
	stops <- startRunIn(t, tn, dir).stop
	if err := <-stopped; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	if gen := tn.api.eo.Status.Generation; gen != 1 {
		t.Errorf("external generation %d, want 1", gen)
	}
}

// A relay authorized before dra-voip-node restarted is watched again, so
// that its block leaves Starting when the relay ends after the restart.
func TestRunWatchesRelayAfterRestart(t *testing.T) {
	own := ownSocket(t) // open until the node has stopped
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	var alive atomic.Bool
	alive.Store(true)
	tn.Alive = func(proc.Identity) (bool, error) { return alive.Load(), nil }
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", own)})
	if rep, err := tn.ask(testUID); err != nil || rep.Result != authority.OK {
		t.Fatalf("AuthorizeStart: %+v, %v", rep, err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	// A new process knows no relay; the relay's gate socket goes with it.
	tn.relays = nil
	tn.setDumps(nil)
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	alive.Store(false)
	if got := r.waitTaint(t, "Cleaning", "Cooling"); got != "Cleaning" && got != "Cooling" {
		t.Errorf("the relay ended after the restart; block shows %s, want Cleaning or Cooling", got)
	}
}

// A failed Create of the BlockQuarantine for a relay of an earlier boot
// does not end the start: a later round creates it.
func TestRunAcrossBootCreateFails(t *testing.T) {
	own := ownSocket(t) // open until the node has stopped
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", own)})
	if rep, err := tn.ask(testUID); err != nil || rep.Result != authority.OK {
		t.Fatalf("AuthorizeStart: %+v, %v", rep, err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.relays = nil
	tn.setDumps(nil)
	tn.BootID = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	tn.bqs.err = errors.New("refused")
	r = startRunIn(t, tn, dir)
	r.devices(t, 1)
	tn.bqs.mu.Lock()
	tn.bqs.err = nil
	tn.bqs.mu.Unlock()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		tn.bqs.mu.Lock()
		n := len(tn.bqs.objs)
		tn.bqs.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d BlockQuarantines after the start, want 1", n)
		}
	}
}

// A RelayEpoch the API server lost is back after a periodic round, with
// its phase.
func TestRunRecreatesLostRelayEpoch(t *testing.T) {
	own := ownSocket(t) // open until the node has stopped
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", own)})
	rep, err := tn.ask(testUID)
	if err != nil || rep.Result != authority.OK {
		t.Fatalf("AuthorizeStart: %+v, %v", rep, err)
	}
	name := v1alpha1.RelayEpochName("worker-a", testBlock, rep.Epoch, false)
	if err := tn.res.Delete(t.Context(), name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		re, err := tn.res.Get(t.Context(), name)
		if err == nil && re.Status.Node.Phase == "Starting" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("RelayEpoch %s not created again with phase Starting: %v, %+v", name, err, re)
		}
	}
}

// A failed self check stops the start before the node registers, and
// names the check (design L209).
func TestRunSelfCheckFails(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.SelfCheck = func(context.Context) hostcheck.Report {
		return hostcheck.Report{Checks: []hostcheck.Check{{Name: "kubelet-listener", OK: true}, {Name: "tcp-bound-only", Detail: "not seen"}}}
	}
	r := startRun(t, tn)
	select {
	case err := <-r.done:
		r.done <- nil
		if err == nil || !strings.Contains(err.Error(), "tcp-bound-only: not seen") {
			t.Errorf("Run = %v, want the failed check", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run with a failed self check did not end")
	}
	if log := tn.log.String(); strings.Contains(log, `"kind":"register"`) || !strings.Contains(log, `"kind":"self-check"`) {
		t.Errorf("events %q, want self-check and no register", log)
	}
}

// Run moves the files of a claim state.db does not know to the archive
// before it serves the record.
func TestRunArchivesOrphans(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	const orphan = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	tn.Claims = filepath.Join(dir, "claims")
	if err := os.Mkdir(tn.Claims, 0o700); err != nil {
		t.Fatal(err)
	}
	writeClaimFiles(t, tn, orphan)
	// A file where the archive goes fails the move, and the node does not
	// register.
	archive := filepath.Join(dir, "archive")
	if err := os.WriteFile(archive, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := startRunIn(t, tn, dir).ended(t); !errors.Is(err, syscall.ENOTDIR) || strings.Contains(tn.log.String(), `"kind":"register"`) {
		t.Errorf("Run = %v, events %q; want %v and no register", err, tn.log.String(), syscall.ENOTDIR)
	}
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	startRunIn(t, tn, dir).devices(t, 1)
	moved, _ := filepath.Glob(filepath.Join(dir, "archive", "*", orphan, "endpoint.json"))
	if _, err := os.Lstat(filepath.Join(tn.CDI, files.CDIFileName(orphan))); len(moved) != 1 || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("config directory archived as %q; CDI spec in place: %v; want both moved", moved, err)
	}
}

// A node whose first List fails does not register until it has rebuilt
// its held claims' files (design L227): the kubelet could start their
// containers without the CDI specs, which a reboot clears.
func TestRunRegistersAfterRebuild(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	cdi := filepath.Join(tn.CDI, files.CDIFileName(testUID))
	if err := os.Remove(cdi); err != nil {
		t.Fatal(err)
	}
	tn.api.mu.Lock()
	tn.api.listErrs = 5
	tn.api.mu.Unlock()
	r = startRunIn(t, tn, dir)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		_, sockErr := os.Lstat(filepath.Join(r.pluginDir, "dra.sock"))
		_, cdiErr := os.Lstat(cdi)
		if sockErr == nil && cdiErr != nil {
			t.Fatalf("registered with the CDI spec missing: %v", cdiErr)
		}
		if sockErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not registered after 10 s")
		}
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	// The event marks the start of registration, after the rebuild.
	if log := tn.log.String(); strings.LastIndex(log, `"kind":"register"`) < strings.LastIndex(log, `"kind":"rename"`) {
		t.Errorf("events %q: register before the rebuild's rename", log)
	}
}

// Each registration attempt is numbered, with its result, in the events
// of one process. A Node with a new UID gets a new plugin, whose start
// fails here without the plugin directory.
func TestRunRecordsRegisterAttempts(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = v1alpha1.EndpointOwnership{}
	r := startRun(t, tn)
	r.devices(t, 0)
	// Ready once the plugin's slice is seen: the drop below then marks
	// its stop.
	for deadline := time.Now().Add(10 * time.Second); readyz(r.readyz) != http.StatusOK; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("/readyz %d 10 s after the slice was published, want 200", readyz(r.readyz))
		}
	}
	if err := os.RemoveAll(r.pluginDir); err != nil {
		t.Fatal(err)
	}
	nd := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: tn.NodeName, UID: "5d2e"}}
	if _, err := r.kube.CoreV1().Nodes().Update(t.Context(), nd, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	// The old plugin stops right before the new one starts.
	for deadline := time.Now().Add(10 * time.Second); readyz(r.readyz) == http.StatusOK; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still ready 10 s after the Node's UID changed")
		}
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	var got []string
	processes := map[string]bool{}
	for line := range strings.Lines(tn.log.String()) {
		var e events.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, events.Prefix)), &e); err != nil {
			t.Fatalf("event line %q: %v", line, err)
		}
		processes[e.Process] = true
		if strings.HasPrefix(e.Kind, "register") {
			got = append(got, e.Kind+" "+string(e.Data))
		}
	}
	want := []string{`register {"attempt":1,"node":"worker-a"}`, `register-result {"attempt":1}`,
		`register {"attempt":2,"node":"worker-a"}`, `register-result {"attempt":2,"error":`}
	if len(got) < len(want) || !slices.Equal(got[:3], want[:3]) || !strings.HasPrefix(got[3], want[3]) {
		t.Errorf("register events %q, want the first four to be %q", got, want)
	}
	if len(processes) != 1 || processes[""] {
		t.Errorf("process IDs %v, want one", processes)
	}
}

// A first List the API server does not answer ends within 2 TAPI and is
// logged, and the next round registers.
func TestRunFirstListUnanswered(t *testing.T) {
	logs := captureLog(t)
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	tn.api.listHangs = 1
	r := startRun(t, tn)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if d := tn.api.hungFor; d <= 0 || d > 2*reconcile.TAPI {
		t.Errorf("first List's timeout %v, want at most %v", d, 2*reconcile.TAPI)
	}
	if !strings.Contains(logs.String(), "first round failed") || !strings.Contains(logs.String(), "deadline exceeded") {
		t.Errorf("log %q, want the first round's deadline", logs.String())
	}
}

// servingReadyz starts Run and returns the /readyz address once Run
// serves it.
func servingReadyz(t *testing.T) string {
	t.Helper()
	tn := newTestNode(t)
	tn.api.eo = v1alpha1.EndpointOwnership{}
	r := startRun(t, tn)
	r.devices(t, 0)
	u, err := url.Parse(r.readyz)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

// dialReadyz opens a connection to addr, closed when the test ends, and
// sends send on it.
func dialReadyz(t *testing.T, addr, send string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := io.WriteString(c, send); err != nil {
		t.Fatal(err)
	}
	return c
}

// A /readyz client that stays idle after a request or stops halfway
// through its header is cut off, and a large header is refused.
func TestReadyzBoundsClients(t *testing.T) {
	t.Parallel()
	addr := servingReadyz(t)
	req := "GET /readyz HTTP/1.1\r\nHost: x\r\n"
	big := dialReadyz(t, addr, req+"X-A: "+strings.Repeat("a", 16<<10)+"\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(big), nil)
	switch {
	case err != nil:
		t.Errorf("request with a 16 KiB header: %v, want 431", err)
	case resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge:
		t.Errorf("request with a 16 KiB header: %s, want 431", resp.Status)
	}
	slow := map[string]net.Conn{"idle after a request": dialReadyz(t, addr, req+"\r\n"), "header not ended": dialReadyz(t, addr, req)}
	for name, c := range slow {
		_ = c.SetReadDeadline(time.Now().Add(time.Minute))
		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Errorf("%s: %v, want the server to close the connection", name, err)
		}
	}
}

// /readyz serves readyzConns connections at once: a request on one more
// is answered only once the server cuts off a client that holds one.
func TestReadyzConnectionLimit(t *testing.T) {
	t.Parallel()
	addr := servingReadyz(t)
	// The server cuts none off before start plus readyzTimeout.
	start := time.Now()
	for range readyzConns {
		dialReadyz(t, addr, "")
	}
	c := dialReadyz(t, addr, "GET /readyz HTTP/1.1\r\nHost: x\r\n\r\n")
	_ = c.SetReadDeadline(time.Now().Add(time.Minute))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("request past %d held connections: %v after %v, want an answer once they are cut off", readyzConns, err, time.Since(start))
	}
	if d := time.Since(start); d < readyzTimeout {
		t.Errorf("request past %d held connections: answered after %v, want no answer while they are held", readyzConns, d)
	}
	_ = resp.Body.Close()
}

// A start migrates a state.db of schema 1 and then serves it.
func TestRunMigratesSchema1(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, state.DBName)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	meta, k := [][]byte{[]byte("meta")}, []byte("schema")
	err = db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(meta[0]).Put(k, state.Seal(meta, k, state.Header{Kind: state.KindSchema, Version: 1, Encoding: state.Binary}, []byte{0, 0, 0, 1}))
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if r := state.Verify(t.Context(), path, testMachine, 0); r.Verdict != 0 || r.Schema != state.TargetSchema {
		t.Errorf("state.db after the start: %+v, want usable at schema %d", r, state.TargetSchema)
	}
}

// newestTx is the newest transaction of the state.db in dir, which no Run
// has open.
func newestTx(t *testing.T, dir string) uint64 {
	t.Helper()
	db, err := bolt.Open(filepath.Join(dir, state.DBName), 0o600, &bolt.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var id uint64
	_ = db.View(func(tx *bolt.Tx) error { id = uint64(tx.ID()); return nil })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return id
}

// A start attempt that ends in ErrRetry hands its ledger to the next
// one: once the generation mirror failed, no later attempt commits.
func TestRunKeepsLedgerAcrossAttempts(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	before := newestTx(t, dir)
	// A new boot, whose /run has a directory where the mirror's
	// temporary file goes.
	tn.BootID = otherUID
	run := filepath.Join(dir, "run")
	if err := os.RemoveAll(run); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(run, testRecord+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	var scans atomic.Int32
	dump := tn.Dump
	tn.Dump = func(ctx context.Context, p sockdiag.Proto) (sockdiag.Dump, error) {
		scans.Add(1)
		return dump(ctx, p)
	}
	r = startRunIn(t, tn, dir)
	// Each attempt scans the block's sockets three times.
	for deadline := time.Now().Add(10 * time.Second); scans.Load() < 9; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d socket scans in 10 s, want three start attempts", scans.Load())
		}
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	// The boot's bootNonce, then the first attempt's reconcile.
	if got := newestTx(t, dir) - before; got != 2 {
		t.Errorf("%d commits over %d socket scans, want 2", got, scans.Load())
	}
}

// commitOnPublish is a Plugin whose publication number at commits the
// block Prepared first, as a Prepare that commits after the round read
// state.db would, waiting at most 100 ms for the local lock.
type commitOnPublish struct {
	t      *testing.T
	tn     *testNode
	at     int
	err    error    // the commit's
	taints []string // the block's taint in each publication
}

func (p *commitOnPublish) PublishResources(_ context.Context, r resourceslice.DriverResources) error {
	if len(p.taints) == p.at {
		ctx, cancel := context.WithTimeout(p.t.Context(), 100*time.Millisecond)
		defer cancel()
		p.err = p.tn.commitBlockState(ctx, testBlock, to("Prepared"))
	}
	taint := ""
	if d := r.Pools[p.tn.NodeName].Slices[0].Devices[0]; len(d.Taints) > 0 {
		taint = d.Taints[0].Value
	}
	p.taints = append(p.taints, taint)
	return nil
}

func (p *commitOnPublish) Stop() {}

func to(s string) func(*ledgerTx, state.BlockRecord) (string, error) {
	return func(*ledgerTx, state.BlockRecord) (string, error) { return s, nil }
}

// publisher returns a publication through plugin and a clientset with
// tn's Node.
func publisher(t *testing.T, tn *testNode, plugin publish.Plugin) (*publication, *fake.Clientset) {
	kube := fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: tn.NodeName, UID: "node-1"}})
	return &publication{p: publish.NewPublisher(t.Context(), tn.NodeName, tn.Events,
		func(context.Context, types.UID) (publish.Plugin, error) { return plugin, nil })}, kube
}

// taintsPlugin is a Plugin that keeps the taint of each device as last
// published, "" for none.
type taintsPlugin map[string]string

func (p taintsPlugin) PublishResources(_ context.Context, r resourceslice.DriverResources) error {
	clear(p)
	for _, pool := range r.Pools {
		for _, s := range pool.Slices {
			for _, d := range s.Devices {
				p[d.Name] = ""
				if len(d.Taints) > 0 {
					p[d.Name] = d.Taints[0].Value
				}
			}
		}
	}
	return nil
}

func (p taintsPlugin) Stop() {}

// A commit between the round's read of state.db and its publication to
// the running plugin waits until the publication is handed over, so that
// no publication after a Prepare's commit shows the block without a
// taint.
func TestPublishWaitsForCommit(t *testing.T) {
	tn := newTestNode(t)
	plugin := &commitOnPublish{t: t, tn: tn, at: 1}
	pb, kube := publisher(t, tn, plugin)
	// commit commits the block's state s, then publishes.
	commit := func(s string) {
		t.Helper()
		if err := tn.commitBlockState(t.Context(), testBlock, to(s)); err != nil {
			t.Fatal(err)
		}
		if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
			t.Fatal(err)
		}
	}
	commit("Cooling")
	commit("Available")
	if plugin.err == nil {
		t.Errorf("committed the block Prepared, then published it with taint %q; want the commit to wait", plugin.taints[1])
	}
	commit("Prepared")
	if want := []string{"Cooling", "", "Prepared"}; !slices.Equal(plugin.taints, want) {
		t.Errorf("published taints %q, want %q", plugin.taints, want)
	}
}

// A plugin's first publication runs outside the local lock, and a commit
// during it is published in the same round.
func TestFirstPublicationThenUnderLock(t *testing.T) {
	tn := newTestNode(t)
	plugin := &commitOnPublish{t: t, tn: tn}
	pb, kube := publisher(t, tn, plugin)
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Fatal(err)
	}
	if plugin.err != nil {
		t.Errorf("commit during the first publication: %v; want it outside the local lock", plugin.err)
	}
	if want := []string{"", "Prepared"}; !slices.Equal(plugin.taints, want) {
		t.Errorf("published taints %q in the first round, want %q", plugin.taints, want)
	}
}

// waitingPlugin is a Plugin whose publications wait until synced is closed.
type waitingPlugin struct {
	synced chan struct{}
	fails  int32 // the number of the one that fails, 0 for none
	calls  atomic.Int32
	taints []string // each device's first in each publication, "" for none
}

func (p *waitingPlugin) PublishResources(_ context.Context, r resourceslice.DriverResources) error {
	call := p.calls.Add(1)
	<-p.synced
	if call == p.fails {
		return errors.New("not published")
	}
	for _, pool := range r.Pools {
		for _, s := range pool.Slices {
			for _, d := range s.Devices {
				taint := ""
				if len(d.Taints) > 0 {
					taint = d.Taints[0].Value
				}
				p.taints = append(p.taints, taint)
			}
		}
	}
	return nil
}

func (p *waitingPlugin) Stop() {}

// A round waits TAPI, not longer, for a plugin's first publication, which
// goes on: the rounds after it start no other one.
func TestFirstPublicationWaits(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	// Count first without a bubble: there a second publication would wait for
	// the Publisher's mutex, which stops the clock, and the test would hang.
	plugin := &waitingPlugin{synced: make(chan struct{})}
	pb, kube := publisher(t, tn, plugin)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 2 {
		_ = pb.publish(ended, kube, nil, tn.NodeName)
	}
	close(plugin.synced)
	pb.starts.Wait()
	if calls := plugin.calls.Load(); calls != 1 {
		t.Fatalf("%d publications after two rounds, want 1", calls)
	}
	for name, n := range map[string]*Node{"record": tn.Node, "no record": nil} {
		t.Run(name, func(t *testing.T) {
			// The bubble's clock does not count a wait for the local lock, which
			// all tests share.
			synctest.Test(t, func(t *testing.T) {
				plugin := &waitingPlugin{synced: make(chan struct{})}
				pb, kube := publisher(t, tn, plugin)
				for range 2 {
					start := time.Now()
					err := pb.publish(t.Context(), kube, n, tn.NodeName)
					if d := time.Since(start); d != reconcile.TAPI || !errors.Is(err, reconcile.ErrRetry) {
						t.Errorf("round without the slices = %v after %s, want %v after %s", err, d, reconcile.ErrRetry, reconcile.TAPI)
					}
				}
				close(plugin.synced)
				pb.starts.Wait()
				if err := pb.publish(t.Context(), kube, n, tn.NodeName); err != nil || plugin.calls.Load() != 1 {
					t.Errorf("publish after the first publication = %v, %d publications; want 1", err, plugin.calls.Load())
				}
			})
		})
	}
}

// A round that waits for the first publication of the Node's earlier UID
// leaves the one for the new UID to the next round, outside the local lock.
func TestFirstPublicationOfEarlierUID(t *testing.T) {
	serial(t) // commitOnPublish waits 100 ms for the local lock all tests share
	tn := newTestNode(t)
	earlier, plugin := &waitingPlugin{synced: make(chan struct{})}, &commitOnPublish{t: t, tn: tn}
	pb := &publication{p: publish.NewPublisher(t.Context(), tn.NodeName, tn.Events, func(_ context.Context, uid types.UID) (publish.Plugin, error) {
		if uid == "node-1" {
			return earlier, nil
		}
		return plugin, nil
	})}
	round := func(uid types.UID) error {
		return pb.publish(t.Context(), fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: tn.NodeName, UID: uid}}), tn.Node, tn.NodeName)
	}
	if err := round("node-1"); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("round without the slices = %v, want %v", err, reconcile.ErrRetry)
	}
	time.AfterFunc(reconcile.TAPI/5, func() { close(earlier.synced) })
	err := round("node-2")
	for deadline := time.Now().Add(publishWait); errors.Is(err, reconcile.ErrRetry) && time.Now().Before(deadline); {
		err = round("node-2")
	}
	if err != nil {
		t.Errorf("rounds for the new UID end with %v", err)
	}
	if plugin.err != nil {
		t.Errorf("commit during the publication for the new UID: %v; want it outside the local lock", plugin.err)
	}
}

// A block that moves while the first publication waits, after its round
// gave up, is published with its new state without another round.
func TestFirstPublicationThenUpdate(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	plugin := &waitingPlugin{synced: make(chan struct{})}
	pb, kube := publisher(t, tn, plugin)
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("round without the slices = %v, want %v", err, reconcile.ErrRetry)
	}
	if err := tn.commitBlockState(t.Context(), testBlock, to("Quarantined")); err != nil {
		t.Fatal(err)
	}
	close(plugin.synced)
	pb.starts.Wait()
	if want := []string{"", "Quarantined"}; !slices.Equal(plugin.taints, want) {
		t.Errorf("published taints %q, want %q", plugin.taints, want)
	}
}

// When the publication of the new state fails, that is logged at once, and
// the next round publishes it.
func TestFirstPublicationThenUpdateFails(t *testing.T) {
	logged := captureLog(t)
	tn := newTestNode(t)
	plugin := &waitingPlugin{synced: make(chan struct{}), fails: 2}
	pb, kube := publisher(t, tn, plugin)
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("round without the slices = %v, want %v", err, reconcile.ErrRetry)
	}
	if err := tn.commitBlockState(t.Context(), testBlock, to("Quarantined")); err != nil {
		t.Fatal(err)
	}
	close(plugin.synced)
	pb.starts.Wait()
	if !strings.Contains(logged.String(), `err="not published"`) {
		t.Errorf("log %q, want the second publication's error", logged)
	}
	err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName)
	if want := []string{"", "Quarantined"}; err != nil || !slices.Equal(plugin.taints, want) {
		t.Errorf("next round = %v, published taints %q, want %q", err, plugin.taints, want)
	}
	kube = fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: tn.NodeName, UID: "node-2"}})
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil || strings.Contains(logged.String(), "first publication failed") {
		t.Errorf("round for a new UID = %v, log %q; want no failed first publication", err, logged)
	}
}

// failingPlugin is a Plugin whose first publication fails.
type failingPlugin struct{ calls int }

func (p *failingPlugin) PublishResources(context.Context, resourceslice.DriverResources) error {
	p.calls++
	if p.calls == 1 {
		return errors.New("not published")
	}
	return nil
}

func (p *failingPlugin) Stop() {}

// The round after a first publication that failed tries it again.
func TestFirstPublicationFails(t *testing.T) {
	tn := newTestNode(t)
	plugin := &failingPlugin{}
	pb, kube := publisher(t, tn, plugin)
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err == nil {
		t.Error("publish = nil, want the plugin's error")
	}
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil || plugin.calls != 2 {
		t.Errorf("publish after it = %v, %d publications; want 2", err, plugin.calls)
	}
}

// A first publication that fails after its round gave up is logged by the
// round that tries it again.
func TestFirstPublicationFailsLate(t *testing.T) {
	logged := captureLog(t)
	tn := newTestNode(t)
	plugin := &waitingPlugin{synced: make(chan struct{}), fails: 1}
	pb, kube := publisher(t, tn, plugin)
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("round without the slices = %v, want %v", err, reconcile.ErrRetry)
	}
	close(plugin.synced)
	pb.starts.Wait()
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil || plugin.calls.Load() != 2 {
		t.Errorf("publish after it = %v, %d publications; want 2", err, plugin.calls.Load())
	}
	if !strings.Contains(logged.String(), `err="not published"`) {
		t.Errorf("log %q, want the first publication's error", logged)
	}
}

// While the API server does not answer the list of ResourceSlices that the
// first publication waits for, the rounds go on, and a record that comes
// then ends Run on row 2.
func TestRunFirstPublicationWaits(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	dir := ranBefore(t, tn)
	r := startRunIn(t, tn, dir, func(cfg *Config) { cfg.Kube.(*publishtest.HungClient).HangSlices.Store(true) })
	for deadline := time.Now().Add(publishWait); ; time.Sleep(20 * time.Millisecond) {
		// The plugin that publishes first makes its socket there.
		if ents, _ := os.ReadDir(r.registrar); len(ents) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no plugin started")
		}
	}
	r.endsOnRow2(t)
}

// ranBefore runs tn with a record of incarnation 3, then deletes the record,
// and returns the state directory.
func ranBefore(t *testing.T, tn *testNode) string {
	t.Helper()
	tn.api.eo = testEO()
	tn.api.eo.Spec.Owners[0].Incarnation = 3
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.api.eo = v1alpha1.EndpointOwnership{}
	return dir
}

// endsOnRow2 checks that r, after ranBefore, ends on row 2 once there is a
// record of another machine.
func (r *testRun) endsOnRow2(t *testing.T) {
	t.Helper()
	eo := testEO()
	eo.Spec.Owners[0] = v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-a", Incarnation: 1}
	r.api.mu.Lock()
	r.api.eo = eo
	r.api.put(eo.Status)
	r.api.mu.Unlock()
	if row, ok := errors.AsType[*RowError](r.ended(t)); !ok || row.Row != 2 {
		t.Errorf("Run ended with %v, want row 2", row)
	}
}

// eventLog calls on with each line, then writes the line.
type eventLog struct {
	io.Writer
	on func(line string)
}

func (l eventLog) Write(b []byte) (int, error) {
	l.on(string(b))
	return l.Writer.Write(b)
}

// A Run that ends while its first publication starts the plugin waits for
// that, and stops the plugin before it gives up the lock.
func TestRunEndsDuringFirstPublication(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = v1alpha1.EndpointOwnership{}
	registering, resume := make(chan struct{}), make(chan struct{})
	tn.Events = events.New(eventLog{&tn.log, func(l string) {
		if strings.Contains(l, `"kind":"register"`) {
			close(registering)
			<-resume
		}
	}}, testUID, 0, func() (int64, int64) { return 0, 0 })
	r := startRunIn(t, tn, t.TempDir())
	select {
	case <-registering:
	case <-time.After(publishWait):
		t.Fatal("no register event")
	}
	go func() { _ = r.stop() }()
	// Run waits for the publication after it closed /readyz.
	for deadline := time.Now().Add(publishWait); readyz(r.readyz) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("/readyz still answers")
			break
		}
	}
	// A Run that does not wait is past the plugin by then.
	time.Sleep(200 * time.Millisecond)
	close(resume)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for l := range strings.Lines(tn.log.String()) {
		_, kind, _ := strings.Cut(l, `"kind":"`)
		kind, _, _ = strings.Cut(kind, `"`)
		kinds = append(kinds, kind)
	}
	want := []string{"register", "register-result", "publish-resources", "unregistered", "unlock", "stop"}
	if i := slices.Index(kinds, "register"); !slices.Equal(kinds[i:], want) {
		t.Errorf("events %q, want them to end with %q", kinds, want)
	}
}

// A Run that ends by itself does so also while the watch of the slices
// waits for a first publication for the Node's new UID that has no answer.
func TestRunEndsWhileWatchWaits(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	dir := ranBefore(t, tn)
	again := make(chan struct{})
	published := 0
	tn.Events = events.New(eventLog{&tn.log, func(l string) {
		if strings.Contains(l, `"kind":"publish-resources"`) {
			if published++; published == 2 {
				close(again)
			}
		}
	}}, testUID, 0, func() (int64, int64) { return 0, 0 })
	r := startRunIn(t, tn, dir)
	r.waitReadyz(t, http.StatusOK, publishWait)
	// The watch comes to wait while the earlier plugin stops.
	r.kube.SlowStops.Store(true)
	r.kube.HangSlices.Store(true)
	nd := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: tn.NodeName, UID: "5a2d"}}
	if _, err := r.kube.Clientset.CoreV1().Nodes().Update(t.Context(), nd, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-again:
	case <-time.After(publishWait):
		t.Fatal("no publication for the new UID")
	}
	r.endsOnRow2(t)
}

// devicesPlugin is a Plugin that keeps the devices of each publication,
// comma-separated.
type devicesPlugin struct{ published []string }

func (p *devicesPlugin) PublishResources(_ context.Context, r resourceslice.DriverResources) error {
	var names []string
	for _, pool := range r.Pools {
		for _, s := range pool.Slices {
			for _, d := range s.Devices {
				names = append(names, d.Name)
			}
		}
	}
	p.published = append(p.published, strings.Join(names, ","))
	return nil
}

func (p *devicesPlugin) Stop() {}

// A block whose localIP is on no interface is left out of the
// publication with a LocalIPAbsent Event, and published in the first
// round after its localIP appears.
func TestPublishLocalIPAbsent(t *testing.T) {
	tn := newTestNode(t)
	addr := netip.MustParseAddr("10.77.0.12")
	tn.Addresses = func() ([]netip.Addr, error) { return []netip.Addr{addr}, nil }
	plugin := &devicesPlugin{}
	pb, kube := publisher(t, tn, plugin)
	for _, a := range []string{"10.77.0.12", "10.77.0.12", "10.77.0.11"} {
		addr = netip.MustParseAddr(a)
		if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"", testBlock}; !slices.Equal(plugin.published, want) {
		t.Errorf("published devices %q, want %q", plugin.published, want)
	}
	if got := tn.nodeEvents(t, "LocalIPAbsent"); len(got) != 1 || !strings.Contains(got[0], testBlock) {
		t.Errorf("LocalIPAbsent Events %q, want one naming %s", got, testBlock)
	}
}

// A failed read of the host's addresses publishes every block before the
// first read, and keeps the last addresses read after it.
func TestPublishAddressesUnread(t *testing.T) {
	tn := newTestNode(t)
	var addrs []netip.Addr
	var err error
	tn.Addresses = func() ([]netip.Addr, error) { return addrs, err }
	plugin := &devicesPlugin{}
	pb, kube := publisher(t, tn, plugin)
	// "" is a failed read.
	for _, a := range []string{"", "10.77.0.12", ""} {
		addrs, err = nil, errors.New("netlink: no answer")
		if a != "" {
			addrs, err = []netip.Addr{netip.MustParseAddr(a)}, nil
		}
		if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
			t.Fatalf("publish with addresses %q: %v", a, err)
		}
	}
	if want := []string{testBlock, ""}; !slices.Equal(plugin.published, want) {
		t.Errorf("published devices %q, want %q", plugin.published, want)
	}
}

// startPlugin is a Plugin that runs during, if set, in a publication.
type startPlugin struct{ during func() }

func (p *startPlugin) PublishResources(context.Context, resourceslice.DriverResources) error {
	if p.during != nil {
		p.during()
	}
	return nil
}

func (p *startPlugin) Stop() {}

// While the plugin for a new Node UID starts, Prepare's publication fails
// at once instead of waiting for the start or publishing for the old UID.
func TestPreparedDuringPluginStart(t *testing.T) {
	tn := newTestNode(t)
	plugin := &startPlugin{}
	pb, kube := publisher(t, tn, plugin)
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().Nodes().Update(t.Context(), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: tn.NodeName, UID: "node-2"}}, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	var err error
	plugin.during = func() {
		plugin.during = nil
		err = pb.prepared(t.Context(), tn.Node, testBlock)
	}
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Fatal(err)
	}
	if want := "no plugin publishes the blocks"; err == nil || err.Error() != want {
		t.Errorf("Prepare's publication during the start: %v, want %s", err, want)
	}
}

// Prepare's publication fails at once with the cause when the plugin
// does not take the block's taint.
func TestPreparedPublicationFails(t *testing.T) {
	tn := newTestNode(t)
	plugin := &waitingPlugin{synced: make(chan struct{}), fails: 2}
	close(plugin.synced)
	pb, kube := publisher(t, tn, plugin)
	if err := pb.publish(t.Context(), kube, tn.Node, tn.NodeName); err != nil {
		t.Fatal(err)
	}
	if err := tn.commitBlockState(t.Context(), testBlock, to("Prepared")); err != nil {
		t.Fatal(err)
	}
	if err := pb.prepared(t.Context(), tn.Node, testBlock); err == nil || !strings.Contains(err.Error(), "not published") {
		t.Errorf("Prepare's publication = %v, want the plugin's error", err)
	}
}

// A Prepare that succeeds has its block tainted in the API: the relay
// may start once Prepare returns, and after a force delete frees the
// allocation only the taint keeps the scheduler off the block. No
// periodic round runs after the first.
func TestPrepareSucceedsOnlyTainted(t *testing.T) {
	setVar(t, &period, time.Hour)
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	if d := r.devices(t, 1); len(d[0].Taints) != 0 {
		t.Fatalf("block published with taints %v before Prepare", d[0].Taints)
	}
	if _, err := tn.prepare(t); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if d := r.devices(t, 1); len(d[0].Taints) == 0 {
		t.Errorf("Prepare succeeded while the API shows block %s without a taint", d[0].Name)
	}
}

// A Prepare whose taint does not reach the API, as slice writes fail
// after the grant's CAS, asks the kubelet to retry and keeps the block
// Prepared and held; a retry succeeds once the slice is written.
func TestPrepareRetriesUntilTainted(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	var refuse atomic.Bool
	// A fake clientset's reactors must not change while it is in use.
	r := startRunIn(t, tn, t.TempDir(), func(cfg *Config) {
		cfg.Kube.(*publishtest.HungClient).PrependReactor("*", "resourceslices", func(a k8stesting.Action) (bool, runtime.Object, error) {
			write := a.GetVerb() != "list" && a.GetVerb() != "watch" && a.GetVerb() != "get"
			return write && refuse.Load(), nil, errors.New("connection refused")
		})
	})
	r.devices(t, 1)
	refuse.Store(true)
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("Prepare with slice writes refused: %v, want %v", err, reconcile.ErrRetry)
	}
	if b := tn.block(t); b.State != "Prepared" || b.ClaimUID != testUID {
		t.Errorf("block %s held by %q after the refused Prepare, want Prepared held by %s", b.State, b.ClaimUID, testUID)
	}
	refuse.Store(false)
	for deadline := time.Now().Add(10 * time.Second); ; {
		_, err := tn.prepare(t)
		if err == nil {
			break
		}
		if !errors.Is(err, reconcile.ErrRetry) || time.Now().After(deadline) {
			t.Fatalf("Prepare again with slice writes allowed: %v", err)
		}
	}
	if d := r.devices(t, 1); len(d[0].Taints) == 0 {
		t.Errorf("Prepare succeeded while the API shows block %s without a taint", d[0].Name)
	}
}

// A held block whose localIP left the host is no longer published, so a
// replay of its claim asks the kubelet to retry and keeps it held.
func TestPrepareRetriesUnpublished(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	var gone atomic.Bool
	tn.Addresses = func() ([]netip.Addr, error) {
		if gone.Load() {
			return []netip.Addr{netip.MustParseAddr("10.77.0.12")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("10.77.0.11")}, nil
	}
	r := startRun(t, tn)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	gone.Store(true)
	r.devices(t, 0)
	_, err := tn.prepare(t)
	if want := "block " + testBlock + " is not published"; !errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), want) {
		t.Fatalf("Prepare again with the localIP gone: %v, want %v with %q", err, reconcile.ErrRetry, want)
	}
	if b := tn.block(t); b.State != "Prepared" || b.ClaimUID != testUID {
		t.Errorf("block %s held by %q after the refused replay, want Prepared held by %s", b.State, b.ClaimUID, testUID)
	}
}

// A node that does not get the lock never binds /readyz.
func TestRunListensAfterLock(t *testing.T) {
	tn := newTestNode(t)
	dir := t.TempDir()
	held, err := state.AcquireLock(testSocket(t), filepath.Join(dir, filepath.Base(state.LockPath)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	r := startRunNow(t, tn, dir)
	select {
	case err := <-r.done:
		r.done <- nil
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("Run = %v, want the held socket", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end without the lock")
	}
	if n := r.listens.Load(); n != 0 {
		t.Errorf("Listen called %d times without the lock", n)
	}
}

// When Run ends it releases the lock last: the kubelet's sockets, a
// claim's socket, /readyz and state.db are closed by then, so the next
// node finds them free.
func TestRunReleasesLockLast(t *testing.T) {
	releasesLockLast(t, func(r *testRun) error { return r.stop() })
}

func releasesLockLast(t *testing.T, end func(*testRun) error, opts ...func(*Config)) {
	t.Helper()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	// The claim's socket answers while its listener is open.
	claimServes := func() bool {
		d, err := os.Open(filepath.Join(tn.Claims, testUID))
		if err != nil {
			return false
		}
		defer func() { _ = d.Close() }()
		c, err := net.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), files.SocketName))
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}
	var free []string
	var r *testRun
	setVar(t, &closeLock, func(l *state.Lock) error {
		db, err := bolt.Open(filepath.Join(dir, state.DBName), 0o600, &bolt.Options{Timeout: 10 * time.Millisecond, ReadOnly: true})
		if err != nil {
			free = append(free, "state.db: "+err.Error())
		} else {
			_ = db.Close()
		}
		if u, err := url.Parse(r.readyz); err != nil {
			free = append(free, err.Error())
		} else if c, err := net.Dial("tcp", u.Host); err == nil {
			_ = c.Close()
			free = append(free, "/readyz still listens")
		}
		if n := sockets(t, r.pluginDir) + sockets(t, r.registrar); n > 0 {
			free = append(free, fmt.Sprintf("%d kubelet sockets still there", n))
		}
		if claimServes() {
			free = append(free, "the claim's socket still answers")
		}
		if other, err := state.AcquireLock(testSocket(t), filepath.Join(dir, filepath.Base(state.LockPath))); err == nil {
			_ = other.Close()
			free = append(free, "the lock was released before")
		}
		return l.Close()
	})
	r = startRunIn(t, tn, dir, opts...)
	r.devices(t, 1)
	if n := sockets(t, r.pluginDir) + sockets(t, r.registrar); n != 2 {
		t.Fatalf("%d kubelet sockets while Run serves, want 2", n)
	}
	if _, err := tn.prepare(t); err != nil || !claimServes() {
		t.Fatalf("Prepare: %v; the claim's socket answers %t, want true", err, claimServes())
	}
	if err := end(r); err != nil {
		t.Fatal(err)
	}
	if len(free) > 0 {
		t.Errorf("at the release of the lock: %s", strings.Join(free, "; "))
	}
	log := tn.log.String()
	if i, j := strings.Index(log, `"kind":"unregistered"`), strings.Index(log, `"kind":"unlock"`); i < 0 || j < i {
		t.Errorf("events %q, want unregistered before unlock", log)
	}
}

// A start that fails after it bound /readyz, before it serves it, also
// closes it before the lock goes.
func TestRunFailsWithReadyzClosed(t *testing.T) {
	tn := newTestNode(t)
	dir := t.TempDir()
	// Run cannot make its claims directory over a file.
	if err := os.WriteFile(filepath.Join(dir, "claims"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// closeLock gets r once startRunIn has returned it.
	runs := make(chan *testRun, 1)
	listens := false
	setVar(t, &closeLock, func(l *state.Lock) error {
		u, err := url.Parse((<-runs).readyz)
		if err != nil {
			t.Error(err)
		} else if c, err := net.Dial("tcp", u.Host); err == nil {
			_ = c.Close()
			listens = true
		}
		return l.Close()
	})
	r := startRunIn(t, tn, dir)
	runs <- r
	select {
	case err := <-r.done:
		r.done <- nil
		if err == nil || !strings.Contains(err.Error(), "is not a directory") {
			t.Errorf("Run = %v, want the claims directory refused", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end without its claims directory")
	}
	if listens {
		t.Errorf("/readyz %s still listens at the release of the lock", r.readyz)
	}
}

// sockets counts the sockets in dir.
func sockets(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Error(err)
	}
	n := 0
	for _, e := range entries {
		if e.Type()&fs.ModeSocket != 0 {
			n++
		}
	}
	return n
}

// The self check runs before the lock is taken, so a node that fails it
// says so even while another node holds the lock.
func TestRunSelfCheckBeforeLock(t *testing.T) {
	tn := newTestNode(t)
	tn.SelfCheck = func(context.Context) hostcheck.Report {
		return hostcheck.Report{Checks: []hostcheck.Check{{Name: "peer-pidfd", Detail: "not supported"}}}
	}
	dir := t.TempDir()
	held, err := state.AcquireLock(testSocket(t), filepath.Join(dir, filepath.Base(state.LockPath)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	r := startRunNow(t, tn, dir)
	select {
	case err := <-r.done:
		r.done <- nil
		if err == nil || !strings.Contains(err.Error(), "peer-pidfd: not supported") {
			t.Errorf("Run = %v, want the failed check", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run with a failed self check did not end")
	}
}

// The reason of /readyz in a build without a publisher: none from a
// concluded round until ctx ends.
func TestNotStarted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var concluded atomic.Bool
	if got := notStarted(ctx, &concluded); got != "no round concluded yet" {
		t.Errorf("before a round concluded: %q", got)
	}
	concluded.Store(true)
	if got := notStarted(ctx, &concluded); got != "" {
		t.Errorf("after a round concluded: %q, want none", got)
	}
	cancel()
	if got := notStarted(ctx, &concluded); got != "node stopped" {
		t.Errorf("after ctx ended: %q", got)
	}
}
