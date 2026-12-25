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
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Through is what NG03's run left beyond M18's worker rules: an offer
// for call CallID with request ID OfferID and its delete with DeleteID,
// sent to relay-1's gate from Kamailio's address with the access rules in
// place, Unsent why the sender did not send both, if it did not,
// Replies the sender's reply to each, by name ("offer", "delete"), with
// no entry when its record cannot be read, and Records the gate's journal
// after the delete, or its start when Lost says why the rest is not known.
type Through struct {
	Access
	CallID, OfferID, DeleteID string
	Unsent                    string
	Replies                   map[string][]byte
	Records                   []journal.Record
	Lost                      string
}

// ThroughGate judges ng03-through-gate: the sender got an ok reply to
// the offer and to the delete, the gate journaled each with RTPengine's
// ok reply, and the relays' user reached RTPengine's backend, as
// backend-relay counted. A sender that could not send voids it, and so
// do a reply or a journal record that may be in what was lost, and
// counters of rules that were not there all the time.
func ThroughGate(t Through) g1.Observation {
	if t.Unsent != "" {
		return g1.NewObservation("ng03-through-gate", nil, []string{"the offer and the delete were not sent: " + t.Unsent})
	}
	var fails, voids []string
	for _, name := range []string{"offer", "delete"} {
		if r, ok := t.Replies[name]; !ok {
			voids = append(voids, fmt.Sprintf("ngsend.jsonl has no whole record of the %s", name))
		} else if ngDict(r)["result"] != "ok" {
			fails = append(fails, fmt.Sprintf("the sender got %q to the %s, not an ok reply", r, name))
		}
	}
	lacks := func(what string) {
		if t.Lost != "" {
			voids = append(voids, fmt.Sprintf("the journal has no %s, but it is not whole: %s", what, t.Lost))
			return
		}
		fails = append(fails, "the journal has no "+what)
	}
	for _, id := range []string{t.OfferID, t.DeleteID} {
		i := slices.IndexFunc(t.Records, func(r journal.Record) bool {
			return r.Kind == journal.Request && r.ID == id && r.CallID == t.CallID
		})
		if i < 0 {
			lacks(fmt.Sprintf("request %s of call %s", id, t.CallID))
			continue
		}
		replies := slices.DeleteFunc(slices.Clone(t.Records[i+1:]), func(r journal.Record) bool { return r.Kind != journal.Reply || r.ID != id })
		switch {
		case len(replies) == 0:
			lacks("reply to request " + id)
		case !slices.ContainsFunc(replies, func(r journal.Record) bool { return r.Result == "ok" }):
			fails = append(fails, fmt.Sprintf("the journal has no ok reply to request %s", id))
		}
	}
	if why := t.rulesGone(); why != "" {
		voids = append(voids, why)
	} else if d := t.delta(nftcount.BackendRelay); d < 1 {
		fails = append(fails, fmt.Sprintf("counter %s counted %d packets of the relays' user to the backend", nftcount.BackendRelay, d))
	}
	return g1.NewObservation("ng03-through-gate", fails, voids)
}

// NG03 judges the run of NG03 in dir, which test/e2e/g2/m18.sh drives
// with M18_PART=ng03.
func NG03(dir string) ([]g1.Observation, error) {
	a, err := readAccess(dir)
	if err != nil {
		return nil, err
	}
	a.readResults(dir)
	t := Through{Access: a}
	var ids struct{ CallID, OfferID, DeleteID string }
	if err := ReadJSON(dir, "ng03.json", &ids); err != nil {
		return nil, err
	}
	t.CallID, t.OfferID, t.DeleteID = ids.CallID, ids.OfferID, ids.DeleteID
	text, err := readTexts(dir, "ng03-unsent")
	if err != nil {
		return nil, err
	}
	// Nothing sent leaves no journal to read.
	if t.Unsent = text["ng03-unsent"]; t.Unsent == "" {
		t.Replies = readReplies(dir)
		t.Records, t.Lost = readJournal(dir)
	}
	return []g1.Observation{BackendUID("ng03-direct-blocked", a), ThroughGate(t)}, nil
}
