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

// Command pairs compares the arms of B01 or B02 over the attempts whose
// directories it is given, as g3.ReadPairs does, and writes the result as
// JSON. Each DIR is the case's directory in the evidence of one attempt.
// With -formal, only formal runs make a pair, and the attempts have to be
// different ones at one commit. It exits 1 when an attempt made no pair, and
// 2 when it compared nothing.
//
// Usage: pairs [-formal] DIR...
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g3"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pairs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	formal := fs.Bool("formal", false, "only formal runs make a pair")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: pairs [-formal] DIR...")
		return 2
	}
	pairs, err := g3.ReadPairs(fs.Args(), *formal)
	if err == nil {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(pairs)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	for _, p := range pairs {
		if len(p.Left) > 0 {
			return 1
		}
	}
	return 0
}
