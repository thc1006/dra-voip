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

package soak

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// nodeRecord is the events of a worker's dra-voip-node, and whether the log
// that was read at the end of the run is cut.
type nodeRecord struct {
	events []events.Event
	cut    bool
}

// nodeRecords returns the record of each worker, by node, from the logs
// node-logs/NODE.N.log, followed, and node-logs/NODE.last.log, read at the
// end. The last repeats events.
func nodeRecords(dir string, f *findings) map[string]nodeRecord {
	files, _ := filepath.Glob(filepath.Join(dir, "node-logs", "*.*.log"))
	out := map[string]nodeRecord{}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			f.voidf("%v", err)
			continue
		}
		read, err := g1.ReadEvents(bytes.NewReader(b))
		name := filepath.Base(file)
		node, _, _ := strings.Cut(name, ".")
		r := out[node]
		r.events = append(r.events, read...)
		// A followed log may be cut, and the next one has the rest.
		if err != nil && strings.HasSuffix(name, ".last.log") {
			f.voidf("%s: %v", name, err)
			r.cut = true
		}
		out[node] = r
	}
	if len(out) == 0 {
		f.voidf("no log of dra-voip-node")
	}
	for node, r := range out {
		record := r.events
		slices.SortFunc(record, func(a, b events.Event) int {
			return cmp.Or(cmp.Compare(a.Boottime, b.Boottime), cmp.Compare(a.Process, b.Process), cmp.Compare(a.Seq, b.Seq))
		})
		record = slices.CompactFunc(record, func(a, b events.Event) bool { return a.Process == b.Process && a.Seq == b.Seq })
		out[node] = nodeRecord{record, r.cut}
		if _, lost := g1.Whole(record); lost != "" {
			f.voidf("the record of %s: %s", node, lost)
		}
	}
	return out
}

// blockEvent is the data of a block-state or an epoch-ready event.
type blockEvent struct{ Block, From, To, Claim, Epoch string }

// recorded returns the RelayEpochs, by name, whose node's record has their
// start and, after a planned end, their drain, and voids f for the others.
// One that never was ready to register voids f only by a planned end.
func recorded(dir string, records map[string]nodeRecord, f *findings) map[string]bool {
	epochs, _ := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "epochs-watch.json")) // each caller reads the error
	ready, last := map[string]bool{}, map[string]v1alpha1.RelayEpoch{}
	for _, re := range epochs {
		last[re.Name] = re
		ready[re.Name] = ready[re.Name] || re.Status.Node.Phase == "Registrable" || re.Status.Node.Phase == "DrainComplete"
	}
	out := map[string]bool{}
	for name, re := range last {
		record := records[re.Spec.Node].events
		started := slices.ContainsFunc(record, func(e events.Event) bool {
			var d blockEvent
			return e.Kind == "epoch-ready" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == re.Spec.Epoch
		})
		switch {
		case !ready[name] && re.Status.Node.EndReason == "PlannedEnd":
			f.voidf("the watch does not show RelayEpoch %s ready to register", name)
		case !ready[name]:
		case !started:
			f.voidf("the record of %s has no start of epoch %s", re.Spec.Node, re.Spec.Epoch)
		case re.Status.Node.EndReason == "PlannedEnd" && g2.Moved(re, record, "Draining", "Cleaning").IsZero():
			f.voidf("the record of %s has no drain of epoch %s", re.Spec.Node, re.Spec.Epoch)
		default:
			out[name] = true
		}
	}
	return out
}

// live reports whether a relay in phase may carry calls.
func live(phase string) bool {
	return slices.Contains([]string{"Starting", "Serving", "Registrable", "Draining"}, phase)
}

// owns reports whether a relay in phase still has its block: after its drain
// or a quarantine its process may run until the epoch is Ended.
func owns(phase string) bool {
	return live(phase) || phase == "DrainComplete" || phase == "Quarantined"
}

// oneOwner checks that no block had two owners at once, in the claims'
// allocations, in the RelayEpochs and in what the nodes granted.
func oneOwner(dir string, f *findings) {
	if _, err := os.Stat(filepath.Join(dir, "watches-whole")); err != nil {
		f.voidf("the watches did not run to the end: %v", err)
	}
	claims, err := g1.WatchEvents[resourceapi.ResourceClaim](filepath.Join(dir, "claims-watch.json"))
	if err != nil || len(claims) == 0 {
		f.voidf("the watch of the claims has %d events: %v", len(claims), err)
	}
	holder := map[string]string{} // device to Claim UID
	for _, e := range claims {
		uid, c := string(e.Object.UID), e.Object
		for d, u := range holder {
			if u == uid {
				delete(holder, d)
			}
		}
		if e.Type == "DELETED" || c.Status.Allocation == nil {
			continue
		}
		for _, r := range c.Status.Allocation.Devices.Results {
			d := r.Pool + "/" + r.Device
			if u := holder[d]; u != "" {
				f.failf("claim %s was allocated %s while claim %s held it", uid, d, u)
			}
			holder[d] = uid
		}
	}

	epochs, err := g1.WatchEvents[v1alpha1.RelayEpoch](filepath.Join(dir, "epochs-watch.json"))
	if err != nil || len(epochs) == 0 {
		f.voidf("the watch of the RelayEpochs has %d events: %v", len(epochs), err)
	}
	owners := map[string]string{} // block to RelayEpoch
	for _, e := range epochs {
		re := e.Object
		switch owner := owners[re.Spec.Block]; {
		case e.Type != "DELETED" && owns(re.Status.Node.Phase):
			if owner != "" && owner != re.Name {
				f.failf("RelayEpoch %s was %s on block %s while %s had it", re.Name, re.Status.Node.Phase, re.Spec.Block, owner)
			}
			owners[re.Spec.Block] = re.Name
		case owner == re.Name:
			delete(owners, re.Spec.Block)
		}
	}

	records := nodeRecords(dir, f)
	recorded(dir, records, f)
	for node, r := range records {
		granted(node, r.events, f)
	}
}

// granted checks that node granted a block only when it was Available, and
// made no other claim's epoch ready before it was Available again.
func granted(node string, record []events.Event, f *findings) {
	owner := map[string]string{} // block to Claim UID
	for _, e := range record {
		var d blockEvent
		if json.Unmarshal(e.Data, &d) != nil || d.Block == "" {
			continue
		}
		switch {
		case e.Kind == "epoch-ready":
			if u := owner[d.Block]; u != "" && u != d.Claim {
				f.failf("%s made claim %s ready on %s while claim %s had it, in event %d of %s", node, d.Claim, d.Block, u, e.Seq, e.Process)
			}
			owner[d.Block] = d.Claim
		case e.Kind != "block-state":
		case d.To == "Available":
			delete(owner, d.Block)
		case d.To == "Prepared" && d.From != "Available":
			f.failf("%s granted %s when it was %s, in event %d of %s", node, d.Block, d.From, e.Seq, e.Process)
		}
	}
}
