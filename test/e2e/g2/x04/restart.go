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
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// identityKinds are the first words of the lines of the driver's
// identity files.
var identityKinds = []string{"relay", "rtpengine", "gate"}

// RestartIdentity judges x04-a-restart-identity: relay A kept its
// voip-relay, RTPengine and gate socket while dra-voip-node on worker-a
// restarted in one boot, and A's epoch did not end or change to or from
// Draining. A changed item fails it. It is void without a second node
// process in that boot, a readable identity or a state.db after the
// restart, and until the relays' connections to the new process are
// judged.
func RestartIdentity(dir, variant string) (g1.Observation, error) {
	fails, voids := keptAcrossRestart(dir, "relay-a")
	f, v, err := epochKept(dir, variant)
	if err != nil {
		v = append(v, g0a.MaskText(dir, err.Error()))
	}
	fails, voids = append(fails, f...), append(voids, v...)
	voids = append(voids, "whether the relays connected to the new node process is not judged yet")
	return g1.NewObservation("x04-a-restart-identity", fails, voids), nil
}

// epochKept judges A's epoch in state-restarted.db, worker-a's state.db
// copied after the restart: not ended, and Draining only if variant
// drains A before.
func epochKept(dir, variant string) (fails, voids []string, err error) {
	steps, err := Steps(variant)
	if err != nil {
		return nil, nil, err
	}
	var h struct{ Old, OldEpoch string }
	if err := g2.ReadJSON(dir, "handover.json", &h); err != nil {
		return nil, nil, err
	}
	db := filepath.Join(dir, "state-restarted.db")
	b, err := os.ReadFile(db)
	if err != nil {
		return nil, nil, err
	}
	again, err := os.ReadFile(filepath.Join(dir, "state-restarted-again.db"))
	if err != nil {
		return nil, nil, err
	}
	if !bytes.Equal(b, again) {
		return nil, nil, errors.New("state-restarted.db changed while it was copied")
	}
	ep, err := readEpoch(db, h.OldEpoch)
	if err != nil {
		return nil, nil, err
	}
	drained := slices.Index(steps, "5") < slices.Index(steps, "8")
	switch draining := ep.Draining.Boottime != 0; {
	case ep.ClaimUID != h.Old:
		voids = append(voids, fmt.Sprintf("epoch %s is of claim %s, not of A's %s", h.OldEpoch, ep.ClaimUID, h.Old))
	case ep.End != "":
		fails = append(fails, fmt.Sprintf("A's epoch ended %q by the end of the restart", ep.End))
	case draining != drained:
		fails = append(fails, fmt.Sprintf("A's epoch after the restart: draining %t, want %t", draining, drained))
	}
	return fails, voids, nil
}

// BControl judges x04-b-control as RestartIdentity judges A, on relay B.
// It is void until the driver measures call b's gaps.
func BControl(dir string) (g1.Observation, error) {
	fails, voids := keptAcrossRestart(dir, "relay-b")
	voids = append(voids, "the driver does not measure call b's gaps yet")
	return g1.NewObservation("x04-b-control", fails, voids), nil
}

// keptAcrossRestart compares relay's identity before and after the
// restart that worker-a's record shows. Without the record a change still
// fails.
func keptAcrossRestart(dir, relay string) (fails, voids []string) {
	record, err := workerRecord(dir)
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	var procs []string
	for _, e := range record {
		if e.BootID != record[0].BootID {
			return nil, []string{fmt.Sprintf("worker-a's record has boots %s and %s", record[0].BootID, e.BootID)}
		}
		if !slices.Contains(procs, e.Process) {
			procs = append(procs, e.Process)
		}
	}
	if err == nil && len(procs) < 2 {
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
		return nil, voids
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
	return fails, voids
}
