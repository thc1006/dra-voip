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
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestOrder checks that each six rounds have the three arms in all their
// orders.
func TestOrder(t *testing.T) {
	for seed := range uint64(20) {
		c := config{Seed: seed, Mode: "cluster", Rounds: 12, Warmup: int(seed % 8)}
		all := order(c)
		if !slices.Equal(all, order(c)) || len(all) != 3*(c.Warmup+c.Rounds) {
			t.Fatalf("seed %d: %d trials, want %d and the same each time", seed, len(all), 3*(c.Warmup+c.Rounds))
		}
		seen := map[string]bool{}
		for i, three := range slices.Collect(slices.Chunk(all[3*c.Warmup:], 3)) {
			for _, v := range three {
				if v.Round != i+1 {
					t.Errorf("seed %d: trial %+v in round %d", seed, v, i+1)
				}
			}
			seen[three[0].Arm+three[1].Arm+three[2].Arm] = true
			if i%6 == 5 {
				if len(seen) != 6 {
					t.Errorf("seed %d: %d orders in six rounds, want 6", seed, len(seen))
				}
				clear(seen)
			}
		}
	}
	if got, want := order(config{Mode: "local", Rounds: 2, Warmup: 1}), []trial{{"local", 0}, {"local", 1}, {"local", 2}}; !slices.Equal(got, want) {
		t.Errorf("local order %v, want %v", got, want)
	}
}

func TestSummarize(t *testing.T) {
	row := func(round int, arm string, ns int64, err string) sample {
		return sample{trial: trial{arm, round}, ElapsedNS: ns, Error: err}
	}
	rows := []sample{row(0, "default", 9999, "warm"), row(1, "default", 40, ""), row(1, "gvisor", 31, ""), row(1, "vm", 2, "fail"),
		row(2, "default", 70, "fail"), row(2, "gvisor", 50, ""), row(2, "vm", 99, "")}
	r := summarize(config{Mode: "cluster", Rounds: 2}, rows)
	if r.Elapsed["gvisor"] != (distribution{2, 31, 50}) || r.Elapsed["vm"] != (distribution{1, 99, 99}) ||
		r.PairedDeltaVsDefault["gvisor"] != (distribution{1, -9, -9}) || r.PairedDeltaVsDefault["vm"].N != 0 ||
		r.WarmupFailures != 1 || r.Failures["default"] != 1 || r.Failures["vm"] != 1 {
		t.Errorf("summarize() = %+v, want failed probes counted and left out of the times", r)
	}
	var twenty []int64
	for i := range int64(20) {
		twenty = append(twenty, 20-i)
	}
	if got, want := describe(twenty), (distribution{20, 10, 19}); got != want {
		t.Errorf("describe(1 to 20) = %+v, want %+v", got, want)
	}
}

func TestRunRefuses(t *testing.T) {
	for _, args := range []string{"", "-worker=x -rounds=0", "-worker=x -allow-pods", "-worker=x more", "-mode=other", "-mode=cluster"} {
		out := filepath.Join(t.TempDir(), "out")
		if err := run(t.Context(), append([]string{"-out", out}, strings.Fields(args)...)); err == nil {
			t.Errorf("run(%s) = nil", args)
		}
		if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("run(%s) made the directory: %v", args, err)
		}
	}
}

// fake is a runner with the one fault bad.
type fake struct{ bad string }

func (f fake) probe(_ context.Context, s *sample) error {
	s.ElapsedNS, s.ImageID = 50, "one"
	switch {
	case f.bad == "other image" && s.Round == 2:
		s.ImageID = "two"
	case f.bad == "failed probe" && s.Arm == "vm":
		return errors.New("failed")
	case f.bad == "abort" && s.Round == 2:
		return errors.Join(errors.New("failed"), abort{errors.New("pod left")})
	}
	return nil
}

func (f fake) check(context.Context) error {
	if f.bad == "changed" {
		return errors.New("node restarted")
	}
	return nil
}

func TestCollect(t *testing.T) {
	for _, tc := range []struct {
		bad     string
		samples int
		summary bool
	}{{"", 6, true}, {"failed probe", 6, true}, {"other image", 4, false}, {"abort", 4, false}, {"changed", 6, false}} {
		t.Run(tc.bad, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "out")
			c := config{Mode: "cluster", Rounds: 2, Out: dir, Timeout: time.Minute}
			p := campaign{Config: c, Order: order(c)}
			if err := collect(t.Context(), p, fake{tc.bad}); (err == nil) != (tc.bad == "") {
				t.Errorf("collect() = %v", err)
			}
			if err := collect(t.Context(), p, fake{}); !errors.Is(err, os.ErrExist) {
				t.Errorf("second collect() = %v, want %v", err, os.ErrExist)
			}
			b, err := os.ReadFile(filepath.Join(dir, "samples.jsonl"))
			if got := bytes.Count(b, []byte("\n")); err != nil || got != tc.samples {
				t.Errorf("%d samples, %v, want %d", got, err, tc.samples)
			}
			if _, err := os.Stat(filepath.Join(dir, "summary.json")); (err == nil) != tc.summary {
				t.Errorf("summary: %v, want one %v", err, tc.summary)
			}
		})
	}
}
