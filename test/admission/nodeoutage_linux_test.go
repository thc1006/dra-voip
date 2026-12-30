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

package admission

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state/statetest"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// stall is how long a connection without an answer lasts. A call that the
// node gives reconcile.TAPI ends before it.
const stall = reconcile.TAPI + 500*time.Millisecond

// apiLink is a node's way to the API server. While it is down, its old
// connections are closed, and new ones go to silent, which gives no answer,
// or are refused without one.
type apiLink struct {
	silent string
	mu     sync.Mutex
	down   bool
	conns  []net.Conn
	missed atomic.Int32 // reads of the Node without an answer, one a round
}

func (l *apiLink) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		if l.silent == "" {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		addr = l.silent
	}
	c, err := new(net.Dialer).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	if l.down {
		_ = c.SetDeadline(time.Now().Add(stall))
	}
	l.conns = append(l.conns, c)
	return c, nil
}

func (l *apiLink) setDown(down bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = down
	for _, c := range l.conns {
		_ = c.Close()
	}
	l.conns = nil
}

// nodeReads counts in l the reads of a Node that got no answer.
type nodeReads struct {
	http.RoundTripper
	l *apiLink
}

func (r nodeReads) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.RoundTripper.RoundTrip(req)
	if err != nil && strings.HasPrefix(req.URL.Path, "/api/v1/nodes/") {
		r.l.missed.Add(1)
	}
	return resp, err
}

// nodeLog keeps a node's events and calls on with each.
type nodeLog struct {
	mu sync.Mutex
	b  strings.Builder
	on func(event string)
}

func (l *nodeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.on(string(p))
	return l.b.Write(p)
}

func (l *nodeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// runNode runs dra-voip-node with --address-partitions on worker-a, through
// link, until the test ends. The host has the address of its record.
func runNode(t *testing.T, e *env, link *apiLink, log *nodeLog) {
	t.Helper()
	tr := e.admin.Transport.(*http.Transport).Clone()
	tr.DialContext = link.dial
	cfg := &rest.Config{Host: e.url, Transport: tr, Impersonate: rest.ImpersonationConfig{UserName: nodeUser,
		Groups: []string{"system:serviceaccounts"}, Extra: map[string][]string{"authentication.kubernetes.io/node-name": {"worker-a"}}}}
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return nodeReads{rt, link} })
	kc, err := kubernetes.NewForConfig(cfg)
	store, err1 := node.NewExternal(cfg)
	epochs, err2 := kube.NewRelayEpochs(cfg)
	quarantines, err3 := kube.NewBlockQuarantines(cfg)
	releases, err4 := kube.NewHolderReleases(cfg)
	partitions, err5 := kube.NewAddressPartitions(cfg)
	// Short, as a socket's path has at most 107 bytes.
	dir, err6 := os.MkdirTemp("", "dv")
	if err := errors.Join(err, err1, err2, err3, err4, err5, err6); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sub := func(dir, name string) string {
		d := filepath.Join(dir, name)
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	began := time.Now()
	clock := func() int64 { return int64(time.Since(began)) + 1 }
	none := sockdiag.Dump{Complete: true}
	const boot = "0b7d5c4e-8a49-4c51-9f0d-3e2a1b6c7d8e"
	n := &node.Node{NodeName: "worker-a", BootID: boot, Boottime: clock, Monotonic: clock, RelayUID: os.Getuid(), Namespaces: []string{managed},
		Events:      events.New(log, boot, 0, func() (int64, int64) { return clock(), time.Now().UnixNano() }),
		RelayEpochs: epochs, BlockQuarantines: quarantines, HolderReleases: releases, AddressPartitions: partitions,
		KubeletCheckpoint: filepath.Join(dir, "dra_manager_state"),
		Addresses:         func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil },
		Dump:              func(context.Context, sockdiag.Proto) (sockdiag.Dump, error) { return none, nil },
		DumpPorts: func(context.Context, sockdiag.Proto, netip.Addr, uint16, uint16) (sockdiag.Dump, error) {
			return none, nil
		},
		PortLimits: func() (endpoint.NodeFacts, error) { return endpoint.NodeFacts{}, nil },
		SelfCheck:  func(context.Context) hostcheck.Report { return hostcheck.Report{} }}
	host := node.Config{StateDir: sub(statetest.DiskTemp(t), "state"), RunDir: sub(dir, "run"), Socket: "@" + dir,
		MachineUUID: "4c4c4544-0000-1000-8000-000000000001", WitnessSource: v1alpha1.WitnessSourceNone,
		Store: store, Kube: kc, KubeConfig: cfg, PluginDir: sub(dir, "plugin"), RegistrarDir: sub(dir, "registry"),
		Listen: func() (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }}
	n.Claims, n.Journal, n.CDI = filepath.Join(dir, "claims"), filepath.Join(dir, "journal"), sub(dir, "cdi")
	background(t, "dra-voip-node", func(ctx context.Context) error { return node.Run(ctx, n, host) })
}

// background runs f until the test ends, which its ctx does first.
func background(t *testing.T, name string, f func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", name, err)
		}
	})
}

