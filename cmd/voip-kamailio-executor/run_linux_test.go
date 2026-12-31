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
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/metrics"
)

// endedWatch's watch ends at once.
type endedWatch struct{}

func (endedWatch) Watch(context.Context) (<-chan controller.Ownership, error) {
	c := make(chan controller.Ownership)
	close(c)
	return c, nil
}

func (endedWatch) Answer(context.Context, string, string, controller.Witness) error { return nil }

func (endedWatch) Warn(context.Context, string, string) error { return nil }

// The executor takes its lock in --dir and runs until the watch ends; its
// ctl calls go to the socket at --ctl and mark --ready. It has the UA list
// of --ua-list.
func TestRunExecutor(t *testing.T) {
	old, oldOpen := newClient, openExecutor
	t.Cleanup(func() { newClient, openExecutor = old, oldOpen })
	var ctl executor.Ctl
	var e *executor.Executor
	openExecutor = func(dir string, c executor.Ctl, db executor.Database, k executor.Kube) (_ *executor.Executor, err error) {
		ctl = c
		e, err = oldOpen(dir, c, db, k)
		return e, err
	}
	var kubeconfig string
	newClient = func(k string, _ *slog.Logger) (*clients, error) {
		kubeconfig = k
		return &clients{watch: endedWatch{}}, nil
	}
	dir, ready := t.TempDir(), filepath.Join(t.TempDir(), "ready")
	var stderr bytes.Buffer
	rc := run(t.Context(), []string{"--control-term=kamailio-0", "--ctl=" + filepath.Join(dir, "ctl"), "--database=postgres://kamailio@127.0.0.1/kamailio",
		"--dir=" + dir, "--kubeconfig=kc", "--ready=" + ready, "--ua-list=ua.list"}, &stderr)
	if rc != 1 || !strings.Contains(stderr.String(), "watch of EndpointOwnerships ended") || kubeconfig != "kc" {
		t.Errorf("exit %d, kubeconfig %q, stderr %q; want 1 once the watch ended", rc, kubeconfig, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "lock")); err != nil {
		t.Errorf("no lock in --dir: %v", err)
	}
	if e == nil || e.UAList != "ua.list" {
		t.Errorf("executor %+v, want the UA list ua.list", e)
	}
	m, ok := ctl.(markedCtl)
	if s, sok := m.Ctl.(*binrpc.Socket); !ok || !sok || s.Path != filepath.Join(dir, "ctl") || m.ready != ready {
		t.Errorf("executor's ctl %T marks %q over %+v; want the socket %s marked at %s", ctl, m.ready, m.Ctl, filepath.Join(dir, "ctl"), ready)
	}
}

// scrapeWatch's watch scrapes url and then ends.
type scrapeWatch struct {
	endedWatch
	url     string
	scraped *string
}

func (s scrapeWatch) Watch(ctx context.Context) (<-chan controller.Ownership, error) {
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
	*s.scraped = string(b)
	if err != nil {
		return nil, err
	}
	return s.endedWatch.Watch(ctx)
}

// With --metrics-address the executor serves its metrics there until run
// returns.
func TestRunServesMetrics(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()
	old := newClient
	t.Cleanup(func() { newClient = old })
	var scraped string
	newClient = func(string, *slog.Logger) (*clients, error) {
		return &clients{watch: scrapeWatch{url: "http://" + addr + "/metrics", scraped: &scraped}}, nil
	}
	dir := t.TempDir()
	var stderr bytes.Buffer
	rc := run(t.Context(), []string{"--control-term=kamailio-0", "--ctl=" + filepath.Join(dir, "ctl"), "--database=d", "--dir=" + dir,
		"--metrics-address=" + addr}, &stderr)
	if rc != 1 || !strings.Contains(scraped, "\ngo_goroutines ") || !strings.Contains(scraped, "\ndra_voip_executor_clock_offset_seconds ") {
		t.Errorf("exit %d, stderr %q, scraped %d bytes; want 1, the Go metrics and the executor's", rc, &stderr, len(scraped))
	}
	if conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr); err == nil {
		_ = conn.Close()
		t.Errorf("metrics listener %s still open after run returned", addr)
	}
}

// openWatch's watch ends with its context.
type openWatch struct{ endedWatch }

func (openWatch) Watch(context.Context) (<-chan controller.Ownership, error) {
	return make(chan controller.Ownership), nil
}

