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

package x04

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Records judges x04-records: the driver's steps.txt, a line "TIME row
// STEP" before each step and "TIME done" after the last, has the steps of
// variant in order and then done. Any other order voids it.
func Records(dir, variant string) (g1.Observation, error) {
	want, err := Steps(variant)
	if err != nil {
		return g1.Observation{}, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "steps.txt"))
	if err != nil {
		return g1.Observation{}, err
	}
	var got []string
	for l := range strings.Lines(string(b)) {
		switch f := strings.Fields(l); {
		case len(f) == 3 && f[1] == "row":
			got = append(got, f[2])
		case len(f) == 2 && f[1] == "done":
			got = append(got, "done")
		}
	}
	var voids []string
	if want = append(want, "done"); !slices.Equal(got, want) {
		voids = append(voids, fmt.Sprintf("steps.txt has steps %v, want %v", got, want))
	}
	return g1.NewObservation("x04-records", nil, voids), nil
}
