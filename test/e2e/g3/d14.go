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

// Package g3 judges the G3 checks that run on kind, from the files their
// scripts write.
package g3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// staleReasons are the reasons of reconcile rows 10 and 13.
var staleReasons = []string{"DuplicateIdentity", "LocalStateStale"}

// StaleReason judges d14-stale-reason: each block of node's record has a
// BlockQuarantine that before did not list, and each such one is for row
// 10 or 13.
func StaleReason(node string, blocks []string, before, after []v1alpha1.BlockQuarantine) g1.Observation {
	if len(blocks) == 0 {
		return g1.NewObservation("d14-stale-reason", nil, []string{"the record has no blocks"})
	}
	old := map[string]bool{}
	for _, q := range before {
		old[q.Name] = true
	}
	var fails []string
	for _, b := range blocks {
		found := false
		for _, q := range after {
			if old[q.Name] || q.Spec.Node != node || q.Spec.Block != b {
				continue
			}
			found = true
			if !slices.Contains(staleReasons, q.Spec.Reason) {
				fails = append(fails, fmt.Sprintf("BlockQuarantine %s of %s has reason %q", q.Name, b, q.Spec.Reason))
			}
		}
		if !found {
			fails = append(fails, fmt.Sprintf("%s on %s has no new BlockQuarantine", b, node))
		}
	}
	return g1.NewObservation("d14-stale-reason", fails, nil)
}

// memoryPoints are the fault points D14's memory variants pause at.
var memoryPoints = map[string]string{
	"memory-after-witness":   fault.PrepareAfterWitness,
	"memory-after-base-read": fault.PrepareAfterBaseRead,
	"memory-after-cas":       fault.PrepareAfterCAS,
}

// Reverted is what a memory variant of D14 saw: its variant, the fault
// point the paused Prepare waits at and the lines of fault-hits.log after
// the revert, the snapshot and revert steps, the record's generation at
// the snapshot and before the revert, relay-2's Pod before the revert,
// the containers of relay-1 that crictl listed on the worker after it,
// the UID of relay-1's claim, which is the paused one, and dra-voip-node's
// event record just before the snapshot and at the end.
type Reverted struct {
	Variant, Point   string
	Hits             []string
	Snapshot, Revert labctl.WorkerStep
	Generations      [2]int64
	Relay2           corev1.Pod
	Relay1           string
	Paused           string
	Before, Record   []events.Event
}

// D14Precondition judges d14-precondition: the paused Prepare hit its
// point before the memory snapshot, the revert went back to that
// snapshot, the record's generation moved on between them, relay-2 was
// Ready before the revert, and relay-1 did not run after it.
func D14Precondition(m Reverted) g1.Observation {
	var voids []string
	if !slices.Contains(m.Hits, m.Point+" pause") {
		voids = append(voids, "fault point "+m.Point+" was not hit before the snapshot")
	}
	if m.Snapshot.State != "running" || m.Revert.Op != "revert" || m.Revert.Name != m.Snapshot.Name {
		voids = append(voids, fmt.Sprintf("snapshot %s taken %q, revert to %q", m.Snapshot.Name, m.Snapshot.State, m.Revert.Name))
	}
	if m.Generations[1] <= m.Generations[0] {
		voids = append(voids, fmt.Sprintf("the record's generation went from %d to %d, not on", m.Generations[0], m.Generations[1]))
	}
	if !slices.ContainsFunc(m.Relay2.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	}) {
		voids = append(voids, "relay-2 was not Ready before the revert")
	}
	if m.Relay1 != "" {
		voids = append(voids, "relay-1 runs on the worker after the revert: "+m.Relay1)
	}
	return g1.NewObservation("d14-precondition", nil, voids)
}

// NoNewGrant judges d14-no-new-grant: after the snapshot, as the record
// just before it ends, and until the first Quarantined block-state, no
// Prepare gives a CDI ID and no AuthorizeStart is granted. In
// memory-after-cas the paused Prepare's CAS took effect before the
// snapshot, so its first result may carry one. In memory-after-base-read
// it sends its CAS on the old base after the snapshot: no Grant CAS may
// take effect then, and the run is void unless one was refused with a
// conflict. Any other error shows no refusal.
func NoNewGrant(m Reverted) g1.Observation {
	var voids, fails []string
	from := -1
	if n := len(m.Before); n > 0 {
		last := m.Before[n-1]
		from = slices.IndexFunc(m.Record, func(e events.Event) bool { return e.Process == last.Process && e.Seq == last.Seq })
	}
	if from < 0 {
		voids = append(voids, "the record at the end does not hold the last event before the snapshot")
	}
	if m.Variant == "memory-after-base-read" {
		refused := false
		for _, e := range m.Record[from+1:] {
			var d struct {
				Kind         string
				OK, Conflict bool
			}
			if e.Kind != "cas" || json.Unmarshal(e.Data, &d) != nil || d.Kind != "Grant" {
				continue
			}
			if d.OK {
				fails = append(fails, fmt.Sprintf("a Grant CAS took effect in event %d", e.Seq))
			}
			refused = refused || d.Conflict
		}
		// A Prepare that resumes too late abandons its intent and sends no CAS.
		if !refused {
			voids = append(voids, "no Grant CAS was refused with a conflict after the snapshot")
		}
	}
	resumed := m.Variant == "memory-after-cas"
	for _, e := range m.Record[from+1:] {
		var d struct{ Claim, CDIID, Result, To string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "block-state" && d.To == "Quarantined":
			return g1.NewObservation("d14-no-new-grant", fails, voids)
		case e.Kind == "prepare-result" && d.CDIID != "" && resumed && d.Claim == m.Paused:
			resumed = false
		case e.Kind == "prepare-result" && d.CDIID != "":
			fails = append(fails, fmt.Sprintf("claim %s was prepared in event %d", d.Claim, e.Seq))
		case e.Kind == "authorize-result" && d.Result == "OK":
			fails = append(fails, fmt.Sprintf("claim %s was authorized in event %d", d.Claim, e.Seq))
		}
	}
	return g1.NewObservation("d14-no-new-grant", fails, voids)
}

