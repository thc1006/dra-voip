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
	"fmt"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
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
