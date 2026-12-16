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
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var judges = map[string]func(dir string) ([]g1.Observation, error){
	"D03":     g3.D03,
	"D08":     g3.D08,
	"D12":     g3.D12,
	"D13":     g3.D13,
	"D14":     g3.D14,
	"F01":     g3.F01,
	"F04":     g3.F04,
	"UPGRADE": g3.JudgeUpgrade,
	"X03":     g3.X03,
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || judges[args[0]] == nil {
		_, _ = fmt.Fprintln(stderr, "usage: judge CASE DIR")
		return 2
	}
	obs, err := judges[args[0]](args[1])
	if err != nil {
		// A missing or unreadable file leaves nothing to judge.
		kind := strings.ToLower(args[0]) + "-evidence"
		obs = []g1.Observation{{Kind: kind, Result: "void", Reasons: []runjson.Reason{runjson.Reason("observation-requirement/" + kind + ": " + err.Error())}}}
	}
	r := g1.VariantRun{}
	r.Observations = obs
	r.Judge()
	b, err := json.MarshalIndent(struct {
		Case         string           `json:"case"`
		Observations []g1.Observation `json:"observations"`
		Verdict      *runjson.Verdict `json:"verdict"`
	}{args[0], obs, r.Verdict}, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(args[1], "verdict.json"), append(b, '\n'), 0o644)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	_, _ = fmt.Fprintf(stdout, "%s: %s %q\n", args[0], r.Verdict.Value, r.Verdict.Reasons)
	if r.Verdict.Value != "PASS" {
		return 1
	}
	return 0
}
