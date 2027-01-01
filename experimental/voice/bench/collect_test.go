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
	"strings"
	"testing"
	"time"
)

func TestSummarize(t *testing.T) {
	rows := []sample{{Round: 0, ElapsedNS: 9999, Error: "warm"}, {Round: 1, ElapsedNS: 40}, {Round: 2, ElapsedNS: 2, Error: "failed"}, {Round: 3, ElapsedNS: 31}}
	if got, want := summarize(config{Rounds: 3}, rows), (report{3, 1, 1, distribution{2, 31, 40}}); got != want {
		t.Errorf("summarize() = %+v, want %+v", got, want)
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
	for _, args := range []string{"", "-worker=x -rounds=0", "-worker=x more"} {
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
	s.ElapsedNS = 50
	if f.bad == "failed probe" && s.Round == 2 {
		return errors.New("failed")
	}
	return nil
}

func (f fake) check(context.Context) error {
	if f.bad == "changed" {
		return errors.New("worker changed")
	}
	return nil
}

func TestCollect(t *testing.T) {
	for _, tc := range []struct {
		bad     string
		samples int
		summary bool
	}{{"", 3, true}, {"failed probe", 3, true}, {"changed", 3, false}} {
		t.Run(tc.bad, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "out")
			p := campaign{Config: config{Rounds: 2, Warmup: 1, Out: dir, Timeout: time.Minute}}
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