// answerWitnesses runs voip-controller's witness source none.
func answerWitnesses(t *testing.T, e *env) {
	t.Helper()
	cfg := &rest.Config{Host: e.url, Transport: e.admin.Transport,
		Impersonate: rest.ImpersonationConfig{UserName: ctlUser, Groups: []string{"system:serviceaccounts"}}}
	eo, err := kube.NewEO(cfg)
	kc, err1 := kubernetes.NewForConfig(cfg)
	if err := errors.Join(err, err1); err != nil {
		t.Fatal(err)
	}
	k, err := controller.NewKube(eo, kc.CoreV1(), system, "voip-controller-a")
	if err != nil {
		t.Fatal(err)
	}
	background(t, "voip-controller", func(ctx context.Context) error {
		return controller.Run(ctx, controller.Config{WitnessSource: v1alpha1.WitnessSourceNone, Client: k})
	})
}

// addBlock appends the i-th block of 256 media ports to eo, returning its name.
func addBlock(eo *v1alpha1.EndpointOwnership, i int32) string {
	ip := eo.Spec.LocalIP
	b := v1alpha1.BlockEntry{AdvertisedIP: ip, MediaFirst: 20000 + 256*int64(i), MediaLast: 20255 + 256*int64(i),
		GateIngress:   v1alpha1.ListenerSpec{Transport: "UDP", BindIP: ip, Port: 25001 + i},
		RelayBackend:  v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001 + i},
		KamailioSetID: 1 + i, Authority: "dra"}
	parsed, _ := endpoint.ParseBlockEntry(eo.Spec, b) // fails on the name, not known yet
	b.Name = endpoint.DeviceName(parsed)
	eo.Spec.Blocks = append(eo.Spec.Blocks, b)
	return b.Name
}

// nodeSlices returns the ResourceSlices as the API server has them, and
// their devices, each with the values of its taints.
func nodeSlices(t *testing.T, e *env) ([]resourceapi.ResourceSlice, []string) {
	t.Helper()
	var l resourceapi.ResourceSliceList
	fromObject(t, getObject(t, e.Admin(), collection("resource.k8s.io/v1", "ResourceSlice", "")), &l)
	var devices []string
	for _, s := range l.Items {
		for _, d := range s.Spec.Devices {
			name := d.Name
			for _, taint := range d.Taints {
				name += " " + taint.Value
			}
			devices = append(devices, name)
		}
	}
	slices.Sort(devices)
	return l.Items, devices
}

// waitFor polls ok for two minutes: a round without answers takes about 10 s.
func waitFor(t *testing.T, log *nodeLog, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(24 * reconcile.Period); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s; the node's events:\n%s", what, 24*reconcile.Period, log)
		}
	}
}

// With --address-partitions, a node that loses the API server right after
// it stored a new block publishes nothing until the API server is back.
func TestNodeOutageKeepsSlices(t *testing.T) {
	silent, err := net.Listen("tcp4", "127.0.0.1:0") // never accepts, but the kernel does
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	for name, link := range map[string]*apiLink{"refused": {}, "unanswered": {silent: silent.Addr().String()}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testOutage(t, link)
		})
	}
}

func testOutage(t *testing.T, link *apiLink) {
	e := startEnv(t)
	install(t, e, "--set", "node.addressPartitions=true")
	admin := kubeadmAdmin(e)
	mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "worker-a"}})
	mustCreate(t, admin, addressPartition(addressRange(20000, 20255, "demo.192.0.2.10"), addressRange(20256, 20511, "demo.192.0.2.10"),
		addressRange(20512, 20767, "demo.192.0.2.11")))
	record := endpointOwnership("worker-a")
	var eo v1alpha1.EndpointOwnership
	fromObject(t, record, &eo)
	first := addBlock(&eo, 0)
	allowed(t, admin, http.MethodPost, collection("dra.voip/v1alpha1", "EndpointOwnership", ""), &eo)

	answerWitnesses(t, e)
	log := &nodeLog{on: func(event string) {
		if strings.Contains(event, `"kind":"block-state"`) && !strings.Contains(event, first) {
			link.setDown(true)
		}
	}}
	runNode(t, e, link, log)
	devices := func(want ...string) func() bool {
		slices.Sort(want)
		return func() bool { _, got := nodeSlices(t, e); return slices.Equal(got, want) }
	}
	waitFor(t, log, "the first block published", devices(first))
	before, _ := nodeSlices(t, e)

	second := addBlock(&eo, 1)
	addBlock(&eo, 2) // in the other record's range, so never published
	allowed(t, admin, http.MethodPatch, objectPath(record), map[string]any{"spec": map[string]any{"blocks": eo.Spec.Blocks}})
	waitFor(t, log, "three rounds without the API server", func() bool { return link.missed.Load() >= 3 })
	_, outage, ok := strings.Cut(log.String(), `"block":"`+second+`","from":"","to":"Available"`)
	if !ok || strings.Contains(outage, `"kind":"publish-resources"`) {
		t.Errorf("block %s stored: %v; the node's events since, want no publish-resources:\n%s", second, ok, outage)
	}
	if during, got := nodeSlices(t, e); !reflect.DeepEqual(during, before) {
		t.Errorf("devices %q without the API server, slices %+v; want them unchanged: %+v", got, during, before)
	}

	link.setDown(false)
	waitFor(t, log, "both blocks published once the API server is back", devices(first, second))
}