// A stop by SIGTERM, which cancels the context, is no failure.
func TestRunCanceled(t *testing.T) {
	old := newClient
	t.Cleanup(func() { newClient = old })
	newClient = func(string, *slog.Logger) (*clients, error) { return &clients{watch: openWatch{}}, nil }
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stderr bytes.Buffer
	if rc := run(ctx, []string{"--control-term=kamailio-0", "--ctl=" + filepath.Join(dir, "ctl"), "--database=d", "--dir=" + dir}, &stderr); rc != 0 {
		t.Errorf("run with its context canceled = %d, stderr %q; want 0", rc, stderr.String())
	}
}

// The executor's Warn records a Warning Event about its Pod, and Note a
// Normal one. The fake clientset does not fill in generateName, so each
// Event gets a clientset of its own.
func TestExecutorKube(t *testing.T) {
	pod := corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: "kamailio", Name: "kamailio-0"}
	for typ, create := range map[string]func(executor.Kube) error{
		corev1.EventTypeWarning: func(k executor.Kube) error { return k.Warn(t.Context(), "SetMembers", "m") },
		corev1.EventTypeNormal:  func(k executor.Kube) error { return k.Note(t.Context(), "Opened", "m") },
	} {
		kc := fake.NewClientset()
		k := executorKube(config{controlTerm: "kamailio-0"}, &clients{events: kc.CoreV1(), pod: pod})
		if err := create(k); err != nil {
			t.Fatal(err)
		}
		l, err := kc.CoreV1().Events("kamailio").List(t.Context(), metav1.ListOptions{})
		if err != nil || len(l.Items) != 1 {
			t.Fatalf("%s: events %+v, %v; want one", typ, l, err)
		}
		if ev := l.Items[0]; ev.Type != typ || ev.InvolvedObject != pod || k.Term != "kamailio-0" {
			t.Errorf("event %+v of term %q; want a %s Event about kamailio-0", ev, k.Term, typ)
		}
	}
}

// kubeconfig writes a kubeconfig of server without credentials and
// returns its path.
func kubeconfig(t *testing.T, server string) string {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "kubeconfig")
	kc := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: '" + server + "'}}]\n" +
		"contexts: [{name: c, context: {cluster: c, user: u}}]\ncurrent-context: c\nusers: [{name: u, user: {}}]\n"
	if err := os.WriteFile(cfg, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// Without its Pod's namespace and name the executor does not start, and
// says so of its own Pod.
func TestNewClientNeedsPod(t *testing.T) {
	for _, missing := range []string{"POD_NAMESPACE", "POD_NAME"} {
		t.Setenv("POD_NAMESPACE", "kamailio")
		t.Setenv("POD_NAME", "kamailio-0")
		t.Setenv(missing, "")
		if _, err := newClient(kubeconfig(t, "https://127.0.0.1:1"), slog.Default()); err == nil || !strings.Contains(err.Error(), "the executor's Pod") {
			t.Errorf("newClient without %s: %v; want an error that names the executor's Pod", missing, err)
		}
	}
}

// The executor's Events are about the Pod that POD_NAMESPACE and POD_NAME
// name.
func TestNewClientPod(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "kamailio")
	t.Setenv("POD_NAME", "kamailio-0")
	cl, err := newClient(kubeconfig(t, "https://127.0.0.1:1"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if want := (corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: "kamailio", Name: "kamailio-0"}); cl.pod != want {
		t.Errorf("newClient's Pod %+v, want %+v", cl.pod, want)
	}
}

// A reopen after a Kamailio restart reads and acknowledges every set; 40
// requests must not wait for client-go's default limit of 5 a second,
// under which they take about 6 s.
func TestNewClientBurst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"dra.voip/v1alpha1","kind":"SetAuthority","metadata":{"name":"set-1"}}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("POD_NAMESPACE", "kamailio")
	t.Setenv("POD_NAME", "kamailio-0")
	cl, err := newClient(kubeconfig(t, srv.URL), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for range 40 {
		if _, err := cl.sets.Get(t.Context(), "set-1"); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("40 SetAuthority Gets took %v, want under 3s", d)
	}
}

