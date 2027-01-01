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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type sample struct {
	Round     int // the first that counts is 1
	StartUTC  time.Time
	ElapsedNS int64
	Error     string
}

type campaign struct {
	Config                                config
	GOOS, GOARCH, GoVersion, WorkerSHA256 string
}

// runner runs probes, and at the end checks that what it ran them on did not
// change.
type runner interface {
	probe(context.Context, *sample) error
	check(context.Context) error
}

func write(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o600)
}

// collect runs the rounds and keeps every sample. It writes a
// summary only if none is missing and the runner did not change.
func collect(ctx context.Context, p campaign, r runner) error {
	dir := p.Config.Out
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if err := write(dir, "plan.json", p); err != nil {
		return err
	}
	samples, err := probeAll(ctx, p, r)
	if err != nil {
		return err
	}
	if err := r.check(ctx); err != nil {
		return err
	}
	if err := write(dir, "summary.json", summarize(p.Config, samples)); err != nil {
		return err
	}
	failed := 0
	for _, s := range samples {
		if s.Error != "" {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d probes failed, see samples.jsonl", failed)
	}
	return nil
}

func probeAll(ctx context.Context, p campaign, r runner) (samples []sample, err error) {
	f, err := os.OpenFile(filepath.Join(p.Config.Out, "samples.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	enc := json.NewEncoder(f)
	for round := 1 - p.Config.Warmup; round <= p.Config.Rounds; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s := sample{Round: round, StartUTC: time.Now().UTC()}
		bounded, cancel := context.WithTimeout(ctx, p.Config.Timeout)
		probeErr := r.probe(bounded, &s)
		cancel()
		if probeErr != nil {
			s.Error = probeErr.Error()
		}
		samples = append(samples, s)
		if err := errors.Join(enc.Encode(s), f.Sync()); err != nil {
			return nil, err
		}
	}
	return samples, nil
}

type distribution struct {
	N            int
	P50NS, P95NS int64
}

// describe returns nearest ranks, which are undefined for N 0.
func describe(xs []int64) distribution {
	n := len(xs)
	if n == 0 {
		return distribution{}
	}
	slices.Sort(xs)
	return distribution{N: n, P50NS: xs[(n-1)/2], P95NS: xs[(95*n-1)/100]}
}

type report struct {
	Rounds, WarmupFailures, Failures int
	Elapsed                          distribution
}

func summarize(c config, samples []sample) report {
	r := report{Rounds: c.Rounds}
	var times []int64
	for _, s := range samples {
		switch {
		case s.Round < 1:
			if s.Error != "" {
				r.WarmupFailures++
			}
		case s.Error != "":
			r.Failures++
		default:
			times = append(times, s.ElapsedNS)
		}
	}
	r.Elapsed = describe(times)
	return r
}
