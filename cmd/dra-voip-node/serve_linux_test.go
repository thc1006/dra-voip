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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/internal/state/statetest"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// TestMain serves `state`, as run does: the node verifies state.db in a
// child process of this binary.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "state" {
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// restoreHost puts back newHost and terminationLog when the test ends.
func restoreHost(t *testing.T) {
	host, log := newHost, terminationLog
	t.Cleanup(func() { newHost, terminationLog = host, log })
}

// Only a yield starts the program anew, and not once it has to stop.
func TestAgain(t *testing.T) {
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	failed := errors.New("failed")
	for _, c := range []struct {
		name      string
		ctx       context.Context
		err, want error
		execs     int
	}{
		{"yielded", t.Context(), node.ErrYielded, nil, 1},
		{"yielded while stopping", stopped, node.ErrYielded, nil, 0},
		{"failed", t.Context(), failed, failed, 0},
		{"stopped", stopped, nil, nil, 0},
	} {
		execs := 0
		err := again(c.ctx, c.err, func(path string, args, env []string) error {
			if execs++; path != "/proc/self/exe" || !slices.Equal(args, os.Args) || len(env) != len(os.Environ()) {
				t.Errorf("%s: exec of %s %q with %d variables", c.name, path, args, len(env))
			}
			return nil
		})
		if !errors.Is(err, c.want) || execs != c.execs {
			t.Errorf("%s: again = %v after %d execs; want %v after %d", c.name, err, execs, c.want, c.execs)
		}
	}
}

// passed is a self check that finds nothing wrong.
func passed(context.Context) hostcheck.Report { return hostcheck.Report{} }

// unbound is a Listen for a start that is refused before it holds the
// lock, and so never binds /readyz.
func unbound(t *testing.T) func() (net.Listener, error) {
	return func() (net.Listener, error) {
		t.Error("a refused start bound /readyz")
		return nil, errors.New("not bound")
	}
}

// A node that cannot start says why in the termination log and in the
// stop event that ends its record.
func TestRefusalInTerminationLog(t *testing.T) {
	restoreHost(t)
	// A state directory that others may read, on any file system.
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	terminationLog = filepath.Join(t.TempDir(), "termination-log")
	newHost = func(_ options, n *node.Node) (node.Config, error) {
		n.Boottime, n.SelfCheck = func() int64 { return 1 }, passed
		return node.Config{StateDir: dir, Socket: fmt.Sprintf("@dra-voip-node-test-%d-%s", os.Getpid(), t.Name()),
			MachineUUID: "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22", Kube: fake.NewClientset(), Listen: unbound(t)}, nil
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"--node-name=worker-a", "--witness-source=none", "--managed-namespaces=voip-demo"}, &stdout, &stderr)
	msg, err := os.ReadFile(terminationLog)
	if code != 1 || err != nil || !strings.Contains(string(msg), dir+" is drwxr-xr-x") {
		t.Errorf("run = %d, termination log %q, %v; want 1 and the reason", code, msg, err)
	}
	start, err := proc.ReadStartTicks(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ls := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	var e events.Event
	var d struct{ Error string }
	err = json.Unmarshal([]byte(strings.TrimPrefix(ls[len(ls)-1], events.Prefix)), &e)
	if err == nil {
		err = json.Unmarshal(e.Data, &d)
	}
	if err != nil || e.Kind != "stop" || d.Error != string(msg) || e.Start != start {
		t.Errorf("last event %+v, %v; want a stop with the error %q and start time %d", e, err, msg, start)
	}
}

