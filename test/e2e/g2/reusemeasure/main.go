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
// watch writes the run directory DIR while another tool deletes the relay
// of a block, after watch printed ready, for a next relay that is Pending.
// It reads the cluster and the node's clock, with a second between two
// samples, and changes neither. It ends when the next relay is a candidate.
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
// compare reads STUDY/plan.json, which plan printed, and the runs in
// STUDY/NN-A and STUDY/NN-B. It prints each run, and the number of pairs and
// the medians of A, of B and of B minus A within a pair, for all pairs and
// for those with and without a restart. It prints no medians, and exits 1,
// when a run of the plan does not count, as leaving it out could favor a
// build, or when the second run of a pair did not follow the first: it must
// begin after it, in the same boot of the node, and end the relay that came
// in it. It names the directories that are not in the plan.
//
// Usage: reusemeasure plan SEED
//
//	reusemeasure watch -kubeconfig=FILE -ssh=DIR -addr=IP -node=NODE -block=BLOCK [-timeout=5m] DIR
//	reusemeasure read DIR
//	reusemeasure compare STUDY
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

var errUsage = errors.New("usage: reusemeasure plan SEED | watch -kubeconfig=FILE -ssh=DIR -addr=IP -node=NODE -block=BLOCK [-timeout=5m] DIR | read DIR | compare STUDY")

func main() {
	err := run(os.Args[1:], os.Stdout, os.Stderr)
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

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "watch" {
		return watchCommand(args[1:], stdout, stderr)
	}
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
	case "compare":
		c, err := compare(args[1])
		return errors.Join(enc.Encode(c), err)
	}
	return errUsage
}