// Placement judges d14-placement: nodes, those of voip-controller's Pods,
// are recorded and none is vm, the VM the snapshot and the revert act on.
func Placement(nodes []string, vm string) g1.Observation {
	var voids []string
	switch {
	case len(nodes) == 0:
		voids = append(voids, "no node of voip-controller was recorded before the snapshot")
	case slices.Contains(nodes, vm):
		voids = append(voids, "voip-controller ran on "+vm+", the VM of the snapshot")
	}
	return g1.NewObservation("d14-placement", nil, voids)
}

// reverted reads what a memory variant of D14 left in dir.
func reverted(dir string, m *Reverted) error {
	var paused resourceapi.ResourceClaim
	for name, v := range map[string]any{"snapshot.json": &m.Snapshot, "revert.json": &m.Revert, "relay-2.json": &m.Relay2,
		"relay-1-claim.json": &paused} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return err
		}
	}
	m.Paused = string(paused.UID)
	hits, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	if err != nil {
		return err
	}
	for l := range strings.Lines(string(hits)) {
		m.Hits = append(m.Hits, strings.TrimSuffix(l, "\n"))
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-before-snapshot.log"))
	if err != nil {
		return err
	}
	m.Before, err = g1.ReadEvents(bytes.NewReader(log))
	return err
}

// D14 judges the run of test/e2e/g3/d14.sh, or of a lab variant, in dir
// with D07's checks of the node's return and StaleReason; a lab variant
// first by Placement, and by Placement alone when it is void.
func D14(dir string) ([]g1.Observation, error) {
	variant := "before-grant"
	if b, err := os.ReadFile(filepath.Join(dir, "variant")); err == nil {
		variant = strings.TrimSpace(string(b))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	point, memory := memoryPoints[variant]
	if !memory && variant != "before-grant" && variant != "disk" {
		return nil, fmt.Errorf("variant %q", variant)
	}
	var obs []g1.Observation
	if variant != "before-grant" {
		var snapshot labctl.WorkerStep
		if err := readJSON(filepath.Join(dir, "snapshot.json"), &snapshot); err != nil {
			return nil, err
		}
		nodes, err := os.ReadFile(filepath.Join(dir, "controller-node.txt"))
		if err != nil {
			return nil, err
		}
		// A run that Placement voids may lack the files below.
		p := Placement(strings.Fields(string(nodes)), snapshot.VM)
		if p.Result == "void" {
			return []g1.Observation{p}, nil
		}
		obs = append(obs, p)
	}
	var copied, granted, after v1alpha1.EndpointOwnership
	var epochs v1alpha1.RelayEpochList
	var before, quarantines v1alpha1.BlockQuarantineList
	var relay corev1.Pod
	for name, v := range map[string]any{"eo-copy.json": &copied, "eo-granted.json": &granted, "eo-after.json": &after,
		"relayepochs-copy.json": &epochs, "blockquarantines-before.json": &before,
		"blockquarantines-after.json": &quarantines, "relay-1-after.json": &relay} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return nil, err
		}
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
	if err != nil {
		return nil, err
	}
	if len(granted.Spec.Owners) == 0 {
		return nil, errors.New("eo-granted.json: the record has no owner")
	}
	node := granted.Spec.Owners[len(granted.Spec.Owners)-1].NodeName
	// On the lab relay-1 does not run on the reverted VM, so nothing kills it.
	r := g1.Recovery{Node: node, Kill: variant == "before-grant", Conflicts: [2]int{len(granted.Status.Conflicts), len(after.Status.Conflicts)}}
	for _, b := range granted.Spec.Blocks {
		r.Blocks = append(r.Blocks, b.Name)
	}
	var relay1 []byte
	if variant != "before-grant" {
		if relay1, err = os.ReadFile(filepath.Join(dir, "relay-1-crictl.txt")); err != nil {
			return nil, err
		}
	}
	switch {
	case len(epochs.Items) > 0:
		r.Setup = fmt.Sprintf("the copy was taken with %d RelayEpochs", len(epochs.Items))
	case granted.Status.Generation <= copied.Status.Generation:
		r.Setup = fmt.Sprintf("the record's generation went from %d to %d, not on", copied.Status.Generation, granted.Status.Generation)
	case len(bytes.TrimSpace(relay1)) > 0:
		r.Setup = "relay-1 runs on the worker after the revert: " + string(bytes.TrimSpace(relay1))
	}
	_, err = os.Stat(filepath.Join(dir, "node-back"))
	r.Restarted = err == nil
	if r.Record, err = g1.ReadEvents(bytes.NewReader(log)); err != nil {
		return nil, err
	}
	if r.Slices, err = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	r.Whole = err == nil
	r.Quarantines = quarantines.Items
	r.Killed, r.Relay = g1.Killed(relay)
	stale := StaleReason(node, r.Blocks, before.Items, quarantines.Items)
	if !memory {
		return append(obs, g1.Away(r), g1.FailClosed(r), stale), nil
	}
	m := Reverted{Variant: variant, Point: point, Generations: [2]int64{copied.Status.Generation, granted.Status.Generation},
		Relay1: string(bytes.TrimSpace(relay1)), Record: r.Record}
	if err := reverted(dir, &m); err != nil {
		return nil, err
	}
	return append(obs, D14Precondition(m), g1.FailClosed(r), stale, NoNewGrant(m)), nil
}
