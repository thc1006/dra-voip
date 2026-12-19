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

// Command judge judges a G3 check that a script of test/e2e/g3, or for
// D08 hack/demo/handover.sh, ran on kind, from the files in the
// script's directory. It writes the
// observations and the verdict to verdict.json there, and exits 1 unless
// the run is PASS.
//
// Usage: judge CASE DIR
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || g3.Judges[args[0]] == nil {
		_, _ = fmt.Fprintln(stderr, "usage: judge CASE DIR")
		return 2
	}
	var r g1.VariantRun
	if err := r.JudgeFiles(args[0], args[1], args[1], g3.Judges[args[0]]); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	_, _ = fmt.Fprintf(stdout, "%s: %s %q\n", args[0], r.Verdict.Value, r.Verdict.Reasons)
	if r.Verdict.Value != "PASS" {
		return 1
	}
	return 0
}
