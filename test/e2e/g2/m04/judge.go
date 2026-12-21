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

// Package m04 judges runs of case M04 of docs/cases/g2.md: block 2 is
// added while call A runs through relay-1 on block 1.
package m04

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// CallA is call A, which runs through the addition of block 2.
var CallA = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 150 * time.Second}

// ErrVoid marks a check that found nothing to judge: the run is void.
var ErrVoid = errors.New("void")

// Tail is how long call A must last after block 2 became Available, for
// the media checks after the step.
const Tail = 15 * time.Second

// Run is a run of M04 in Dir, as its driver leaves it.
type Run struct {
	Dir       string
	Inventory []v1alpha1.EndpointOwnership // before the addition
	Relay     v1alpha1.RelayEpoch          // relay-1's, before the addition
	Claim     resourceapi.ResourceClaim    // relay-1's
	Journal   []journal.Record             // relay-1's gate journal
	Events    []events.Event               // of dra-voip-node on relay-1's node
	Add       time.Time                    // when add-block started
}

// Read reads the run in dir.
func Read(dir string) (Run, error) {
	r := Run{Dir: dir}
	var eos v1alpha1.EndpointOwnershipList
	err := errors.Join(g2.ReadJSON(dir, "before/endpointownerships.json", &eos),
		g2.ReadJSON(dir, "before/relayepoch-1.json", &r.Relay), g2.ReadJSON(dir, "before/claim-1.json", &r.Claim))
	r.Inventory = eos.Items
	var jerr, eerr error
	r.Journal, jerr = journal.Records(filepath.Join(dir, "ng-relay-1.journal"))
	r.Events, eerr = g2.NodeRecord(filepath.Join(dir, "summary", "node-"+r.Relay.Spec.Node+"-events.jsonl"))
	b, aerr := os.ReadFile(filepath.Join(dir, "add-time.txt"))
	ns, nerr := strconv.ParseInt(string(bytes.TrimSpace(b)), 10, 64)
	r.Add = time.Unix(0, ns).UTC()
	return r, errors.Join(err, jerr, eerr, aerr, nerr)
}

// Available returns when the node added block, new, as Available at or
// after the addition started.
func (r Run) Available(block string) (time.Time, bool) {
	for _, e := range r.Events {
		var d struct{ Block, From, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.From == "" && d.To == "Available" &&
			e.Realtime >= r.Add.UnixNano() {
			return time.Unix(0, e.Realtime).UTC(), true
		}
	}
	return time.Time{}, false
}

// Precondition returns why the run is void, or nil: relay-1 must hold
// block 1, alone in its record, and carry call A, heard both ways, set up
// before the addition and lasting until Tail after av.
func (r Run) Precondition(av time.Time) error {
	block, err := g2.BlockOf(r.Inventory, r.Relay)
	if err != nil {
		return err
	}
	var errs []error
	if p := r.Relay.Status.Node.Phase; p != "Registrable" {
		errs = append(errs, fmt.Errorf("relay-1's RelayEpoch is %q, want Registrable", p))
	}
	if a := r.Claim.Status.Allocation; a == nil || len(a.Devices.Results) != 1 || a.Devices.Results[0].Device != block.Name {
		errs = append(errs, fmt.Errorf("relay-1's claim does not hold block 1's device %s alone", block.Name))
	}
	for _, eo := range r.Inventory {
		has := slices.ContainsFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == block.Name })
		if n := len(eo.Spec.Blocks); has && n != 1 {
			errs = append(errs, fmt.Errorf("%s has %d blocks before the addition, want block 1 alone", eo.Name, n))
		}
	}
	caller, cerr := os.ReadFile(filepath.Join(r.Dir, "call-a", CallA.Caller, "out", "pjsua.log"))
	callee, eerr := os.ReadFile(filepath.Join(r.Dir, "call-a", CallA.Callee, "out", "pjsua.log"))
	if err := errors.Join(cerr, eerr); err != nil {
		return errors.Join(append(errs, err)...)
	}
	sides, serr := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	if serr == nil {
		errs = append(errs, g2.InBlock(CallA.Caller, sides.Caller, block), g2.InBlock(CallA.Callee, sides.Callee, block),
			g2.OfferedUnsealed(r.Journal, sides.CallID))
	}
	ack, aerr := g2.SentAt(caller, r.Add, "ACK")
	if aerr == nil && !ack.Before(r.Add) {
		errs = append(errs, fmt.Errorf("call A was set up at %s, not before add-block at %s", clock(ack), clock(r.Add)))
	}
	bye, berr := g2.SentAt(caller, r.Add, "BYE")
	switch {
	case berr != nil:
	case bye.Before(r.Add):
		errs = append(errs, fmt.Errorf("call A ended at %s, before add-block at %s", clock(bye), clock(r.Add)))
	case bye.Before(av.Add(Tail)):
		errs = append(errs, fmt.Errorf("call A ended at %s, before %s, %v after block 2 became Available", clock(bye), clock(av.Add(Tail)), Tail))
	}
	return errors.Join(append(errs, serr, aerr, berr, g2.Heard(filepath.Join(r.Dir, "call-a"), topology.G0a(), CallA))...)
}

func clock(t time.Time) string { return t.UTC().Format("15:04:05.000") }
