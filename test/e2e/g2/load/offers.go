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

// Package load counts the load calls of test/e2e/g2/load/kind.sh.
package load

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// offerLine is RTPengine's log line of an offer: its Unix second and
// Call-ID, without the branch.
var offerLine = regexp.MustCompile(`^\[(\d+)\.\d+\] \w+: \[([^]/]+)[^]]*\]: \[control\] Received command 'offer'`)

// Offers counts, per Unix second, the calls whose Call-ID starts with
// prefix and whose initial offer records, a relay's gate journal, show
// answered ok. A call's second is that of its first offer line in log,
// the relay's RTPengine log.
func Offers(records []journal.Record, log, prefix string) (map[int64]int, error) {
	at := map[string]int64{}
	for l := range strings.Lines(log) {
		m := offerLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if _, ok := at[m[2]]; !ok {
			at[m[2]], _ = strconv.ParseInt(m[1], 10, 64)
		}
	}
	n := map[int64]int{}
	seen := map[string]bool{}
	for _, r := range records {
		if r.Kind != journal.Request || !strings.HasPrefix(r.CallID, prefix) || seen[r.CallID] {
			continue
		}
		seen[r.CallID] = true
		if g2.OfferedUnsealed(records, r.CallID) != nil {
			continue
		}
		s, ok := at[r.CallID]
		if !ok {
			return nil, fmt.Errorf("the log has no offer of call %s", r.CallID)
		}
		n[s]++
	}
	return n, nil
}
