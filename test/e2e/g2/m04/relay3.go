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

package m04

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// notServed matches the lines of a relay's log in which its gate refused an
// NG request, or did not send one in time, and refusedDelete those for a
// delete or a branch delete. A line that does not name the command, as for a
// full journal, does not match.
var notServed, refusedDelete = regexp.MustCompile(`(?m)^.* msg="NG request (refused|not sent: .*)".*$`),
	regexp.MustCompile(` err="(branch )?delete `)

// tookOffers returns an error when relay-3 of the run in dir did not serve an
// NG request of Kamailio, which may then have sent the call to another relay:
// its gate's log says that it refused one other than a delete, or RTPengine
// answered an offer in its journal with an error. An offer without an answer
// in time is ErrVoid, and so is a log that is cut or lacks the epoch's start.
func tookOffers(dir string, records []journal.Record) error {
	var fails, voids []error
	var re v1alpha1.RelayEpoch
	if err := g2.ReadJSON(dir, "relayepoch-3.json", &re); err != nil {
		voids = append(voids, err)
	}
	name := filepath.Join("summary", "relay-relay-3.log")
	log, err := os.ReadFile(filepath.Join(dir, name))
	start := regexp.MustCompile(`msg="holding an epoch" .* epoch=` + regexp.QuoteMeta(re.Spec.Epoch) + "\n")
	if err = cmp.Or(err, g1.LogCut(log)); err == nil && !start.Match(log) {
		err = fmt.Errorf("no start of epoch %q", re.Spec.Epoch)
	}
	if err != nil {
		voids = append(voids, fmt.Errorf("%s: %w", name, err))
	}
	for _, m := range notServed.FindAllSubmatch(log, -1) {
		err := fmt.Errorf("relay-3's gate: %s", m[0])
		switch {
		case refusedDelete.Match(m[0]): // sends no call elsewhere
		case string(m[1]) == "refused":
			fails = append(fails, err)
		default:
			voids = append(voids, err)
		}
	}
	for _, offer := range records {
		if offer.Kind != journal.Request || offer.Result != "offer" {
			continue
		}
		answer := func(k journal.Kind) func(journal.Record) bool {
			return func(r journal.Record) bool { return r.Kind == k && r.ID == offer.ID && r.CallID == offer.CallID }
		}
		if i := slices.IndexFunc(records, answer(journal.Reply)); i >= 0 && records[i].Result != "ok" {
			fails = append(fails, fmt.Errorf("relay-3's RTPengine answered the offer of call %s with %q", offer.CallID, records[i].Result))
		}
		if slices.ContainsFunc(records, answer(journal.Unknown)) {
			voids = append(voids, fmt.Errorf("relay-3's RTPengine did not answer the offer of call %s in time", offer.CallID))
		}
	}
	return cmp.Or(errors.Join(fails...), void(errors.Join(voids...)))
}