// A start that refuses state.db ends with its verdict's exit status and
// writes the refusal, with its way out, to the termination log.
func TestRefusalExitStatus(t *testing.T) {
	restoreHost(t)
	const machine = "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22"
	for _, c := range []struct {
		name  string
		state func(dir, runDir string) error
		want  state.Verdict
	}{
		{"foreign", func(dir, _ string) error { return state.CreateDB(dir, "0b8e1c55-6f8e-4a53-9a0d-1f2e3d4c5b6a") }, state.Foreign},
		{"unreadable", func(dir, _ string) error {
			// A page size this binary does not read.
			db, err := bolt.Open(filepath.Join(dir, state.DBName), 0o600, &bolt.Options{PageSize: 16384})
			if err != nil {
				return err
			}
			return db.Close()
		}, state.Unreadable},
		{"incomplete", func(dir, runDir string) error {
			// A commit-error marker the start cannot read.
			return errors.Join(state.CreateDB(dir, machine), os.WriteFile(filepath.Join(runDir, "commit-error"), []byte("v1 x\n"), 0o600))
		}, state.Incomplete},
	} {
		dir, runDir := filepath.Join(statetest.DiskTemp(t), "state"), t.TempDir()
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := c.state(dir, runDir); err != nil {
			t.Fatal(err)
		}
		terminationLog = filepath.Join(t.TempDir(), "termination-log")
		newHost = func(_ options, n *node.Node) (node.Config, error) {
			n.Boottime, n.SelfCheck = func() int64 { return 1 }, passed
			return node.Config{StateDir: dir, RunDir: runDir, Socket: fmt.Sprintf("@dra-voip-node-test-%d-%s", os.Getpid(), t.Name()),
				MachineUUID: machine, Kube: fake.NewClientset(), Listen: unbound(t)}, nil
		}
		code := run([]string{"--node-name=worker-a", "--witness-source=none", "--managed-namespaces=voip-demo"}, &bytes.Buffer{}, &bytes.Buffer{})
		msg, err := os.ReadFile(terminationLog)
		if code != c.want.ExitCode() || err != nil || !strings.Contains(string(msg), "state database "+c.want.String()) ||
			!strings.Contains(string(msg), "state archive-unreadable") {
			t.Errorf("%s: run = %d, termination log %q, %v; want %d and the refusal", c.name, code, msg, err, c.want.ExitCode())
		}
	}
}

// With --handover-dir the node takes the lock as that Pod does: it records
// it there, here before it refuses its state directory.
func TestHandoverDir(t *testing.T) {
	restoreHost(t)
	stateDir, dir := t.TempDir(), t.TempDir()
	if err := os.Chmod(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	terminationLog = filepath.Join(t.TempDir(), "termination-log")
	newHost = func(_ options, n *node.Node) (node.Config, error) {
		n.Boottime, n.SelfCheck = func() int64 { return 1 }, passed
		return node.Config{StateDir: stateDir, Socket: fmt.Sprintf("@dra-voip-node-test-%d-%s", os.Getpid(), t.Name()),
			MachineUUID: "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22", Kube: fake.NewClientset(), Listen: unbound(t)}, nil
	}
	var stderr bytes.Buffer
	code := run([]string{"--node-name=worker-a", "--witness-source=none", "--managed-namespaces=voip-demo", "--handover-dir=" + dir, "--pod-uid=7c0e"}, &bytes.Buffer{}, &stderr)
	rec, err := os.ReadFile(filepath.Join(dir, "handover.json"))
	if code != 1 || err != nil || !strings.Contains(string(rec), `"phase":"holding"`) {
		t.Errorf("run = %d, %q, record %q, %v; want 1 and the phase holding", code, &stderr, rec, err)
	}
}

// With --metrics-address the node serves its metrics there from before
// it connects to the cluster until serve returns.
func TestMetricsServed(t *testing.T) {
	restoreHost(t)
	terminationLog = filepath.Join(t.TempDir(), "termination-log")
	// The node gets the listener the test holds, so that no other process
	// can take the port in between (#3500).
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := held.Addr().String()
	old := netListen
	t.Cleanup(func() { netListen = old; _ = held.Close() })
	netListen = func(network, a string) (net.Listener, error) {
		if a == addr {
			return held, nil
		}
		return old(network, a)
	}
	// Another process cannot bind the port meanwhile.
	if l, err := net.Listen("tcp", addr); err == nil {
		defer func() { _ = l.Close() }()
	}
	var scraped string
	var listeners []endpoint.HostListener
	newHost = func(_ options, n *node.Node) (node.Config, error) {
		listeners = n.Metrics
		resp, err := http.Get("http://" + addr + "/metrics")
		if err != nil {
			return node.Config{}, err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		scraped = string(b)
		return node.Config{}, errors.Join(err, errors.New("no cluster"))
	}
	var stderr bytes.Buffer
	code := run([]string{"--node-name=worker-a", "--witness-source=none", "--managed-namespaces=voip-demo", "--metrics-address=" + addr}, &bytes.Buffer{}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "no cluster") || !strings.Contains(scraped, "\ngo_goroutines ") {
		t.Errorf("run = %d, %q, scraped %d bytes; want 1, no cluster and the Go metrics served during the start", code, &stderr, len(scraped))
	}
	if len(listeners) != 1 || listeners[0].String() != "metrics TCP "+addr {
		t.Errorf("the node's metrics listeners %v, want TCP %s", listeners, addr)
	}
	if c, err := net.Dial("tcp", addr); err == nil {
		_ = c.Close()
		t.Errorf("metrics listener %s still open after run returned", addr)
	}
}

// The node gets an AddressPartition client only with --address-partitions,
// and the handover flags with it on or off.
func TestAddressPartitionsFlag(t *testing.T) {
	host := newHost
	restoreHost(t)
	terminationLog = filepath.Join(t.TempDir(), "termination-log")
	kc := filepath.Join(t.TempDir(), "kubeconfig")
	const config = `{apiVersion: v1, kind: Config, current-context: c, contexts: [{name: c, context: {cluster: c}}],
  clusters: [{name: c, cluster: {server: "http://127.0.0.1:1"}}]}`
	if err := os.WriteFile(kc, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true} {
		called, set := false, false
		var got options
		newHost = func(o options, n *node.Node) (node.Config, error) {
			_, _ = host(o, n) // it may stop later, at what this host lacks
			called, set, got = true, n.AddressPartitions != nil, o
			return node.Config{}, errors.New("stop")
		}
		run([]string{"--node-name=worker-a", "--witness-source=none", "--managed-namespaces=voip-demo", "--kubeconfig=" + kc,
			"--handover-dir=/x", "--pod-uid=7c0e", fmt.Sprintf("--address-partitions=%v", on)}, io.Discard, io.Discard)
		if !called || set != on {
			t.Errorf("--address-partitions=%v: newHost called %v, client set %v", on, called, set)
		}
		if got.handoverDir != "/x" || got.podUID != "7c0e" {
			t.Errorf("handover options %q, %q; want those of the flags", got.handoverDir, got.podUID)
		}
	}
}

// A /readyz port that another socket holds stops the start with an error
// that names the socket's address, user and inode.
func TestListenReadyzNamesHolder(t *testing.T) {
	if os.Getenv("CI") != "true" {
		for _, m := range []string{"inet_diag", "tcp_diag"} {
			if _, err := os.Stat("/sys/module/" + m); err != nil {
				t.Skipf("kernel module %s is not loaded: %v", m, err)
			}
		}
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	addr := held.Addr().(*net.TCPAddr).AddrPort()
	l, err := listen(addr, "/readyz")
	if err == nil {
		_ = l.Close()
		t.Fatalf("listen on %v succeeded while it was held", addr)
	}
	want := fmt.Sprintf("%v of uid %d", addr, os.Getuid())
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), want) {
		t.Errorf("error %q, want it to name %s", err, want)
	}
}

// The node scans a block's ports with a dump of those ports only.
func TestProbesDumpPorts(t *testing.T) {
	if os.Getenv("CI") != "true" {
		for _, m := range []string{"inet_diag", "udp_diag"} {
			if _, err := os.Stat("/sys/module/" + m); err != nil {
				t.Skipf("kernel module %s is not loaded: %v", m, err)
			}
		}
	}
	held, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 77, 0, 3)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	addr := held.LocalAddr().(*net.UDPAddr).AddrPort()
	var n node.Node
	probes(&n)
	if n.DumpPorts == nil {
		t.Fatal("DumpPorts not set")
	}
	d, err := n.DumpPorts(t.Context(), sockdiag.UDP, addr.Addr(), addr.Port(), addr.Port())
	if err != nil || !d.Complete || len(d.Sockets) != 1 || d.Sockets[0].Local != addr {
		t.Errorf("DumpPorts for %v: %+v, %v; want that socket only", addr, d, err)
	}
}

