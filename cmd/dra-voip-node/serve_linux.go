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
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// serve runs the node of o on this host, its events on stdout.
func serve(ctx context.Context, o options, stdout io.Writer) error {
	// A phase an earlier run of the container left is not this one's.
	if err := writePhase(o.phaseFile, "starting"); err != nil {
		return err
	}
	start, err := proc.ReadStartTicks(os.Getpid())
	if err != nil {
		return err
	}
	if o.metrics.IsValid() {
		l, err := listen(o.metrics, "metrics")
		if err != nil {
			return err
		}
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
	n := &node.Node{NodeName: o.node, RelayUID: authority.RelayUID, Namespaces: o.namespaces}
	cfg, err := newHost(o.kubeconfig, n)
	if err != nil {
		return err
	}
	cfg.WitnessSource = o.source
	cfg.HandoverWait, cfg.PodUID = o.handoverWait, o.podUID
	cfg.Phase = func(phase string) {
		if err := writePhase(o.phaseFile, phase); err != nil {
			slog.Warn("phase not written", "phase", phase, "err", err)
		}
	}
	n.Events = events.New(stdout, n.BootID, start, func() (int64, int64) { return n.Boottime(), time.Now().UnixNano() })
	return node.Run(ctx, n, cfg)
}

// newHost connects to the cluster and the host; a seam for tests. It
// fills n's host probes and directories and returns the rest of Run's
// configuration.
var newHost = func(kubeconfig string, n *node.Node) (node.Config, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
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
	n.RelayEpochs, n.BlockQuarantines, n.Dump, n.Alive = relayEpochs, quarantines, sockdiag.Read, proc.Identity.Alive
	n.Boottime, n.Monotonic = clock(unix.CLOCK_BOOTTIME), clock(unix.CLOCK_MONOTONIC)
	n.SelfCheck = hostcheck.SelfCheck
	n.Addresses = addresses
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
	return node.Config{StateDir: filepath.Dir(state.LockPath), RunDir: filepath.Dir(state.CommitErrorPath),
		Socket: state.SocketName, MachineUUID: machine,
		Store: store, Kube: kc, PluginDir: filepath.Join(kubeletplugin.KubeletPluginsDir, endpoint.DriverName),
		RegistrarDir: kubeletplugin.KubeletRegistryDir,
		Listen:       func() (net.Listener, error) { return listen(publish.ReadyzAddr, "/readyz") }}, nil
}

// writePhase replaces file with phase, through a rename so that the
// probe never reads half of it; with no file it does nothing.
func writePhase(file, phase string) error {
	if file == "" {
		return nil
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, []byte(phase+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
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
