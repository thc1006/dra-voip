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

package g2

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// DrainingCall is up while every relay of all-draining or node-drain drains.
var DrainingCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 90 * time.Second}

// AllDraining judges all-draining, in which one of the two relays is idle.
func AllDraining(dir string) error { return noneLeft(dir, "all-draining") }

// noneLeft judges the drain of both relays of case name: after the relay with
// DrainingCall and the one in other both went to Draining, each INVITE of the
// probe got 503 No Relay until one got through to the relay in new. Neither
// draining relay got an offer: its journal has no call that ng-before.journal
// lacks, and its log no refusal. The call kept its media, and both drains
// ended as planned.
func noneLeft(dir, name string) error {
	c, err := readCarrier(dir, name)
	other, oerr := readCarrier(dir, name+"/other")
	next, nerr := readCarrier(dir, name+"/new")
	probe, perr := os.ReadFile(filepath.Join(dir, name, "probe.jsonl"))
	busy0, berr := WholeJournal(filepath.Join(dir, name, "ng-before.journal"))
	other0, jerr := WholeJournal(filepath.Join(dir, name, "other", "ng-before.journal"))
	if err := errors.Join(err, oerr, nerr, perr, berr, jerr); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	call := filepath.Join(dir, name, "call")
	caller, _, _, err := c.carried(call, DrainingCall)
	first, silent, _, refused := readProbe(probe, "No Relay")
	errs := []error{err, refused, Heard(call, topology.G0a(), DrainingCall), c.drained(dir, name), other.drained(dir, name+"/other"),
		refusedOffer(dir, name), refusedOffer(dir, name+"/other")}
	if silent > 0 {
		errs = append(errs, fmt.Errorf("%d INVITEs before the one sent at %s got no answer", silent, first.Sent.Format("15:04:05.000")))
	}
	if err := errors.Join(Only(c.journal, callIDs(busy0)...), Only(other.journal, callIDs(other0)...)); err != nil {
		errs = append(errs, fmt.Errorf("a draining relay: %w", err))
	}
	if !slices.ContainsFunc(next.journal, func(r journal.Record) bool {
		return r.Kind == journal.Request && OfferedUnsealed(next.journal, r.CallID) == nil
	}) {
		errs = append(errs, errors.New("the new relay took no offer of the probe"))
	}
	d, ok := wentTo(c.record, c.epoch, "Draining")
	both, otherOK := wentTo(other.record, other.epoch, "Draining")
	if !ok || !otherOK {
		return errors.Join(append(errs, errors.New("a relay never went to Draining"))...)
	}
	if d.After(both) {
		both = d
	}
	bye, err := SentAt(caller, d, "BYE")
	errs = append(errs, err, Steady(call, topology.G0a(), DrainingCall, d))
	if err == nil && first.N > 0 && (first.Sent.Before(both) || first.At.After(bye)) {
		errs = append(errs, fmt.Errorf("setup: the probe's first INVITE, from %s to %s, is not between the last drain at %s and the call's BYE at %s",
			first.Sent.Format(time.TimeOnly), first.At.Format(time.TimeOnly), both.Format(time.TimeOnly), bye.Format(time.TimeOnly)))
	}
	return errors.Join(errs...)
}

// drainRefusal is a gate's refusal of an offer while its relay drains, before
// and after it sealed its journal.
var drainRefusal = regexp.MustCompile(`msg="NG request refused" err="(admission closed|journal sealed): `)

// refusedOffer returns an error if the relay whose log is in dir's directory
// name refused an offer because it drained.
func refusedOffer(dir, name string) error {
	// drained reports a log that is missing or cut.
	log, _ := os.ReadFile(filepath.Join(dir, name, "relay.log"))
	if drainRefusal.Match(log) {
		return fmt.Errorf("%s: the draining relay got an offer and refused it", name)
	}
	return nil
}

// callIDs returns the Call-IDs in records.
func callIDs(records []journal.Record) []string {
	var ids []string
	for _, r := range records {
		if r.CallID != "" && !slices.Contains(ids, r.CallID) {
			ids = append(ids, r.CallID)
		}
	}
	return ids
}
