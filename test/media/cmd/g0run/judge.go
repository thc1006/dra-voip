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

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const judgeUsage = "usage: g0run judge -dir DIR -oracle FILE"

// judgeMain is g0run judge: it judges the G0a or G0b run in DIR by the
// oracle in FILE, which must be the one run.json names, as suite analyze
// judges a suite's runs, NAT items included, writes the result to run.json and
// prints the outcome. It exits 0 when the outcome holds, 1 when it does
// not or the run cannot be judged, and 2 for a usage error.
func judgeMain(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("judge", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir, file := f.String("dir", "", ""), f.String("oracle", "", "")
	if err := f.Parse(args); err != nil || *dir == "" || *file == "" || f.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, judgeUsage)
		return 2
	}
	p, sum, err := oracle.Load(*file)
	var r runjson.Run
	if err == nil {
		r, err = readRunJSON(*dir)
	}
	if err == nil && string(r.OracleSHA256) != sum {
		err = fmt.Errorf("%s has sha256 %s, but run.json names %s", *file, sum, r.OracleSHA256)
	}
	switch {
	case err != nil:
	case r.Environment == "g0b":
		_, err = analyzeG0b(*dir, p)
	default:
		_, err = analyzeG0a(*dir, p, nil)
	}
	if err == nil {
		r, err = readRunJSON(*dir)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run judge: %v\n", err)
		return 1
	}
	if r.Outcome == nil {
		_, _ = fmt.Fprintln(stderr, "g0run judge: the run was not judged")
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "%s %s %s: holds %t: %q\n", r.RunID, r.CaseID, r.Variant, r.Outcome.Holds, r.Outcome.Reasons)
	if !r.Outcome.Holds {
		return 1
	}
	return 0
}
