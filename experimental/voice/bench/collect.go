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
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// trial is one probe of an arm, which is "local" or the runtime of the Pod.
// The first round that counts is 1.
type trial struct {
	Arm   string
	Round int
}

type sample struct {
	trial
	StartUTC                     time.Time
	ElapsedNS                    int64
	TerminalNS                   int64 // until the end of the Pod was seen
	Pod, UID, ImageID, LastPhase string
	Error                        string
}

type campaign struct {
	Config                                config
	GOOS, GOARCH, GoVersion, WorkerSHA256 string
	Cluster                               *environment
	Order                                 []trial
}

// runner runs probes, and at the end checks that what it ran them on did not
// change.
type runner interface {
	probe(context.Context, *sample) error
	check(context.Context) error
}

// abort is an error after which no further probe may run.
type abort struct{ error }

func (a abort) Unwrap() error { return a.error }

// order puts the arms of a cluster run in each of their six orders once per
// six rounds. Warm-up rounds are ordered on their own.
func order(c config) []trial {
	rng := rand.New(rand.NewPCG(c.Seed, 1))
	var plan []trial
	for _, span := range [][2]int{{1 - c.Warmup, 0}, {1, c.Rounds}} {
		perms := [][]string{
			{"default", "gvisor", "vm"}, {"default", "vm", "gvisor"},
			{"gvisor", "default", "vm"}, {"gvisor", "vm", "default"},
			{"vm", "default", "gvisor"}, {"vm", "gvisor", "default"},
		}
		if c.Mode == "local" {
			perms = [][]string{{"local"}}
		}
		for r := span[0]; r <= span[1]; r++ {
			i := (r - span[0]) % len(perms)
			if i == 0 {
				rng.Shuffle(len(perms), func(i, j int) { perms[i], perms[j] = perms[j], perms[i] })
			}
			for _, arm := range perms[i] {
				plan = append(plan, trial{arm, r})
			}
		}
	}
	return plan
}

func write(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o600)
}

// collect runs the trials in order and keeps every sample. It writes a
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
	var image string
	for _, t := range p.Order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s := sample{trial: t, StartUTC: time.Now().UTC()}
		bounded, cancel := context.WithTimeout(ctx, p.Config.Timeout)
		probeErr := r.probe(bounded, &s)
		cancel()
		if image == "" {
			image = s.ImageID
		}
		if probeErr == nil && s.ImageID != image {
			probeErr = abort{errors.New("the image ID is not the one of the samples before")}
		}
		if probeErr != nil {
			s.Error = probeErr.Error()
		}
		samples = append(samples, s)
		if err := errors.Join(enc.Encode(s), f.Sync()); err != nil {
			return nil, err
		}
		if a, ok := errors.AsType[abort](probeErr); ok {
			return nil, fmt.Errorf("stopped in round %d: %w", t.Round, a)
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
	Rounds, WarmupFailures int
	Failures               map[string]int
	Elapsed                map[string]distribution
	PairedDeltaVsDefault   map[string]distribution `json:",omitempty"`
}

func summarize(c config, samples []sample) report {
	r := report{Rounds: c.Rounds, Failures: map[string]int{}, Elapsed: map[string]distribution{}, PairedDeltaVsDefault: map[string]distribution{}}
	elapsed := map[trial]int64{}
	for _, s := range samples {
		switch {
		case s.Error == "":
			elapsed[s.trial] = s.ElapsedNS
		case s.Round > 0:
			r.Failures[s.Arm]++
		default:
			r.WarmupFailures++
		}
	}
	arms := []string{"default", "gvisor", "vm"}
	if c.Mode == "local" {
		arms = []string{"local"}
	}
	for _, arm := range arms {
		var times, deltas []int64
		for round := 1; round <= c.Rounds; round++ {
			ns, ok := elapsed[trial{arm, round}]
			if !ok {
				continue
			}
			times = append(times, ns)
			if base, ok := elapsed[trial{"default", round}]; ok {
				deltas = append(deltas, ns-base)
			}
		}
		r.Elapsed[arm] = describe(times)
		if arm == "gvisor" || arm == "vm" {
			r.PairedDeltaVsDefault[arm] = describe(deltas)
		}
	}
	return r
}
