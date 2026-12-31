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
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/kubelet"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// serve runs the node of o on this host, its events on stdout.
func serve(ctx context.Context, o options, stdout io.Writer) error {
	start, err := proc.ReadStartTicks(os.Getpid())
	if err != nil {
		return err
	}
	n := &node.Node{NodeName: o.node, RelayUID: authority.RelayUID, Namespaces: o.namespaces}
	if o.metrics.IsValid() {
		l, err := listen(o.metrics, "metrics")
		if err != nil {
			return err
		}
		n.Metrics = []endpoint.HostListener{{Name: "metrics", Transport: "TCP", BindIP: o.metrics.Addr(), Port: o.metrics.Port()}}
		mctx, cancel := context.WithCancel(ctx)
		var served sync.WaitGroup
		served.Go(func() {
			if err := metrics.Serve(mctx, l, metrics.NewRegistry(metrics.Node()...)); err != nil {
				slog.Warn("metrics not served", "err", err)
			}
		})
		defer func() {
			cancel()
			served.Wait()
		}()
	}
	cfg, err := newHost(o, n)
	if err != nil {
		return err
	}
	cfg.WitnessSource = o.source
	if o.handoverDir != "" {
		cfg.Handover = &node.Handover{PodUID: o.podUID, Dir: o.handoverDir, Socket: node.HandoverSocket}
	}
	n.Events = events.New(stdout, n.BootID, start, func() (int64, int64) { return n.Boottime(), time.Now().UnixNano() })
	return again(ctx, node.Run(ctx, n, cfg), unix.Exec)
}

// again starts this program anew with exec if err says that it yielded the
// node, and returns err otherwise. Its container must not end: the Pod would
// not be ready, and a DaemonSet with maxSurge would delete it.
func again(ctx context.Context, err error, exec func(string, []string, []string) error) error {
	switch {
	case !errors.Is(err, node.ErrYielded):
		return err
	case ctx.Err() != nil:
		return nil
	}
	return exec("/proc/self/exe", os.Args, os.Environ())
}

// standsBy is node.StandsBy.
func standsBy(dir string) bool { return node.StandsBy(dir) }

// newHost connects to the cluster and the host; a seam for tests. It
// fills n's host probes and directories and returns the rest of Run's
// configuration.
var newHost = func(o options, n *node.Node) (node.Config, error) {
	cfg, err := kube.RESTConfig(o.kubeconfig)
	if err != nil {
		return node.Config{}, err
	}
	kcfg := rest.CopyConfig(cfg)
	kcfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return claimGets{rt, n} })
	kc, err := kubernetes.NewForConfig(kcfg)
	if err != nil {
		return node.Config{}, err
	}
	store, err := node.NewExternal(cfg)
	if err != nil {
		return node.Config{}, err
	}
	relayEpochs, err := kube.NewRelayEpochs(cfg)
	if err != nil {
		return node.Config{}, err
	}
	quarantines, err := kube.NewBlockQuarantines(cfg)
	if err != nil {
		return node.Config{}, err
	}
	if n.HolderReleases, err = kube.NewHolderReleases(cfg); err != nil {
		return node.Config{}, err
	}
	if o.partitions {
		if n.AddressPartitions, err = kube.NewAddressPartitions(cfg); err != nil {
			return node.Config{}, err
		}
	}
	n.KubeletCheckpoint = kubelet.CheckpointPath
	machine, err := hostcheck.ProductUUID()
	if err != nil {
		return node.Config{}, err
	}
	if n.BootID, err = hostcheck.BootID(); err != nil {
		return node.Config{}, err
	}
	netns, err := proc.SelfNetNS()
	if err != nil {
		return node.Config{}, err
	}
	mode := proc.ProbeNetNSMode()
	n.Claims, n.Journal, n.CDI = files.ClaimsDir, files.JournalDir, files.CDIDir
	n.RelayEpochs, n.BlockQuarantines = relayEpochs, quarantines
	probes(n)
	n.Caller = func(pidfd, pid int, podUID string) (proc.Identity, error) {
		return proc.CheckCaller(pidfd, pid, podUID, mode, netns, proc.ReadCgroup)
	}
	n.Media = func(ctx context.Context, block string) (node.MediaCount, error) {
		// The same table handle around the counter: one table throughout.
		before, err := nftcount.TableHandle(ctx, nftcount.Table)
		if err != nil {
			return node.MediaCount{}, err
		}
		c, err := nftcount.Read(ctx, nftcount.Table, nftcount.MediaCounter(block))
		if err != nil {
			return node.MediaCount{}, err
		}
		t, err := nftcount.TableHandle(ctx, nftcount.Table)
		if err == nil && t != before {
			err = fmt.Errorf("table %s made again during the read of %s", nftcount.Table, nftcount.MediaCounter(block))
		}
		return node.MediaCount{Packets: c.Packets, Handle: c.Handle, Table: t}, err
	}
	// The access rules admit Kamailio's address.
	if o.source == v1alpha1.WitnessSourceKamailio {
		n.Access = func(ctx context.Context, counter string) error {
			_, err := nftcount.Read(ctx, nftcount.Table, counter)
			return err
		}
	}
	return node.Config{StateDir: filepath.Dir(state.LockPath), RunDir: filepath.Dir(state.CommitErrorPath),
		Socket: state.SocketName, MachineUUID: machine,
		Store: store, Kube: kc, KubeConfig: cfg, PluginDir: filepath.Join(kubeletplugin.KubeletPluginsDir, endpoint.DriverName),
		RegistrarDir: kubeletplugin.KubeletRegistryDir,
		Listen:       func() (net.Listener, error) { return listen(publish.ReadyzAddr, "/readyz") }}, nil
}

