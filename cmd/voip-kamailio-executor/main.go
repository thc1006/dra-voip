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

// Command voip-kamailio-executor runs next to Kamailio as the only user of
// its ctl socket: it applies the wanted state of the instance's rtpengine
// sets and answers the nodes' witness requests.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/thc1006/dra-voip/internal/metrics"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	rc := run(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(rc)
}

// config is what the flags give the executor.
type config struct {
	controlTerm, ctl, dir, database, kubeconfig, ready, uaList string

	probe bool
}

// run runs the executor until ctx ends. It returns 2 for a usage error and
// 1 when the executor stops on an error.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("voip-kamailio-executor", flag.ContinueOnError)
	f.SetOutput(stderr)
	var c config
	f.StringVar(&c.controlTerm, "control-term", "", "the ControlTerm of this Kamailio instance (required)")
	f.StringVar(&c.ctl, "ctl", "", "the path of Kamailio's ctl socket (required)")
	f.StringVar(&c.dir, "dir", "/var/lib/dra-voip-executor", "the directory of the executor's lock and record")
	f.StringVar(&c.database, "database", "", "the PostgreSQL URL of Kamailio's set database (required)")
	f.StringVar(&c.kubeconfig, "kubeconfig", "", "kubeconfig file; in a Pod, the in-cluster config")
	f.StringVar(&c.ready, "ready", "", "a file written after each ctl call that succeeds, for a readiness probe")
	f.StringVar(&c.uaList, "ua-list", "", "the file of Kamailio's UA address list, which Kamailio loads again after a change; none if empty")
	f.BoolVar(&c.probe, "probe", false, "exit 0 if the record in --dir has Kamailio open to new calls, else 1, and do nothing else")
	metricsAddr := f.String("metrics-address", "", "IP:port of the metrics listener, one of the node's addresses; none if empty")
	if err := f.Parse(args); err != nil {
		return 2
	}
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "voip-kamailio-executor: %v\n", err) }
	switch {
	case f.NArg() > 0:
		warn(fmt.Errorf("unexpected argument %q", f.Arg(0)))
		return 2
	case c.probe:
		return probe(c.dir, stderr)
	case c.controlTerm == "" || c.ctl == "" || c.database == "":
		warn(errors.New("--control-term, --ctl and --database are required"))
		return 2
	}
	if *metricsAddr != "" {
		addr, err := metrics.ParseAddress(*metricsAddr)
		if err != nil {
			warn(fmt.Errorf("--metrics-address %q: %w", *metricsAddr, err))
			return 2
		}
		l, err := net.Listen("tcp", addr.String())
		if err != nil {
			warn(err)
			return 1
		}
		mctx, cancel := context.WithCancel(ctx)
		var served sync.WaitGroup
		served.Go(func() {
			if err := metrics.Serve(mctx, l, metrics.NewRegistry(metrics.Executor()...)); err != nil {
				warn(fmt.Errorf("metrics not served: %w", err))
			}
		})
		defer func() {
			cancel()
			served.Wait()
		}()
	}
	// Only the error of the signal's own cancel is no failure.
	if err := runExecutor(ctx, c, slog.New(slog.NewTextHandler(stderr, nil))); err != nil && !errors.Is(err, ctx.Err()) {
		warn(err)
		return 1
	}
	return 0
}