// The executor exports how far its clock is from the API server's Date,
// and warns when its clock is 2 s or 10 s behind, not when it is 1 s behind.
func TestNewClientWatchesClock(t *testing.T) {
	// The Date is as many seconds ahead as the name of the object read.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ahead, _ := strconv.Atoi(path.Base(r.URL.Path))
		w.Header().Set("Date", time.Now().Add(time.Duration(ahead)*time.Second).UTC().Format(http.TimeFormat))
		http.NotFound(w, nil)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("POD_NAMESPACE", "kamailio")
	t.Setenv("POD_NAME", "kamailio-0")
	var log bytes.Buffer
	cl, err := newClient(kubeconfig(t, srv.URL), slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	const warning = "differs from the API server"
	// Whole-second Dates make 1 s behind read as -2 s now and then.
	_, _ = cl.sets.Get(t.Context(), "1")
	if got := testutil.ToFloat64(metrics.ExecutorClockOffsetSeconds); got > -2 && strings.Contains(log.String(), warning) {
		t.Errorf("clock offset %v s: warning in %q, want none within the margin", got, log.String())
	}
	_, _ = cl.sets.Get(t.Context(), "10")
	if got := testutil.ToFloat64(metrics.ExecutorClockOffsetSeconds); got < -11 || got > -9 {
		t.Errorf("clock offset %v s, want about -10", got)
	}
	const name = "dra_voip_executor_clock_offset_seconds"
	if n, err := testutil.GatherAndCount(metrics.NewRegistry(metrics.Executor()...), name); n != 1 || err != nil {
		t.Errorf("%s served %d times, %v; want once", name, n, err)
	}
	if n := strings.Count(log.String(), warning); n != 1 {
		t.Errorf("%d warnings in %q, want one", n, log.String())
	}
	// A fresh client warns at 2 s behind, which reads as -1 s now and then.
	log.Reset()
	if cl, err = newClient(kubeconfig(t, srv.URL), slog.New(slog.NewTextHandler(&log, nil))); err != nil {
		t.Fatal(err)
	}
	_, _ = cl.sets.Get(t.Context(), "2")
	if got := testutil.ToFloat64(metrics.ExecutorClockOffsetSeconds); got < -1 && strings.Count(log.String(), warning) != 1 {
		t.Errorf("clock offset %v s: %q, want one warning past the margin", got, log.String())
	}
}

// ctlFunc is a Ctl that answers with f.
type ctlFunc func(method string) error

func (f ctlFunc) Call(_ context.Context, method string, _ ...any) ([]binrpc.Value, error) {
	return nil, f(method)
}

// The mark is written after a call that succeeds, and only then.
func TestMarkedCtl(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	m := markedCtl{Ctl: ctlFunc(func(method string) error {
		if method == "fails" {
			return &binrpc.Fault{Code: 500, Message: "no"}
		}
		return nil
	}), ready: ready}
	if _, err := m.Call(t.Context(), "fails"); err == nil {
		t.Fatal("a failed call returned no error")
	}
	if _, err := os.Stat(ready); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after a failed call: %v, want no mark", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.WriteFile(ready, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(ready, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Call(t.Context(), "core.uptime"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(ready); err != nil || !fi.ModTime().After(old.Add(time.Minute)) {
		t.Errorf("after a call that succeeded: %v, %v; want a mark written now", fi, err)
	}
}

// The executor marks its ctl calls only when --ready names a file.
func TestNewCtl(t *testing.T) {
	plain := newCtl(config{ctl: "/run/kamailio/kamailio_ctl"})
	if _, ok := plain.(*binrpc.Socket); !ok {
		t.Errorf("newCtl without ready = %+v, want the socket itself", plain)
	}
	c := newCtl(config{ctl: "/run/kamailio/kamailio_ctl", ready: "/run/ready"})
	m, ok := c.(markedCtl)
	if s, sok := m.Ctl.(*binrpc.Socket); !ok || !sok || s.Path != "/run/kamailio/kamailio_ctl" || m.ready != "/run/ready" {
		t.Errorf("newCtl with ready = %+v, want the socket marked at /run/ready", c)
	}
}

// The probe passes only while the record has Kamailio open: not after a
// new incarnation, a lost record or a term behind, and not without one.
func TestProbe(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    *executor.Record
		want int
	}{
		{name: "open", r: &executor.Record{Term: 2, Incarnation: "A"}, want: 0},
		{name: "waits for a fence", r: &executor.Record{Term: 1, Incarnation: "A", Closed: true, FenceAbove: 1}, want: 1},
		{name: "lost", r: &executor.Record{Lost: true, LostTerm: 2}, want: 1},
		{name: "term behind", r: &executor.Record{Term: 2, Incarnation: "A", TermBehind: true, BehindTerm: 1}, want: 1},
		{name: "no record", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.r != nil {
				b, err := json.Marshal(tc.r)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			if got := run(t.Context(), []string{"--probe", "--dir=" + dir}, &stderr); got != tc.want {
				t.Errorf("run(--probe) = %d, stderr %q; want %d", got, stderr.String(), tc.want)
			}
		})
	}
}
