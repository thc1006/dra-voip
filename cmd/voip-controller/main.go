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

// Command voip-controller creates the relays listed in the managed
// namespaces. With the witness source none it answers the witness
// requests of the nodes; with kamailio it leads the Kamailio executor,
// registers the relays' sets and drains the relays that RelayDrain
// requests name.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

// clients are what the controller uses of the cluster.
type clients struct {
	c    controller.Client
	note func(ctx context.Context, reason, message string) error // a Normal Event about the controller
	// A Warning Event about a RelayEpoch.
	warnEpoch func(ctx context.Context, re *v1alpha1.RelayEpoch, reason, message string) error
	kc        kubernetes.Interface
	terms     controller.ControlTerms
	owners    controller.Ownerships
	epochs    controller.RelayEpochs
	sets      controller.SetAuthorities
	relays    controller.RelayObjects
	// The RelayDrain requests, and spec.drain of a RelayEpoch.
	requests controller.RelayDrains
	drains   controller.EpochDrains
	synced   func() bool // whether c's watch has listed the records
}

// newClient connects to the cluster; a seam for tests.
var newClient = func(kubeconfig string, log *slog.Logger) (*clients, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	// The clock that writes the witnesses of source none.
	clock := &kube.Clock{Margin: reconcile.ClockMargin, Set: metrics.ControllerClockOffsetSeconds.Set, Log: log}
	clock.Watch(cfg)
	// dra-voip-node's limits: at 5 QPS a relay's Create waits behind
	// the ledger writes of other relays.
	cfg.QPS, cfg.Burst = 50, 100
	eo, err := kube.NewEO(cfg)
	if err != nil {
		return nil, err
	}
	terms, err := kube.NewControlTerms(cfg)
	if err != nil {
		return nil, err
	}
	epochs, err := kube.NewRelayEpochs(cfg)
	if err != nil {
		return nil, err
	}
	sets, err := kube.NewSetAuthorities(cfg)
	if err != nil {
		return nil, err
	}
	relays, err := kube.NewRelays(cfg)
	if err != nil {
		return nil, err
	}
	requests, err := kube.NewRelayDrains(cfg)
	if err != nil {
		return nil, err
	}
	drains, err := kube.NewEpochDrains(cfg)
	if err != nil {
		return nil, err
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	c, err := controller.NewKube(eo, kc.CoreV1(), os.Getenv("POD_NAMESPACE"), os.Getenv("POD_NAME"))
	return &clients{c: c, note: c.Note, warnEpoch: c.WarnEpoch, kc: kc, terms: terms, owners: eo, epochs: epochs, sets: sets, relays: relays, requests: requests, drains: drains,
		synced: c.Synced}, err
}

// lead is controller.Lead; a seam for tests.
var lead = controller.Lead

// run returns 2 for a usage error and 1 when the controller stops on an
// error.
func run(args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("voip-controller", flag.ContinueOnError)
	f.SetOutput(stderr)
	source := f.String("witness-source", "", "kamailio, or none to answer witnesses without Kamailio (required)")
	controlTerm := f.String("control-term", "", "the ControlTerm of the Kamailio instance, whose term the leader raises (required with --witness-source kamailio)")
	kubeconfig := f.String("kubeconfig", "", "kubeconfig file; in a Pod, the in-cluster config")
	namespaces := f.String("managed-namespaces", "", "comma-separated namespaces whose relays to create; none if empty")
	var relay controller.RelayPod
	f.StringVar(&relay.RelayImage, "relay-image", "", "voip-relay's image, NAME@sha256:... (required with --managed-namespaces)")
	f.StringVar(&relay.RTPengineImage, "rtpengine-image", "", "the RTPengine image the relays run in (required with --managed-namespaces)")
	f.BoolVar(&relay.DemoMedia, "relay-demo-media", false, "relays start RTPengine without ConfirmStart, for demos and tests only")
	f.StringVar(&relay.Rules, "relay-rules", "", "the chart's hash of the relay Pods' admission rules (required with --managed-namespaces)")
	f.IntVar(&relay.Protocol, "relay-protocol", 1, "the version of the relays' messages to dra-voip-node, 1 or 2")
	f.StringVar(&relay.AcceptRTPengine, "relay-accept-rtpengine-version", "", "an RTPengine version the relays run without the check for CVE-2025-53399")
	f.Int64Var(&relay.Grace, "relay-termination-grace-period", 600, "the grace period, in seconds, of a relay Pod of protocol 2, 60 at least")
	f.Int64Var(&relay.TolerationSeconds, "relay-toleration-seconds", 300, "how many seconds a relay Pod stays on a node that is not ready or cannot be reached before Kubernetes deletes it, 0 or more")
	f.Func("relay-tolerations", "the relay Pods' tolerations besides those of a node that is not ready or cannot be reached, as a Pod's tolerations in JSON; none if empty",
		func(s string) error { return yaml.UnmarshalStrict([]byte(s), &relay.Tolerations) })
	f.Func("relay-resources", "the CPU and memory requests and limits of the relays' RTPengine container, as a container's resources in JSON; none if empty",
		func(s string) error { return yaml.UnmarshalStrict([]byte(s), &relay.Resources) })
	metricsAddr := f.String("metrics-address", "", "IP:port of the metrics listener, one of the Pod's addresses; none if empty")
	healthPort := f.Int("health-port", 0, "port of the /readyz and /livez listener on the Pod's address POD_IP; none if 0")
	startDeadline := f.Duration("relay-start-deadline", 0, "how long a bound relay Pod may run no container before it is aborted and started again; 0 never")
	maxStarts := f.Int("relay-max-starts", 3, "how many Pods a relay is started in before an abort stops it, 1 to 64")
	callLimit := f.Duration("call-limit", controller.CallLimit, "how long Kamailio lets a call last, 1m to the default; a drain's deadline is 334 s longer")
	if err := f.Parse(args); err != nil {
		return 2
	}
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "voip-controller: %v\n", err) }
	if f.NArg() > 0 {
		warn(fmt.Errorf("unexpected argument %q", f.Arg(0)))
		return 2
	}
	if _, err := controller.ParseWitnessSource(*source); err != nil {
		warn(err)
		return 2
	}
	if (*source == v1alpha1.WitnessSourceKamailio) != (*controlTerm != "") {
		warn(errors.New("--control-term is required with --witness-source kamailio, and only with it"))
		return 2
	}
	managed, err := kube.ParseManagedNamespaces(*namespaces)
	if err != nil {
		warn(err)
		return 2
	}
	// As in the chart: relays never run in the controller's namespace.
	if own := os.Getenv("POD_NAMESPACE"); slices.Contains(managed, own) {
		warn(fmt.Errorf("--managed-namespaces lists the controller's own namespace %q", own))
		return 2
	}
	if managed != nil && (relay.RelayImage == "" || relay.RTPengineImage == "" || relay.Rules == "") {
		warn(fmt.Errorf("--managed-namespaces needs --relay-image, --rtpengine-image and --relay-rules"))
		return 2
	}
	// voip-relay refuses demo media under protocol 2, as it runs without
	// ConfirmStart, and only Kamailio's witness registers relays.
	if relay.Protocol != 1 && relay.Protocol != 2 || relay.Protocol == 2 && (relay.DemoMedia || *source != v1alpha1.WitnessSourceKamailio) {
		warn(fmt.Errorf("--relay-protocol %d: 1, or 2 with --witness-source kamailio and without --relay-demo-media", relay.Protocol))
		return 2
	}
	var addr, health netip.AddrPort
	if *metricsAddr != "" {
		if addr, err = metrics.ParseAddress(*metricsAddr); err != nil {
			warn(fmt.Errorf("--metrics-address %q: %w", *metricsAddr, err))
			return 2
		}
	}
	if *healthPort != 0 {
		ip := os.Getenv("POD_IP")
		if health, err = metrics.ParseAddress(net.JoinHostPort(ip, strconv.Itoa(*healthPort))); err != nil {
			warn(fmt.Errorf("--health-port %d with POD_IP %q: %w", *healthPort, ip, err))
			return 2
		}
	}
	if relay.TolerationSeconds < 0 {
		warn(fmt.Errorf("--relay-toleration-seconds %d: 0 or more", relay.TolerationSeconds))
		return 2
	}
	if len(relay.Resources.Claims) > 0 {
		warn(errors.New("--relay-resources: a relay's only claim is its block's"))
		return 2
	}
	for name, limit := range relay.Resources.Limits {
		if request := relay.Resources.Requests[name]; request.Cmp(limit) > 0 {
			warn(fmt.Errorf("--relay-resources: requests.%s %s is above limits.%[1]s %[3]s", name, request.String(), limit.String()))
			return 2
		}
	}
	// A Relay's status holds at most 64 aborted Pods.
	if *maxStarts < 1 || *maxStarts > 64 {
		warn(fmt.Errorf("--relay-max-starts %d: 1 to 64", *maxStarts))
		return 2
	}
	// The relay keeps 30 s of it to stop.
	if relay.Grace < 60 {
		warn(fmt.Errorf("--relay-termination-grace-period %d: 60 at least", relay.Grace))
		return 2
	}
	// g2.cfg keeps what it has of a call for 16200 s.
	if *callLimit < time.Minute || *callLimit > controller.CallLimit {
		warn(fmt.Errorf("--call-limit %v: %v to %v", *callLimit, time.Minute, controller.CallLimit))
		return 2
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	cl, err := newClient(*kubeconfig, log)
	if err != nil {
		warn(err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var served sync.WaitGroup
	defer func() {
		stop()
		served.Wait()
	}()
	// listen serves on a with serve until ctx ends.
	listen := func(a netip.AddrPort, what string, serve func(net.Listener) error) error {
		l, err := net.Listen("tcp", a.String())
		if err != nil {
			return err
		}
		served.Go(func() {
			if err := serve(l); err != nil {
				warn(fmt.Errorf("%s not served: %w", what, err))
			}
		})
		return nil
	}
	if addr.IsValid() {
		err := listen(addr, "metrics", func(l net.Listener) error {
			return metrics.Serve(ctx, l, metrics.NewRegistry(metrics.Controller()...))
		})
		if err != nil {
			warn(err)
			return 1
		}
	}
	checks := controller.NewHealth()
	// Not ready before every check below is registered.
	var started atomic.Bool
	checks.Ready(started.Load)
	if health.IsValid() {
		err := listen(health, "health checks", func(l net.Listener) error {
			return metrics.ServeHandler(ctx, l, checks.Handler())
		})
		if err != nil {
			warn(err)
			return 1
		}
	}
	if managed != nil {
		relays := controller.NewRelays(cl.kc, cl.relays, relay, cl.c.Warn, log)
		relays.StartDeadline, relays.MaxStarts, relays.Records = *startDeadline, *maxStarts, cl.owners
		wait, err := relays.Start(ctx, managed)
		if err != nil {
			warn(err)
			return 1
		}
		checks.Ready(relays.Synced)
		defer func() {
			stop()
			wait()
		}()
	}
	if *source == v1alpha1.WitnessSourceKamailio {
		cfg := controller.LeadConfig{Leases: cl.kc.CoordinationV1(), Namespace: os.Getenv("POD_NAMESPACE"), Identity: os.Getenv("POD_NAME"),
			Terms: cl.terms, Term: *controlTerm, Log: log, Health: checks}
		r := &controller.Registrar{Requests: cl.requests, Owners: cl.owners, Epochs: cl.epochs, Sets: cl.sets, Pods: cl.kc.CoreV1(), Nodes: cl.kc.CoreV1(),
			Namespaces: managed, Log: log, WarnEpoch: cl.warnEpoch}
		d := &controller.Drainer{Requests: cl.requests, Owners: cl.owners, Epochs: cl.epochs, Sets: cl.sets, Drains: cl.drains, Pods: cl.kc.CoreV1(),
			Nodes: cl.kc.CoreV1(), Namespaces: managed, CallLimit: *callLimit, Log: log, Note: cl.note, WarnEpoch: cl.warnEpoch}
		// The leader registers sets and drains relays at once.
		work := func(ctx context.Context, term int64) error {
			var wg sync.WaitGroup
			wg.Go(func() { _ = d.Run(ctx, term) })
			err := r.Run(ctx, term)
			wg.Wait()
			return err
		}
		// Without them no relay Pod is found, and every epoch would log so.
		if managed == nil {
			log.Warn("no --managed-namespaces, so the leader registers no set and drains no relay")
			work = func(ctx context.Context, _ int64) error {
				<-ctx.Done()
				return ctx.Err()
			}
		}
		err = lead(ctx, cfg, func(ctx context.Context, term int64) error {
			started.Store(true)
			return work(ctx, term)
		})
	} else {
		checks.Ready(cl.synced)
		started.Store(true)
		err = controller.Run(ctx, controller.Config{WitnessSource: *source, Client: cl.c, Log: log})
	}
	// Only the error of the signal's own cancel is no failure.
	if err != nil && !errors.Is(err, ctx.Err()) {
		warn(err)
		return 1
	}
	return 0
}
