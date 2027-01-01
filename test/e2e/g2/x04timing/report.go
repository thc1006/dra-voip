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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/x04"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// study is study.json in the evidence directory: what its runs share, and
// the series and seed of run 1.
type study struct {
	ID           string `json:"id"` // random, and in each receipt
	Commit       string `json:"commit"`
	LabBuild     string `json:"labBuild"`
	StageSHA256  string `json:"stageSHA256"` // of its SHA256SUMS
	RunnerSHA256 string `json:"runnerSHA256"`
	Series       int    `json:"series"`
	Seed         uint64 `json:"seed"`
}

// receipt is run-NN.json, written beside run-NN once g3run has ended: the
// study's ID, the error, if any, and the SHA-256 of each file that it left.
type receipt struct {
	Study string            `json:"study"`
	Error string            `json:"error,omitempty"`
	Files map[string]string `json:"files"`
}

// result is what the report has of a run. Excluded says why a run has no
// times.
type result struct {
	Run      int                  `json:"run"`
	Series   int                  `json:"series"`
	Seed     uint64               `json:"seed"`
	RunID    runjson.RunID        `json:"runID,omitempty"`
	Verdict  runjson.VerdictValue `json:"verdict,omitempty"`
	Excluded string               `json:"excluded,omitempty"`
	Times    *x04.Times           `json:"timesNS,omitempty"`
}

// hashes returns the SHA-256 of each file under dir, by its path there.
func hashes(dir string) (map[string]string, error) {
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		files[path], _, err = g0a.HashFile(filepath.Join(dir, path))
		return err
	})
	return files, err
}

// read returns run n of s in the evidence directory dir.
func (s study) read(dir string, n int) result {
	r := result{Run: n, Series: s.Series + n - 1, Seed: s.Seed + uint64(n-1)}
	t, err := s.times(dir, &r)
	if err != nil {
		r.Excluded = g0a.MaskText(dir, err.Error())
		return r
	}
	r.Times = &t
	return r
}

// times returns the times of run r of s, whose run ID and verdict it sets
// in r also when the run does not count.
func (s study) times(dir string, r *result) (x04.Times, error) {
	sub := runDir(dir, r.Run)
	if _, err := os.Stat(sub); errors.Is(err, fs.ErrNotExist) {
		return x04.Times{}, errors.New("not run")
	}
	dirRun := filepath.Join(sub, "X04", "main")
	var run g1.VariantRun
	errRun := g2.ReadJSON(dirRun, "run.json", &run)
	if errRun == nil && run.Verdict != nil {
		r.RunID, r.Verdict = run.RunID, run.Verdict.Value
	}
	var rec receipt
	if err := g2.ReadJSON(dir, filepath.Base(sub)+".json", &rec); err != nil {
		return x04.Times{}, fmt.Errorf("no receipt of the run's end: %w", err)
	}
	if rec.Error != "" {
		return x04.Times{}, errors.New(rec.Error)
	}
	if rec.Study != s.ID {
		return x04.Times{}, errors.New("the receipt is of another study")
	}
	files, err := hashes(sub)
	if err := errors.Join(errRun, err); err != nil {
		return x04.Times{}, err
	}
	if !maps.Equal(files, rec.Files) {
		return x04.Times{}, errors.New("a file is not as the run left it")
	}
	// A run of another commit, series or seed does not count.
	if string(run.Commits.Test) != s.Commit || run.Series != r.Series || run.Seed == nil || run.Seed.Value != r.Seed {
		return x04.Times{}, errors.New("run.json is of another run")
	}
	if r.Verdict != "PASS" {
		return x04.Times{}, fmt.Errorf("the run is %s", r.Verdict)
	}
	if !slices.ContainsFunc(run.Observations, func(o g1.Observation) bool { return o.Kind == "x04-netem" }) {
		return x04.Times{}, errors.New("the run had no netem")
	}
	return x04.ReadTimes(dirRun)
}
