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

package g3

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Pairs compares arm with the arm dra over the attempts of B01 or B02 that
// ran both. First counts the pairs by the arm that ran first. A pair with
// a run that has no verdict or is INVALID is left out, and is in Left with
// the reason. GaveUp and Failed count the runs of the pairs, by
// arm, whose driver stopped waiting for the relay and those not PASS.
type Pairs struct {
	Arm    string         `json:"arm"`
	Pairs  int            `json:"pairs"`
	First  map[string]int `json:"first"`
	GaveUp map[string]int `json:"gaveUp"`
	Failed map[string]int `json:"failed"`
	Left   []string       `json:"left,omitempty"`
	Steps  []Step         `json:"steps"`
}

// Step has the milliseconds of one step in the pairs: from the request on,
// or for the gaps the longest of a run's call, in gapLessStops without the
// time that a stop of a UA made, but with all media lost in a row. DRA and
// Arm are of the runs that saw it, and Diff of Arm less DRA in the pairs
// where both did. DiffDRAFirst and DiffArmFirst are of the pairs in which
// that arm ran first. DropOne has the least and the greatest median of Diff
// with one pair left out.
type Step struct {
	Name         string      `json:"name"`
	DRA          *Spread     `json:"dra,omitempty"`
	Arm          *Spread     `json:"arm,omitempty"`
	Diff         *Spread     `json:"diff,omitempty"`
	DiffDRAFirst *Spread     `json:"diffDRAFirst,omitempty"`
	DiffArmFirst *Spread     `json:"diffArmFirst,omitempty"`
	DropOne      *[2]float64 `json:"dropOne,omitempty"`
}

