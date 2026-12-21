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
	"maps"
	"os"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2/load"
)

func main() {
	prefix := flag.String("prefix", "", "the Call-ID prefix of the load calls")
	flag.Parse()
	if *prefix == "" || flag.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: offers -prefix PREFIX JOURNAL LOG")
		os.Exit(2)
	}
	records, err := journal.Records(flag.Arg(0))
	log, lerr := os.ReadFile(flag.Arg(1))
	if err := errors.Join(err, lerr); err != nil {
		fmt.Fprintf(os.Stderr, "offers: %v\n", err)
		os.Exit(1)
	}
	n, err := load.Offers(records, string(log), *prefix)
	if err != nil {
		fmt.Fprintf(os.Stderr, "offers: %v\n", err)
		os.Exit(1)
	}
	if len(n) == 0 {
		return
	}
	seconds := slices.Sorted(maps.Keys(n))
	for s := seconds[0]; s <= seconds[len(seconds)-1]; s++ {
		fmt.Printf("%d %d\n", s, n[s])
	}
}
