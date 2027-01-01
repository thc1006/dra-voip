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

// Command bench times voice-worker probes, one after another, each in a new
// process of this host.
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
	Worker, Out string

	Rounds, Warmup int
	Timeout        time.Duration
}

func parseFlags(args []string) (config, error) {
	var c config
	f := flag.NewFlagSet("bench", flag.ContinueOnError)
	f.StringVar(&c.Worker, "worker", "", "voice-worker binary")
	f.StringVar(&c.Out, "out", "", "new directory for the results")
	f.IntVar(&c.Rounds, "rounds", 30, "measured rounds")
	f.IntVar(&c.Warmup, "warmup", 1, "rounds before these that do not count")
	f.DurationVar(&c.Timeout, "timeout", 90*time.Second, "limit of one probe")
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
	l, err := newLocal(c)
	if err != nil {
		return err
	}
	return collect(ctx, campaign{Config: c, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, GoVersion: runtime.Version(), WorkerSHA256: l.sum}, l)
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
