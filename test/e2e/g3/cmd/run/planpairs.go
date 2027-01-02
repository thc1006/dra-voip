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
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
)

// planPairs prints the flags and the order of twelve attempts of B01 or B02,
// in which each order of the variants comes equally often. The seeds are the
// first from -seed on that draw such orders.
func planPairs(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plan-pairs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	series := fs.Int("series", 1, "the first of the four series")
	seed := fs.Uint64("seed", 1, "the first seed to try")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	i := slices.IndexFunc(cases, func(c g3.Case) bool {
		return fs.NArg() == 1 && c.ID == fs.Arg(0) && (c.ID == "B01" || c.ID == "B02")
	})
	if i < 0 || *series < 1 || *seed < 1 {
		_, _ = fmt.Fprintln(stderr, "usage: run plan-pairs [-series=S -seed=SEED] B01|B02")
		return 2
	}
	var names []string
	orders := 1
	for n, v := range cases[i].OnLab().Variants {
		names = append(names, v.Name)
		orders *= n + 1
	}
	drawn := map[string]int{}
	for n, s := 0, *seed; n < 12; s++ {
		order := strings.Join(g1.Order(names, s), " ")
		// Every order comes once before any comes again. With seed 0, which
		// comes after the greatest one, the runner would draw a seed itself.
		if drawn[order] > n/orders || s == 0 {
			continue
		}
		drawn[order]++
		_, _ = fmt.Fprintf(stdout, "-purpose=formal -series=%d -attempt=%d -seed=%d %s: %s\n", *series+n/3, n%3+1, s, cases[i].ID, order)
		n++
	}
	return 0
}
