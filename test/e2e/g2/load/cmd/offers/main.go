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

// Command offers prints a line for each second from the first load call
// a relay answered to the last: the Unix second and how many calls of
// that second load.Offers counts in JOURNAL, the relay's gate journal,
// and LOG, its RTPengine log.
//
// Usage:
//
//	offers -prefix PREFIX JOURNAL LOG
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2/load"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("offers", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	prefix := fs.String("prefix", "", "the Call-ID prefix of the load calls")
	if fs.Parse(args) != nil || *prefix == "" || fs.NArg() != 2 {
		_, _ = fmt.Fprintln(stderr, "usage: offers -prefix PREFIX JOURNAL LOG")
		return 2
	}
	records, err := journal.Records(fs.Arg(0))
	log, lerr := os.ReadFile(fs.Arg(1))
	if err := errors.Join(err, lerr); err != nil {
		_, _ = fmt.Fprintf(stderr, "offers: %v\n", err)
		return 1
	}
	n, err := load.Offers(records, string(log), *prefix)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "offers: %v\n", err)
		return 1
	}
	if len(n) == 0 {
		return 0
	}
	seconds := slices.Sorted(maps.Keys(n))
	for s := seconds[0]; s <= seconds[len(seconds)-1]; s++ {
		_, _ = fmt.Fprintf(stdout, "%d %d\n", s, n[s])
	}
	return 0
}
