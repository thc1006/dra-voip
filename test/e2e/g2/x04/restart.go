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

package x04

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// identityKinds are the first words of the lines of the driver's
// identity files.
var identityKinds = []string{"relay", "rtpengine", "gate"}

// RestartIdentity judges x04-a-restart-identity: relay A kept its
// voip-relay, RTPengine and gate socket while dra-voip-node on worker-a
// restarted in one boot. A changed item fails it. It is void without a
// second node process in that boot or a readable identity, and until the
// driver records the relays reconnecting and A's epoch's state.
func RestartIdentity(dir string) (g1.Observation, error) {
	fails, voids, err := keptAcrossRestart(dir, "relay-a")
	if err != nil {
		return g1.Observation{}, err
	}
	voids = append(voids, "the driver does not record yet that the relays reconnected to the new node process, or A's epoch's state")
	return g1.NewObservation("x04-a-restart-identity", fails, voids), nil
}

// BControl judges x04-b-control as RestartIdentity judges A, on relay B.
// It is void until the driver measures call b's gaps.
func BControl(dir string) (g1.Observation, error) {
	fails, voids, err := keptAcrossRestart(dir, "relay-b")
	if err != nil {
		return g1.Observation{}, err
	}
	voids = append(voids, "the driver does not measure call b's gaps yet")
	return g1.NewObservation("x04-b-control", fails, voids), nil
}

// keptAcrossRestart compares relay's identity before and after the
// restart that worker-a's record shows.
func keptAcrossRestart(dir, relay string) (fails, voids []string, err error) {
	record, err := workerRecord(dir)
	if err != nil {
		return nil, nil, err
	}
	var procs []string
	for _, e := range record {
		if e.BootID != record[0].BootID {
			return nil, []string{fmt.Sprintf("worker-a's record has boots %s and %s", record[0].BootID, e.BootID)}, nil
		}
		if !slices.Contains(procs, e.Process) {
			procs = append(procs, e.Process)
		}
	}
	if len(procs) < 2 {
		voids = append(voids, fmt.Sprintf("worker-a's record has %d node processes, so the node did not restart", len(procs)))
	}
	var lines [2][]string
	for i, when := range []string{"before", "after"} {
		name := "identity-" + when + "-" + relay + ".txt"
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			voids = append(voids, fmt.Sprintf("no %s: the driver could not read %s's identity", name, relay))
			continue
		}
		lines[i] = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
	if lines[0] == nil || lines[1] == nil {
		return nil, voids, nil
	}
	for _, k := range identityKinds {
		n := 0
		for _, l := range lines[0] {
			if strings.HasPrefix(l, k+" ") {
				n++
			}
		}
		if n != 1 {
			voids = append(voids, fmt.Sprintf("%d %s lines in %s's identity before the restart", n, k, relay))
		}
	}
	if !slices.Equal(lines[0], lines[1]) {
		fails = append(fails, fmt.Sprintf("%s was %q before the restart and %q after", relay, lines[0], lines[1]))
	}
	return fails, voids, nil
}
