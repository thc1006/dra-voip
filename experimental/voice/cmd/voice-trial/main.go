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

// Command voice-trial times the decisions of many shadow sessions that ask a
// limited number of workers at once. It sends no audio.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type config struct {
	Worker   string        `json:"worker"`
	Out      string        `json:"out"`
	Rounds   int           `json:"rounds"`
	Burst    int           `json:"burst"`
	Interval time.Duration `json:"interval_ns"`
	Capacity int           `json:"capacity"`
	Pressure int           `json:"pressure"`
	Gate     string        `json:"gate"`
	Queue    int           `json:"queue"`
	MaxWait  time.Duration `json:"max_wait_ns"`
	Budget   time.Duration `json:"budget_ns"`
	Reserve  time.Duration `json:"reserve_ns"`
	Poll     time.Duration `json:"poll_ns"`
	Min      time.Duration `json:"delay_min_ns"`
	Max      time.Duration `json:"delay_max_ns"`
	Seed     uint64        `json:"seed"`
}

func parseFlags(args []string) (config, error) {
	var c config
	f := flag.NewFlagSet("voice-trial", flag.ContinueOnError)
	f.StringVar(&c.Out, "out", "", "new directory for the results")
	f.StringVar(&c.Worker, "worker", "", "worker as http://ADDRESS:PORT, loopback or private, or empty for one in this process")
	f.IntVar(&c.Rounds, "rounds", 50, "bursts, one after another")
	f.IntVar(&c.Burst, "burst", 32, "sessions of a burst")
	f.DurationVar(&c.Interval, "interval", 0, "time from one session of a burst to the next, 0 to release all at once")
	f.IntVar(&c.Capacity, "capacity", 16, "worker calls that may run at once")
	f.IntVar(&c.Pressure, "pressure", 4, "of these, the ones always taken")
	f.StringVar(&c.Gate, "gate", "reject", "what a call does without a free slot: reject or wait")
	f.IntVar(&c.Queue, "queue", 1024, "with -gate wait, the calls that may wait; any more are rejected")
	f.DurationVar(&c.MaxWait, "max-wait", 0, "with -gate wait, reject a call while the oldest one waits this long, 0 for never")
	f.DurationVar(&c.Budget, "budget", 30*time.Millisecond, "time for a worker's reply")
	f.DurationVar(&c.Reserve, "reserve", 0, "reject a call that has no slot once only this much of its budget is left")
	f.DurationVar(&c.Poll, "poll", time.Millisecond, "time between two polls of a session")
	f.DurationVar(&c.Min, "delay-min", 5*time.Millisecond, "shortest time a call holds its slot")
	f.DurationVar(&c.Max, "delay-max", 45*time.Millisecond, "longest time a call holds its slot")
	f.Uint64Var(&c.Seed, "seed", 513190, "seed of these times")
	if err := f.Parse(args); err != nil {
		return c, err
	}
	if f.NArg() != 0 {
		return c, fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	return c, c.check()
}

func (c config) check() error {
	switch {
	case c.Out == "":
		return errors.New("needs -out")
	case c.Rounds < 1 || c.Burst < 1 || c.Burst > 1024 || c.Rounds > 100000/c.Burst:
		return errors.New("need 1 to 1024 sessions a burst and at most 100000 in all")
	case c.Interval < 0 || c.Interval > time.Minute:
		return errors.New("need an -interval up to 1m")
	case c.Capacity < 1 || c.Capacity > 1024 || c.Pressure < 0 || c.Pressure > c.Capacity:
		return errors.New("need a -capacity of 1 to 1024 and a -pressure of 0 up to it")
	case c.Gate != "reject" && c.Gate != "wait":
		return fmt.Errorf("unknown -gate %q", c.Gate)
	case c.Queue < 0 || c.Queue > 1024:
		return errors.New("need a -queue of 0 to 1024")
	case c.MaxWait < 0:
		return errors.New("need a -max-wait of 0 or more")
	case c.Budget <= 0 || c.Budget > time.Minute || c.Poll <= 0 || c.Poll > time.Second:
		return errors.New("need a -budget up to 1m and a -poll up to 1s")
	case c.Reserve < 0 || c.Reserve >= c.Budget:
		return errors.New("need a -reserve of 0 or more, below -budget")
	case c.Min < 0 || c.Max < c.Min || c.Max > time.Minute:
		return errors.New("need 0 <= -delay-min <= -delay-max <= 1m")
	case c.Worker == "":
		return nil
	}
	host, ok := strings.CutPrefix(c.Worker, "http://")
	a, err := netip.ParseAddrPort(host)
	local := a.Addr().IsLoopback() || a.Addr().IsPrivate()
	if !ok || err != nil || a.Port() == 0 || !local {
		return fmt.Errorf("-worker %q is not http:// with a loopback or private address and port", c.Worker)
	}
	return nil
}

type plan struct {
	config
	Mode        string          `json:"mode"`
	Started     time.Time       `json:"started_utc"`
	Platform    string          `json:"platform"`
	Go          string          `json:"go_version"`
	Parallelism int             `json:"gomaxprocs"`
	Delays      []time.Duration `json:"target_delays_ns"`
}

func write(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o600)
}

// collect runs the rounds and keeps the samples of each before the next.
func collect(ctx context.Context, p plan) (_ summary, err error) {
	f, err := os.OpenFile(filepath.Join(p.Out, "samples.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return summary{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	enc := json.NewEncoder(f)
	var all []sample
	peak := 0
	for i := range p.Rounds {
		rows, n, err := burst(ctx, p.config, i+1, p.Delays[i*p.Burst:(i+1)*p.Burst])
		for _, s := range rows {
			if err := enc.Encode(s); err != nil {
				return summary{}, err
			}
		}
		if err := errors.Join(err, f.Sync()); err != nil {
			return summary{}, err
		}
		all = append(all, rows...)
		peak = max(peak, n)
	}
	return summarize(p.Mode, peak, all), nil
}

func run(ctx context.Context, args []string) error {
	c, err := parseFlags(args)
	if err != nil {
		return err
	}
	if err := os.Mkdir(c.Out, 0o700); err != nil {
		return err
	}
	p := plan{config: c, Mode: "in-process", Started: time.Now().UTC(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Go: runtime.Version(), Parallelism: runtime.GOMAXPROCS(0), Delays: schedule(c)}
	if c.Worker != "" {
		p.Mode = "http"
	}
	if err := write(c.Out, "plan.json", p); err != nil {
		return err
	}
	r, err := collect(ctx, p)
	if err != nil {
		return err
	}
	if err := write(c.Out, "summary.json", r); err != nil {
		return err
	}
	if n := r.Errors + r.Status["worker-error"]; n > 0 {
		return fmt.Errorf("%d errors of sessions or workers in samples.jsonl", n)
	}
	return nil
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
