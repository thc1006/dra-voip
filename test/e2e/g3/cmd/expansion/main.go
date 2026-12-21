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

// Command expansion writes as JSON when the watches of a G3 run got each
// step of adding Relay NAME (g3.Expansion), from the watch files in DIR.
// With -kubevoip, NAME is a KubeVoIP MediaRelay and the step is adding
// its replica REPLICA.
//
// Usage: expansion [-kubevoip REPLICA] DIR NAME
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
	fs := flag.NewFlagSet("expansion", flag.ContinueOnError)
	fs.SetOutput(stderr)
	replica := fs.Int("kubevoip", 0, "the KubeVoIP replica added")
	err := fs.Parse(args)
	kubevoip := false
	fs.Visit(func(*flag.Flag) { kubevoip = true }) // -kubevoip is the only flag
	if err != nil || fs.NArg() != 2 || kubevoip && *replica < 0 {
		_, _ = fmt.Fprintln(stderr, "usage: expansion [-kubevoip REPLICA] DIR NAME")
		return 2
	}
	var e g3.Expansion
	if kubevoip {
		e, err = g3.ReadKubeVoIPExpansion(fs.Arg(0), fs.Arg(1), *replica)
	} else {
		e, err = g3.ReadExpansion(fs.Arg(0), fs.Arg(1))
	}
	if err == nil {
		err = json.NewEncoder(stdout).Encode(e)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
