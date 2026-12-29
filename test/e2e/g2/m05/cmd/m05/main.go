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
// there and exits 1 unless the run is PASS. The approved oracle whose
// SHA-256 is -oracle bounds the relay's transit in environment -env.
//
// Usage: m05 -oracle SHA256 -env ENV DIR
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/m05"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

func main() { os.Exit(run(os.Args[1:], m05.Judge, os.Stdout, os.Stderr)) }

func run(args []string, judge func(string, oracle.Batch) ([]g1.Observation, error), stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("m05", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sha, env := fs.String("oracle", "", ""), fs.String("env", "", "")
	if fs.Parse(args) != nil || fs.NArg() != 1 || *sha == "" || *env == "" {
		_, _ = fmt.Fprintln(stderr, "usage: m05 -oracle SHA256 -env ENV DIR")
		return 2
	}
	p, err := oracle.LoadByHash(*sha)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	b, err := p.Batch(*env)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	var r g1.VariantRun
	dir := fs.Arg(0)
	if err := r.JudgeFiles("M05", dir, dir, func(dir string) ([]g1.Observation, error) { return judge(dir, b) }); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	_, _ = fmt.Fprintf(stdout, "M05: %s %q\n", r.Verdict.Value, r.Verdict.Reasons)
	if r.Verdict.Value != "PASS" {
		return 1
	}
	return 0
}
