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

// Command reusemeasure compares two builds of dra-voip-node by how long a
// block whose relay ended takes to be Available again, and the next relay
// on it to be a candidate in Kamailio.
//
// plan prints, as JSON, the runs of a study in the order to make them: 42
// pairs, each with one run of build A and one of build B. In 14 of the pairs
// each run restarts dra-voip-node, once, while the block is Cleaning or
// Cooling.
// In each group as many pairs start with A as with B.
//
// read prints what DIR shows: the time from the old relay's end, when
// RTPengine logged its shutdown, to Available, its parts, and the time from
// Available to the next candidate. All are in ns on the node's
// CLOCK_BOOTTIME, each as its least and its most. The last has the time
// between two reads in it. read refuses a run with a call in a sample, with
// a block that did not go through the states of a planned end, or with a
// gap in the node's log. Samples can miss a call: that there was none must
// come from the lab.
//
// Usage: reusemeasure plan SEED
//
//	reusemeasure read DIR
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

var errUsage = errors.New("usage: reusemeasure plan SEED | read DIR")

func main() {
	err := run(os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "reusemeasure:", err)
	}
	if errors.Is(err, errUsage) {
		os.Exit(2)
	}
	if err != nil {
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) != 2 {
		return errUsage
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	switch args[0] {
	case "plan":
		seed, err := strconv.ParseUint(args[1], 10, 64)
		if err != nil {
			return errUsage
		}
		return enc.Encode(plan(seed))
	case "read":
		r, err := read(args[1])
		if err != nil {
			return err
		}
		return enc.Encode(r)
	}
	return errUsage
}