// Spread is the median, the quartiles and the ends of N numbers. A quartile
// between two numbers is interpolated.
type Spread struct {
	N      int     `json:"n"`
	Median float64 `json:"median"`
	Q1     float64 `json:"q1"`
	Q3     float64 `json:"q3"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
}

func spread(v []float64) *Spread {
	if len(v) == 0 {
		return nil
	}
	v = slices.Sorted(slices.Values(v))
	n := len(v)
	quarter := func(i int) float64 {
		at, rest := i*(n-1)/4, float64(i*(n-1)%4)/4
		return v[at] + rest*(v[min(at+1, n-1)]-v[at])
	}
	return &Spread{N: n, Median: quarter(2), Q1: quarter(1), Q3: quarter(3), Min: v[0], Max: v[n-1]}
}

// dropOne returns the least and the greatest median of v with one number
// left out, which are those without the greatest and without the least.
func dropOne(v []float64) *[2]float64 {
	if len(v) < 2 {
		return nil
	}
	v = slices.Sorted(slices.Values(v))
	return &[2]float64{spread(v[:len(v)-1]).Median, spread(v[1:]).Median}
}

// pairSteps are the steps of a run, in the order they come in.
var pairSteps = []string{"allocated", "serving", "ready", "probe", "first", "gap", "gapLessStops"}

// pairRun is a run of an arm: its commit, its verdict, whether its driver
// gave up, and the milliseconds of each step that it saw.
type pairRun struct {
	commit  string
	verdict string
	gaveUp  bool
	steps   map[string]float64
}

// ReadPairs returns the Pairs of each arm but dra, by its name, from dirs,
// each the directory CASE in the evidence of one attempt. formal leaves
// out a pair with a run of another purpose too, and is an error when two of
// dirs have the same attempt or runs of the pairs differ in their commit.
func ReadPairs(dirs []string, formal bool) ([]Pairs, error) {
	type pair struct {
		dra, arm pairRun
		draFirst bool
	}
	by, pairs := map[string]*Pairs{}, map[string][]pair{}
	attempts, commits := map[[2]int]string{}, map[string]string{}
	for _, dir := range dirs {
		var plan struct {
			Series, Attempt int
			Variants        []string
		}
		if err := readJSON(filepath.Join(dir, "plan.json"), &plan); err != nil {
			return nil, err
		}
		n := [2]int{plan.Series, plan.Attempt}
		if first := attempts[n]; formal && first != "" {
			return nil, fmt.Errorf("%s and %s both have series %d attempt %d", first, dir, n[0], n[1])
		}
		attempts[n] = dir
		at := slices.Index(plan.Variants, "dra")
		if at < 0 {
			return nil, fmt.Errorf("%s: the attempt did not run dra", dir)
		}
		dra, derr := readPairRun(filepath.Join(dir, "dra"), formal)
		for i, arm := range plan.Variants {
			if i == at {
				continue
			}
			p := by[arm]
			if p == nil {
				p = &Pairs{Arm: arm, First: map[string]int{}, GaveUp: map[string]int{}, Failed: map[string]int{}}
				by[arm] = p
			}
			r, err := readPairRun(filepath.Join(dir, arm), formal)
			if err := errors.Join(derr, err); err != nil {
				p.Left = append(p.Left, err.Error())
				continue
			}
			commits[dra.commit], commits[r.commit] = dir, dir
			if formal && len(commits) > 1 {
				return nil, fmt.Errorf("the runs are of more than one commit: %v", commits)
			}
			p.Pairs++
			p.First[plan.Variants[min(i, at)]]++
			for name, r := range map[string]pairRun{"dra": dra, arm: r} {
				if r.gaveUp {
					p.GaveUp[name]++
				}
				if r.verdict != "PASS" {
					p.Failed[name]++
				}
			}
			pairs[arm] = append(pairs[arm], pair{dra, r, at < i})
		}
	}
	var out []Pairs
	for arm, p := range by {
		for _, name := range pairSteps {
			var dra, other, diff, draFirst, armFirst []float64
			for _, pr := range pairs[arm] {
				d, dok := pr.dra.steps[name]
				o, ook := pr.arm.steps[name]
				if dok {
					dra = append(dra, d)
				}
				if ook {
					other = append(other, o)
				}
				if dok && ook {
					diff = append(diff, o-d)
					if pr.draFirst {
						draFirst = append(draFirst, o-d)
					} else {
						armFirst = append(armFirst, o-d)
					}
				}
			}
			if len(dra)+len(other) > 0 {
				p.Steps = append(p.Steps, Step{name, spread(dra), spread(other), spread(diff), spread(draFirst), spread(armFirst), dropOne(diff)})
			}
		}
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b Pairs) int { return cmp.Compare(a.Arm, b.Arm) })
	return out, nil
}

// readPairRun reads the run in dir from its run.json, expansion.json, gave-up
// and the logs of its call.
func readPairRun(dir string, formal bool) (pairRun, error) {
	var run struct {
		Purpose string
		Commits struct{ Test string }
		Verdict struct{ Value string }
	}
	if err := readJSON(filepath.Join(dir, "run.json"), &run); err != nil {
		return pairRun{}, err
	}
	switch {
	case run.Verdict.Value != "PASS" && run.Verdict.Value != "FAIL":
		return pairRun{}, fmt.Errorf("%s: the verdict is %q", dir, run.Verdict.Value)
	case formal && run.Purpose != "formal":
		return pairRun{}, fmt.Errorf("%s: the purpose is %q", dir, run.Purpose)
	}
	var e struct {
		Expansion
		Gaps []Gap
	}
	if err := readJSON(filepath.Join(dir, "expansion.json"), &e); err != nil {
		return pairRun{}, err
	}
	if e.Accepted.IsZero() {
		return pairRun{}, fmt.Errorf("%s: expansion.json has no request", dir)
	}
	r := pairRun{commit: run.Commits.Test, verdict: run.Verdict.Value, steps: map[string]float64{}}
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	for i, t := range []time.Time{e.Allocated, e.Serving, e.Ready, e.Probe, e.First} {
		if !t.IsZero() {
			r.steps[pairSteps[i]] = ms(t.Sub(e.Accepted))
		}
	}
	// With a direction left out, the longest gap is not known.
	if len(e.Gaps) == 2 {
		r.steps["gap"] = ms(max(e.Gaps[0].End.Sub(e.Gaps[0].Start), e.Gaps[1].End.Sub(e.Gaps[1].Start)))
	}
	// What is missing, the run's verdict names.
	if ways, _ := callGaps(filepath.Join(dir, "call"), e.Accepted); len(ways) == 2 {
		var longest time.Duration
		for _, g := range slices.Concat(ways...) {
			d := g.End.Sub(g.Start)
			longest = max(longest, d-g.idle, min(d, g.lost))
		}
		r.steps["gapLessStops"] = ms(longest)
	}
	_, err := os.Stat(filepath.Join(dir, "gave-up"))
	r.gaveUp = err == nil
	return r, nil
}