// The node reads the port sysctls of its own network namespace.
func TestProbesPortLimits(t *testing.T) {
	var n node.Node
	probes(&n)
	if l, err := n.PortLimits(); err != nil || l.Ephemeral.Last == 0 {
		t.Errorf("PortLimits() = %+v, %v, want the host's ip_local_port_range", l, err)
	}
}

func TestClaimGetsRecorded(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	var log bytes.Buffer
	n := &node.Node{Events: events.New(&log, "", 0, func() (int64, int64) { return 0, 0 })}
	cfg := &rest.Config{Host: srv.URL}
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return claimGets{rt, n} })
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	claims := kc.ResourceV1().ResourceClaims("voip-ns1")
	_, _ = claims.Get(t.Context(), "relay-1-endpoint", metav1.GetOptions{})
	_, _ = claims.List(t.Context(), metav1.ListOptions{})
	_, _ = kc.CoreV1().Pods("voip-ns1").Get(t.Context(), "relay-1", metav1.GetOptions{})
	want := `"kind":"claim-get","data":{"path":"/apis/resource.k8s.io/v1/namespaces/voip-ns1/resourceclaims/relay-1-endpoint","tookNs":`
	if got := log.String(); strings.Count(got, events.Prefix) != 1 || !strings.Contains(got, want) {
		t.Errorf("events %s, want one with %s", got, want)
	}
}
