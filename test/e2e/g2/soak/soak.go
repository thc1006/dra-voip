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

// Package soak judges a run of soak.sh, which places calls on a kind
// cluster while it restarts, drains and pauses parts of it.
package soak

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Judge judges the run that soak.sh left in dir, one observation for each
// thing that no fault may break.
func Judge(dir string) []g1.Observation {
	return []g1.Observation{
		observe("soak-one-owner", dir, oneOwner),
		observe("soak-stale-refused", dir, staleRefused),
		observe("soak-calls", dir, calls),
		observe("soak-drains", dir, drains),
		observe("soak-quarantines", dir, quarantines),
		observe("soak-additions", dir, additions),
		observe("soak-leaks", dir, leaks),
		observe("soak-settled", dir, settled),
	}
}

// findings are what a check found wrong, and what it could not judge.
type findings struct{ fails, voids []string }

func (f *findings) failf(format string, args ...any) {
	f.fails = append(f.fails, fmt.Sprintf(format, args...))
}

func (f *findings) voidf(format string, args ...any) {
	f.voids = append(f.voids, fmt.Sprintf(format, args...))
}

func observe(kind, dir string, check func(string, *findings)) g1.Observation {
	var f findings
	check(dir, &f)
	return g1.NewObservation(kind, f.fails, f.voids)
}

// round is a line of rounds.jsonl: a fault, when its round began and when
// the fault was in place.
type round struct {
	Fault  string    `json:"fault"`
	Start  time.Time `json:"start"`
	Struck time.Time `json:"struck"`
}

// readLines returns the JSON values of dir's file name, one a line, and
// those before a line that does not parse with the error.
func readLines[T any](dir, name string) ([]T, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []T
	for d := json.NewDecoder(f); ; {
		var v T
		if err := d.Decode(&v); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return out, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, v)
	}
}

// settled checks that the driver's waits for the cluster all ended in time.
func settled(dir string, f *findings) {
	rounds, err := readLines[round](dir, "rounds.jsonl")
	if err != nil || len(rounds) == 0 {
		f.voidf("%d rounds: %v", len(rounds), err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "stuck.txt"))
	if err != nil {
		f.voidf("%v", err)
	}
	for l := range bytes.Lines(b) {
		f.failf("%s", bytes.TrimSpace(l))
	}
}