// claimGets records each GET of a ResourceClaim: the helper reads the
// claims of a call before it takes its mutex. n's events are set before
// Run, so before the first request.
type claimGets struct {
	next http.RoundTripper
	n    *node.Node
}

func (c claimGets) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := c.next.RoundTrip(req)
	if req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/resourceclaims/") {
		_ = c.n.Events.Record("claim-get", map[string]any{"path": req.URL.Path, "tookNs": time.Since(start)})
	}
	return resp, err
}

// probes fills n's reads of the host that need no setup.
func probes(n *node.Node) {
	n.Dump, n.DumpPorts, n.Alive = sockdiag.Read, sockdiag.ReadPorts, proc.Identity.Alive
	n.Boottime, n.Monotonic = clock(unix.CLOCK_BOOTTIME), clock(unix.CLOCK_MONOTONIC)
	n.SelfCheck = hostcheck.SelfCheck
	n.Addresses = addresses
	n.PortLimits = func() (endpoint.NodeFacts, error) {
		local, reserved, unprivileged, err := hostcheck.PortSysctls(hostcheck.SysctlDir)
		if err != nil {
			return endpoint.NodeFacts{}, err
		}
		return endpoint.ParsePortSysctls(local, reserved, unprivileged)
	}
}

// clock returns a reader of clock id in ns.
func clock(id int32) func() int64 {
	return func() int64 {
		var ts unix.Timespec
		_ = unix.ClockGettime(id, &ts)
		return ts.Nano()
	}
}

// addresses are the host's IPv4 addresses.
func addresses() ([]netip.Addr, error) {
	all, err := net.InterfaceAddrs()
	var out []netip.Addr
	for _, a := range all {
		if p, perr := netip.ParsePrefix(a.String()); perr == nil && p.Addr().Is4() {
			out = append(out, p.Addr())
		}
	}
	return out, err
}

// netListen is net.Listen; a seam for tests.
var netListen = net.Listen

// listen listens on addr for what. Any process in the host network
// namespace may hold the port first; the error then names its sockets.
func listen(addr netip.AddrPort, what string) (net.Listener, error) {
	l, err := netListen("tcp", addr.String())
	if !errors.Is(err, unix.EADDRINUSE) {
		return l, err
	}
	d, derr := sockdiag.Read(context.Background(), sockdiag.TCP)
	var held []string
	for _, s := range sockdiag.Occupied(d, addr.Addr(), sockdiag.TCP, addr.Port(), addr.Port()).Live {
		held = append(held, fmt.Sprintf("%v of uid %d (socket inode %d)", s.Local, s.UID, s.Inode))
	}
	if len(held) == 0 {
		return nil, errors.Join(err, derr)
	}
	return nil, fmt.Errorf("port %d for %s is held by %s: %w", addr.Port(), what, strings.Join(held, ", "), err)
}
