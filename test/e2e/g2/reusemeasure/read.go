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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// result is what a run's directory says of its reuse. Begin and End are
// times on the node's CLOCK_BOOTTIME.
type result struct {
	target
	BootID    string            `json:"bootID"`
	OldClaim  string            `json:"oldClaim"`
	NextClaim string            `json:"nextClaim"`
	Begin     int64             `json:"begin"`
	End       int64             `json:"end"`
	ImageID   string            `json:"imageID"`
	Restarts  int               `json:"restarts"`
	Intervals map[string]bounds `json:"intervalsNS"`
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
	r.Begin, r.End = s.Begin.Boottime, s.To.Boottime
	nodeLog, err := readLogs(dir, "node-*.log")
	if err != nil {
		return r, err
	}
	relayLog, err := readLogs(dir, "relay.log")
	if err != nil {
		return r, err
	}
	if r.Intervals, r.Restarts, err = r.times(s, nodeLog, relayLog); err != nil {
		return r, err
	}
	containers := map[string]bool{}
	for i, s := range samples {
		for _, d := range s.Drivers {
			if r.ImageID == "" {
				r.ImageID = d.ImageID
			}
			if d.ImageID != r.ImageID || d.ImageID == "" {
				return r, fmt.Errorf("sample %d has dra-voip-node of image %q, not %q", i+1, d.ImageID, r.ImageID)
			}
			if d.RestartCount != 0 {
				return r, fmt.Errorf("sample %d has dra-voip-node started again %d times in its Pod", i+1, d.RestartCount)
			}
			containers[d.ContainerID] = true
		}
	}
	if len(containers) != r.Restarts+1 {
		return r, fmt.Errorf("%d containers of dra-voip-node in the samples, but %d restarts in its log", len(containers), r.Restarts)
	}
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

// readLogs joins the logs in dir that match pattern. A last line without
// its end is left out: the log was still being written.
func readLogs(dir, pattern string) ([]byte, error) {
	files, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return nil, err
	}
	var all []byte
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		all = append(all, b[:bytes.LastIndexByte(b, '\n')+1]...)
	}
	return all, nil
}
