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

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
)

// judges are the judges of the cases, by the case's name on the command line.
var judges = map[string]func(dir, sha, env string) ([]g1.Observation, []string, error){
	"m06-hold": sip.ReadM06Hold, "m06-long": sip.ReadM06Long,
	"m08": sip.ReadM08, "m09": sip.ReadM09, "m13": sip.ReadM13, "m14": sip.ReadM14, "m19": sip.ReadM19,
	"m09-change": m09P2("change"), "m09-refused": m09P2("refused"), "m09-restart": m09P2("restart"),
	"ng13": sip.ReadNG13, "ng14": sip.ReadNG14, "ng15": sip.ReadNG15,
}

// m09P2 is the judge of M09's variant.
func m09P2(variant string) func(dir, sha, env string) ([]g1.Observation, []string, error) {
	return func(dir, sha, env string) ([]g1.Observation, []string, error) {
		return sip.ReadM09P2(dir, sha, env, variant)
	}
}

// judge is the judge subcommand of the package comment.
func judge(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("judge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sha := fs.String("oracle", "", "")
	env := fs.String("env", "", "")
	if fs.Parse(args) != nil || fs.NArg() != 2 || *sha == "" || *env == "" || judges[fs.Arg(0)] == nil {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	obs, notes, err := judges[fs.Arg(0)](fs.Arg(1), *sha, *env)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sipcase: judge: %v\n", err)
		return 1
	}
	return report(stdout, obs, notes)
}

// report prints each observation, its reasons and the notes, and returns
// 0 if every observation holds, 1 if not.
func report(w io.Writer, obs []g1.Observation, notes []string) int {
	code := 0
	for _, o := range obs {
		_, _ = fmt.Fprintf(w, "%s: %s\n", o.Kind, o.Result)
		for _, why := range o.Reasons {
			_, _ = fmt.Fprintf(w, "\t%s\n", why)
		}
		if o.Result != "holds" {
			code = 1
		}
	}
	for _, n := range notes {
		_, _ = fmt.Fprintf(w, "note: %s\n", n)
	}
	return code
}
