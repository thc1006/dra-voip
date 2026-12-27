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
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Through is what NG03's run left beyond M18's worker rules: an offer
// for call CallID with request ID OfferID and its delete with DeleteID,
// sent to relay-1's gate from Kamailio's address with the access rules in
// place, Unsent why the sender's record of both is not whole, if it is
// not, Replies the sender's reply to each it sent, by name ("offer", "delete"),
// nil if none came, Last the name in its last record, and Records the
// gate's journal after the delete.
type Through struct {
	Access
	CallID, OfferID, DeleteID string
	Unsent                    string
	Replies                   map[string][]byte
	Last                      string
	Records                   []journal.Record
	NoJournal                 string // why Records are not the whole journal
}

// ThroughGate judges ng03-through-gate: the sender got an ok reply to
// the offer and to the delete, the gate journaled each with RTPengine's
// ok reply, and the relays' user reached RTPengine's backend, as
// backend-relay counted. A sender that failed voids it, but what came of
// a request that got a reply, or was sent three times in vain, still
// counts, and so does a refusal in the journal. A journal that is not
// whole voids it too, and so do counters of rules that were not there all
// the time.
func ThroughGate(t Through) g1.Observation {
	var fails, voids []string
	if t.Unsent != "" {
		voids = append(voids, "the sender's record of the offer and the delete is not whole: "+t.Unsent)
	}
	if t.NoJournal != "" {
		voids = append(voids, "relay-1's journal: "+t.NoJournal)
	}
	judged := false
	for _, q := range []struct{ name, id string }{{"offer", t.OfferID}, {"delete", t.DeleteID}} {
		reply, sent := t.Replies[q.name]
		// The sender goes on to a next request only after a reply, or none
		// to three tries: just its last one may not have got them all.
		open := !sent || reply == nil && t.Unsent != "" && q.name == t.Last
		if !sent && t.Unsent == "" {
			voids = append(voids, "ngsend.jsonl has no record of the "+q.name)
		}
		if !open {
			judged = true
			if NGDict(reply)["result"] != "ok" {
				fails = append(fails, fmt.Sprintf("the sender got %q to the %s, not an ok reply", reply, q.name))
			}
		}
		if open || t.NoJournal != "" {
			i := slices.IndexFunc(t.Records, func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == q.id && r.Result != "ok" })
			if i >= 0 {
				fails = append(fails, fmt.Sprintf("the journal has the reply %q to request %s", t.Records[i].Result, q.id))
			}
			continue
		}
		i := slices.IndexFunc(t.Records, func(r journal.Record) bool {
			return r.Kind == journal.Request && r.ID == q.id && r.CallID == t.CallID
		})
		if i < 0 {
			fails = append(fails, fmt.Sprintf("the journal has no request %s of call %s", q.id, t.CallID))
			continue
		}
		if !slices.ContainsFunc(t.Records[i+1:], func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == q.id && r.Result == "ok" }) {
			fails = append(fails, fmt.Sprintf("the journal has no ok reply to request %s", q.id))
		}
	}
	if why := t.rulesGone(); why != "" {
		voids = append(voids, why)
	} else if d := t.delta(nftcount.BackendRelay); judged && d < 1 {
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
	t.Unsent = text["ng03-unsent"]
	t.Replies, t.Last = readReplies(filepath.Join(dir, "ngsend.jsonl"), &t.Unsent)
	t.Records, t.NoJournal = wholeJournal(filepath.Join(dir, "ng.journal"))
	return []g1.Observation{BackendUID("ng03-direct-blocked", a), ThroughGate(t)}, nil
}
