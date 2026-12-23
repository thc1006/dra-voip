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

// Command m05 judges a run of case M05 from the files its driver left in
// a directory: it writes the observations and the verdict to verdict.json
// there and exits 1 unless the run is PASS.
//
// Usage: m05 DIR
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/m05"
)

func main() { os.Exit(run(os.Args[1:], m05.Judge, os.Stdout, os.Stderr)) }

func run(args []string, judge func(dir string) ([]g1.Observation, error), stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: m05 DIR")
		return 2
	}
	var r g1.VariantRun
	if err := r.JudgeFiles("M05", args[0], args[0], judge); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	_, _ = fmt.Fprintf(stdout, "M05: %s %q\n", r.Verdict.Value, r.Verdict.Reasons)
	if r.Verdict.Value != "PASS" {
		return 1
	}
	return 0
}
