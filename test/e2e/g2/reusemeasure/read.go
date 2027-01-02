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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// result is what a run's directory says of its reuse.
type result struct {
	target
	BootID        string `json:"bootID"`
	OldClaim      string `json:"oldClaim"`
	NextClaim     string `json:"nextClaim"`
	CandidateFrom int64  `json:"candidateFrom"`
	CandidateTo   int64  `json:"candidateTo"`
}

// read returns the result of the run in dir.
func read(dir string) (result, error) {
	var r result
	if err := g2.ReadJSON(dir, "target.json", &r.target); err != nil {
		return r, err
	}
	samples, err := readSamples(filepath.Join(dir, "samples.jsonl"))
	if err != nil {
		return r, err
	}
	s, err := r.swap(samples)
	if err != nil {
		return r, err
	}
	r.BootID, r.OldClaim, r.NextClaim = s.To.BootID, s.Old.Spec.ClaimUID, s.Next.Spec.ClaimUID
	r.CandidateFrom, r.CandidateTo = s.From.Boottime, s.To.Boottime
	return r, nil
}

func readSamples(file string) ([]sample, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var samples []sample
	for dec := json.NewDecoder(f); ; {
		var s sample
		if err := dec.Decode(&s); errors.Is(err, io.EOF) {
			return samples, nil
		} else if err != nil {
			return nil, fmt.Errorf("sample %d: %w", len(samples)+1, err)
		}
		samples = append(samples, s)
	}
}
