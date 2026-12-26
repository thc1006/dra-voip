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
// D08 hack/demo/handover.sh, ran on kind, from the files in its directory.
// It also judges a run of the G3 runner again; see g3.Rejudge. It writes
// the observations and the verdict to verdict.json there, and exits 1 for a
// verdict other than PASS and 2 when it did not judge the run. It judges a
// directory that has a verdict.json only with -overwrite.
//
// Usage: judge [-overwrite] CASE DIR
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/e2e/g3"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("judge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	overwrite := fs.Bool("overwrite", false, "replace DIR's verdict.json")
	if err := fs.Parse(args); err != nil || fs.NArg() != 2 {
		_, _ = fmt.Fprintln(stderr, "usage: judge [-overwrite] CASE DIR")
		return 2
	}
	caseID, dir := fs.Arg(0), fs.Arg(1)
	if g3.Judges[caseID] == nil {
		_, _ = fmt.Fprintf(stderr, "%s was not judged: no judge for case %q\n", dir, caseID)
		return 2
	}
	verdict := filepath.Join(dir, "verdict.json")
	if _, err := os.Lstat(verdict); err == nil && !*overwrite {
		_, _ = fmt.Fprintf(stderr, "judge: %s exists; judge a copy of the directory without it, or replace it with -overwrite\n", verdict)
		return 2
	}
	r, err := g3.Rejudge(caseID, dir)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	_, _ = fmt.Fprintf(stdout, "%s: %s %q\n", caseID, r.Verdict.Value, r.Verdict.Reasons)
	if r.Verdict.Value != "PASS" {
		return 1
	}
	return 0
}
