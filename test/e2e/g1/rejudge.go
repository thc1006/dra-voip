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

package g1

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// rejudges has, for each judged/NAME.json, what judges it again.
var rejudges = map[string]func(dir, path string, files []runjson.File) ([]Observation, error){
	"judged/added.json":  again(addedInput, Add),
	"judged/admin.json":  again(adminInput, AdminPrepare),
	"judged/d07.json":    fromSaved(Recovered.Judge),
	"judged/shared.json": again(sharedInput, NoSecondPrepare, Quarantine),
	"judged/stale.json":  fromSaved(func(s Stale) []Observation { return []Observation{StaleHolder(s)} }),
	"judged/twice.json":  again(twiceInput, TwoContainers),
}

// again returns what runs judges on a saved input. When the run's other
// files hold another input, an observation fails if it fails on either, and
// is void if not.
func again[T any](input func(*runFiles) T, judges ...func(T) Observation) func(dir, path string, files []runjson.File) ([]Observation, error) {
	return func(dir, path string, files []runjson.File) ([]Observation, error) {
		saved, err := ReadJudged[T](dir, path, files)
		if err != nil {
			return nil, err
		}
		f := &runFiles{dir: dir}
		held := input(f)
		wrong, err := differ(saved, held)
		if err := errors.Join(f.err, err); err != nil {
			return nil, err
		}
		var out []Observation
		for _, judge := range judges {
			o := judge(held)
			if len(wrong) > 0 {
				c := check{kind: o.Kind}
				if s := judge(saved); o.Result == "fail" {
					c.fails = o.Reasons
				} else if s.Result == "fail" {
					c.fails = s.Reasons
				}
				c.voidf("observation-requirement", "%s and the run's other files differ in %s", path, strings.Join(wrong, ", "))
				o = c.done()
			}
			out = append(out, o)
		}
		return out, nil
	}
}

// fromSaved judges the saved input alone, without the run's other files.
func fromSaved[T any](judge func(T) []Observation) func(dir, path string, files []runjson.File) ([]Observation, error) {
	return func(dir, path string, files []runjson.File) ([]Observation, error) {
		in, err := ReadJudged[T](dir, path, files)
		if err != nil {
			return nil, err
		}
		return judge(in), nil
	}
}

// differ returns the names of the fields in which a and b, two inputs of
// a judge, differ.
func differ(a, b any) ([]string, error) {
	var fields [2]map[string]json.RawMessage
	for i, v := range []any{a, b} {
		j, err := json.Marshal(v)
		if err == nil {
			err = json.Unmarshal(j, &fields[i])
		}
		if err != nil {
			return nil, err
		}
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(fields[0])), func(k string) bool {
		return string(fields[0][k]) == string(fields[1][k])
	}), nil
}

// Rejudge judges the run in the directory dir again from its files and
// writes each observation to w as run.json has it and as it is now. It
// reports whether all are the same and give the recorded verdict: one
// without a saved input, or not in run.json, is not the same. A file that is
// missing, changed or not in run.json is an error, and then nothing is
// judged.
func Rejudge(w io.Writer, dir string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return false, err
	}
	var run struct {
		Files        []runjson.File
		Observations []Observation
		Verdict      runjson.Verdict
	}
	if err := json.Unmarshal(b, &run); err != nil {
		return false, err
	}
	if err := checkFiles(dir, run.Files); err != nil {
		return false, err
	}
	now := map[string]Observation{}
	for _, f := range run.Files {
		rejudge, ok := rejudges[string(f.Path)]
		if !ok {
			continue
		}
		obs, err := rejudge(dir, string(f.Path), run.Files)
		if err != nil {
			return false, err
		}
		for _, o := range obs {
			now[string(o.Kind)] = o
		}
	}
	same := len(run.Observations) > 0
	var out strings.Builder
	var rerun VariantRun
	for _, o := range run.Observations {
		n, ok := now[string(o.Kind)]
		switch {
		case !ok:
			n = o
			fmt.Fprintf(&out, "%s: %s recorded %s, no saved input\n", dir, o.Kind, o.Result)
		case n.Result != o.Result || !slices.Equal(n.Reasons, o.Reasons):
			ok = false
			fmt.Fprintf(&out, "%s: %s recorded %s, now %s %q\n", dir, o.Kind, o.Result, n.Result, n.Reasons)
		default:
			fmt.Fprintf(&out, "%s: %s recorded %s, the same now\n", dir, o.Kind, o.Result)
		}
		same = same && ok
		rerun.Observations = append(rerun.Observations, n)
	}
	for _, kind := range slices.Sorted(maps.Keys(now)) {
		if n := now[kind]; !slices.ContainsFunc(run.Observations, func(o Observation) bool { return o.Kind == n.Kind }) {
			same = false
			fmt.Fprintf(&out, "%s: %s not in run.json, now %s %q\n", dir, kind, n.Result, n.Reasons)
			rerun.Observations = append(rerun.Observations, n)
		}
	}
	if rerun.Judge(); rerun.Verdict.Value != run.Verdict.Value {
		same = false
		fmt.Fprintf(&out, "%s: verdict recorded %s, now %s\n", dir, run.Verdict.Value, rerun.Verdict.Value)
	}
	_, err = io.WriteString(w, out.String())
	return same, err
}

// checkFiles names each file in the run directory dir that files, those of
// its run.json, lacks or lists otherwise.
func checkFiles(dir string, files []runjson.File) error {
	rest, err := unlisted(dir, files)
	errs := []error{err}
	for _, path := range rest {
		errs = append(errs, fmt.Errorf("run.json does not list %s", path))
	}
	return errors.Join(append(errs, g0a.CheckFiles(dir, files)...)...)
}
