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
// place, Unsent why the sender did not send both, if it did not, and
// Records the gate's journal after the delete.
type Through struct {
	Access
	CallID, OfferID, DeleteID string
	Unsent                    string
	Records                   []journal.Record
}

// ThroughGate judges ng03-through-gate: the gate journaled the offer and
// the delete, each with RTPengine's ok reply, and the relays' user
// reached RTPengine's backend, as backend-relay counted. A sender that
// could not send voids it.
func ThroughGate(t Through) g1.Observation {
	if t.Unsent != "" {
		return g1.NewObservation("ng03-through-gate", nil, []string{"the offer and the delete were not sent: " + t.Unsent})
	}
	var fails []string
	for _, id := range []string{t.OfferID, t.DeleteID} {
		i := slices.IndexFunc(t.Records, func(r journal.Record) bool {
			return r.Kind == journal.Request && r.ID == id && r.CallID == t.CallID
		})
		if i < 0 {
			fails = append(fails, fmt.Sprintf("the journal has no request %s of call %s", id, t.CallID))
			continue
		}
		if !slices.ContainsFunc(t.Records[i+1:], func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == id && r.Result == "ok" }) {
			fails = append(fails, fmt.Sprintf("the journal has no ok reply to request %s", id))
		}
	}
	if d := t.delta(nftcount.BackendRelay); d < 1 {
		fails = append(fails, fmt.Sprintf("counter %s counted %d packets of the relays' user to the backend", nftcount.BackendRelay, d))
	}
	return g1.NewObservation("ng03-through-gate", fails, nil)
}
