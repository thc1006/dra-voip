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

import "slices"

type ranks struct {
	N   int   `json:"n"`
	P50 int64 `json:"p50_ns,omitzero"`
	P95 int64 `json:"p95_ns,omitzero"`
	P99 int64 `json:"p99_ns,omitzero"`
}

// quantiles returns nearest ranks, so each is one of xs.
func quantiles(xs []int64) ranks {
	n := len(xs)
	if n == 0 {
		return ranks{}
	}
	xs = slices.Sorted(slices.Values(xs))
	at := func(percent int) int64 { return xs[(n*percent-1)/100] }
	return ranks{n, at(50), at(95), at(99)}
}

type timing struct {
	Submit   ranks `json:"submit"`
	Decision ranks `json:"decision"`
}

type summary struct {
	Mode     string         `json:"mode"`
	Cases    int            `json:"cases"`
	Peak     int            `json:"peak_in_service"`
	Admitted int            `json:"admitted"`
	Invoked  int            `json:"invoked"`
	Late     ranks          `json:"late"`
	Success  timing         `json:"success"`
	Fallback timing         `json:"fallback"`
	Reasons  map[string]int `json:"fallback_reasons"`
	Status   map[string]int `json:"worker_status"`
	Errors   int            `json:"errors"`
}

func summarize(mode string, peak int, rows []sample) summary {
	r := summary{Mode: mode, Cases: len(rows), Peak: peak, Reasons: map[string]int{}, Status: map[string]int{}}
	submit, decision := map[string][]int64{}, map[string][]int64{}
	var late []int64
	for _, s := range rows {
		late = append(late, s.Late)
		r.Status[s.Status]++
		if s.Admitted {
			r.Admitted++
		}
		if s.Invoked {
			r.Invoked++
		}
		if s.Outcome == "error" {
			r.Errors++
			continue
		}
		if s.Outcome == "fallback" {
			r.Reasons[s.Reason]++
		}
		submit[s.Outcome] = append(submit[s.Outcome], s.Submit)
		decision[s.Outcome] = append(decision[s.Outcome], s.Decision)
	}
	r.Late = quantiles(late)
	r.Success = timing{quantiles(submit["success"]), quantiles(decision["success"])}
	r.Fallback = timing{quantiles(submit["fallback"]), quantiles(decision["fallback"])}
	return r
}
