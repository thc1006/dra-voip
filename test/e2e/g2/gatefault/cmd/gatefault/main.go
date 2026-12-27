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

// Command gatefault prints the faults.json that arms a gate fault case's
// relay, and judges the case's run from the files its driver left in a
// directory: it writes the observations and the verdict to verdict.json
// there and exits 1 unless the run is PASS.
//
// Usage: gatefault faults CASE | gatefault judge CASE DIR
//
// CASE is a case ID, or case/variant for a variant with its own faults
// and judge: M17/before-child, and NG11/delete-delay, NG11/early and
// NG11/tombstone.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/e2e/g2/ng11"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// judges are those of cases whose packages use gatefault.
var judges = map[string]func(dir string) ([]g1.Observation, error){
	"NG11/delete-delay": ng11.DeleteDelay,
	"NG11/early":        ng11.Early,
	"NG11/tombstone":    ng11.Tombstone,
}

func judgeOf(id string) func(dir string) ([]g1.Observation, error) {
	if j := judges[id]; j != nil {
		return j
	}
	return gatefault.Judges[id]
}

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 2 && args[0] == "faults":
		b, err := gatefault.Faults(args[1])
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		_, _ = fmt.Fprintf(stdout, "%s\n", b)
		return 0
	case len(args) == 3 && args[0] == "judge" && judgeOf(args[1]) != nil:
		var r g1.VariantRun
		if err := r.JudgeFiles(args[1], args[2], args[2], judgeOf(args[1])); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		_, _ = fmt.Fprintf(stdout, "%s: %s %q\n", args[1], r.Verdict.Value, r.Verdict.Reasons)
		if r.Verdict.Value != "PASS" {
			return 1
		}
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "usage: gatefault faults CASE | gatefault judge CASE DIR")
	return 2
}
