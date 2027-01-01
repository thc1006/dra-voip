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

// Command bench times voice-worker probes, one after another: each in a new
// process of this host, or each in a new Pod of a lab cluster.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"
)

type config struct {
	Mode, Worker, Out, Context, Namespace, Node, Image, GVisor, VM string

	Rounds, Warmup int
	Seed           uint64
	Timeout        time.Duration
	AllowPods      bool
}

func parseFlags(args []string) (config, error) {
	var c config
	f := flag.NewFlagSet("bench", flag.ContinueOnError)
	f.StringVar(&c.Mode, "mode", "local", "where a probe runs: local or cluster")
	f.StringVar(&c.Worker, "worker", "", "local mode: voice-worker binary")
	f.StringVar(&c.Out, "out", "", "new directory for the results")
	f.IntVar(&c.Rounds, "rounds", 30, "measured rounds")
	f.IntVar(&c.Warmup, "warmup", 1, "rounds before these that do not count")
	f.Uint64Var(&c.Seed, "seed", 513190, "seed of the order")
	f.DurationVar(&c.Timeout, "timeout", 90*time.Second, "limit of one probe")
	f.BoolVar(&c.AllowPods, "allow-pods", false, "cluster mode: create and delete Pods")
	f.StringVar(&c.Context, "context", "", "cluster mode: kubeconfig context")
	f.StringVar(&c.Namespace, "namespace", "", "cluster mode: namespace for this only")
	f.StringVar(&c.Node, "node", "", "cluster mode: node with both handlers")
	f.StringVar(&c.Image, "image", "", "cluster mode: voice-worker image by sha256 digest, already on the node")
	f.StringVar(&c.GVisor, "gvisor", "", "cluster mode: RuntimeClass=handler of gVisor")
	f.StringVar(&c.VM, "vm", "", "cluster mode: RuntimeClass=handler of Kata")
	if err := f.Parse(args); err != nil {
		return c, err
	}
	if f.NArg() != 0 {
		return c, fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	if c.Out == "" || c.Rounds < 1 || c.Rounds > 10000 || c.Warmup < 0 || c.Warmup > 1000 || c.Timeout < time.Millisecond || c.Timeout > time.Hour {
		return c, errors.New("needs -out, 1 to 10000 -rounds, 0 to 1000 -warmup and a -timeout of 1ms to 1h")
	}
	return c, nil
}

func run(ctx context.Context, args []string) error {
	c, err := parseFlags(args)
	if err != nil {
		return err
	}
	p := campaign{Config: c, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, GoVersion: runtime.Version(), Order: order(c)}
	switch c.Mode {
	case "local":
		l, err := newLocal(c)
		if err != nil {
			return err
		}
		p.WorkerSHA256 = l.sum
		return collect(ctx, p, l)
	case "cluster":
		k, err := newCluster(c)
		if err != nil {
			return err
		}
		if k.before, err = k.inspect(ctx); err != nil {
			return err
		}
		p.Cluster = &k.before
		return collect(ctx, p, k)
	}
	return fmt.Errorf("unknown -mode %q", c.Mode)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
