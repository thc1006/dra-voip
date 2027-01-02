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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// planned is a run of a study. Run is its directory's name: the pair's
// number and the build, as in 07-B.
type planned struct {
	Run     string `json:"run"`
	Restart bool   `json:"restart"`
}

// plan returns the runs of a study in the order that seed draws.
func plan(seed uint64) []planned {
	pairs := slices.Concat(slices.Repeat([]string{"AB", "BA"}, 14), slices.Repeat([]string{"AB restart", "BA restart"}, 7))
	var runs []planned
	for i, p := range g1.Order(pairs, seed) {
		builds, _, restart := strings.Cut(p, " ")
		for _, b := range builds {
			runs = append(runs, planned{fmt.Sprintf("%02d-%c", i+1, b), restart})
		}
	}
	return runs
}

// comparison is what a study shows. Groups has all pairs, and those with
// and without a restart.
type comparison struct {
	Runs      []studied        `json:"runs"`
	Unplanned []string         `json:"unplanned,omitempty"`
	Groups    map[string]group `json:"groups,omitempty"`
}

// group has, for each interval, the medians over a number of pairs.
type group struct {
	Pairs   int               `json:"pairs"`
	Medians map[string]median `json:"mediansNS"`
}

// studied is a run of the plan. Excluded says why it does not count.
type studied struct {
	planned
	Excluded string  `json:"excluded,omitempty"`
	Result   *result `json:"result,omitempty"`
}

// median has the medians of A, of B and of B minus A within a pair.
type median struct {
	A          bounds `json:"a"`
	B          bounds `json:"b"`
	Difference bounds `json:"difference"`
}

// compare compares the runs of the study in dir. Its error says that the
// comparison has no Groups, and why.
func compare(dir string) (comparison, error) {
	var c comparison
	var runs []planned
	if err := g2.ReadJSON(dir, "plan.json", &runs); err != nil {
		return c, err
	}
	if len(runs) == 0 || len(runs)%2 != 0 {
		return c, fmt.Errorf("the plan has %d runs, not pairs", len(runs))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return c, err
	}
	for _, e := range entries {
		if e.IsDir() && !slices.ContainsFunc(runs, func(p planned) bool { return p.Run == e.Name() }) {
			c.Unplanned = append(c.Unplanned, e.Name())
		}
	}
	excluded := 0
	claims := map[string]string{}
	for _, p := range runs {
		s := studied{planned: p}
		r, err := read(filepath.Join(dir, p.Run))
		if err == nil && r.Restarts != map[bool]int{true: 1}[p.Restart] {
			err = fmt.Errorf("dra-voip-node restarted %d times, unlike in the plan", r.Restarts)
		}
		if other := claims[r.NextClaim]; err == nil && other != "" {
			err = fmt.Errorf("its next relay is that of run %s", other)
		}
		if err != nil {
			s.Excluded = err.Error()
			excluded++
		} else {
			s.Result, claims[r.NextClaim] = &r, p.Run
		}
		c.Runs = append(c.Runs, s)
	}
	if excluded > 0 {
		return c, fmt.Errorf("%d of %d runs do not count", excluded, len(runs))
	}
	if err := checkPairs(c.Runs); err != nil {
		return c, err
	}
	c.Groups = map[string]group{}
	for name, in := range map[string]func(studied) bool{
		"all":       func(studied) bool { return true },
		"noRestart": func(s studied) bool { return !s.Restart },
		"restart":   func(s studied) bool { return s.Restart },
	} {
		runs := slices.DeleteFunc(slices.Clone(c.Runs), func(s studied) bool { return !in(s) })
		if len(runs) > 0 {
			c.Groups[name] = group{len(runs) / 2, medians(runs)}
		}
	}
	return c, nil
}

// checkPairs checks that the second run of each pair followed the first: it
// began after it, in the same boot of the node, and ended the relay that
// came to the block in it. A and B must each have one image of their own.
func checkPairs(runs []studied) error {
	images := map[byte]string{}
	for i, s := range runs {
		r, build := s.Result, s.Run[len(s.Run)-1]
		if images[build] == "" {
			images[build] = r.ImageID
		}
		if r.ImageID != images[build] {
			return fmt.Errorf("run %s has dra-voip-node of image %s, and an earlier one of the build %s", s.Run, r.ImageID, images[build])
		}
		if i%2 == 0 {
			continue
		}
		prev := runs[i-1]
		if r.target != prev.Result.target {
			return fmt.Errorf("runs %s and %s are of two blocks", prev.Run, s.Run)
		}
		if r.BootID != prev.Result.BootID {
			return fmt.Errorf("runs %s and %s are of two boots of the node", prev.Run, s.Run)
		}
		if r.Begin < prev.Result.End {
			return fmt.Errorf("run %s began before run %s ended", s.Run, prev.Run)
		}
		if r.OldClaim != prev.Result.NextClaim {
			return fmt.Errorf("run %s did not end the relay that came in run %s", s.Run, prev.Run)
		}
	}
	if images['A'] == images['B'] {
		return errors.New("builds A and B had the same image of dra-voip-node")
	}
	return nil
}

// medians returns the medians of each interval over the pairs in runs.
func medians(runs []studied) map[string]median {
	out := map[string]median{}
	for name := range runs[0].Result.Intervals {
		var a, b, diff []bounds
		for p := range slices.Chunk(runs, 2) {
			x, y := p[0].Result.Intervals[name], p[1].Result.Intervals[name]
			if strings.HasSuffix(p[0].Run, "B") {
				x, y = y, x
			}
			a, b, diff = append(a, x), append(b, y), append(diff, x.until(y))
		}
		out[name] = median{medianOf(a), medianOf(b), medianOf(diff)}
	}
	return out
}

// medianOf returns the bounds of the median of values known to within v.
func medianOf(v []bounds) bounds {
	var m bounds
	for side := range m {
		var at []int64
		for _, b := range v {
			at = append(at, b[side])
		}
		slices.Sort(at)
		m[side] = (at[(len(at)-1)/2] + at[len(at)/2]) / 2
	}
	return m
}
