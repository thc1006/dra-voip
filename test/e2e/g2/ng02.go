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
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// badOffers are the offers of ngsend's ng02 template, by their numbers.
// Another one, reused, has the request ID and the call of the right offer
// and another SDP.
var badOffers = []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "11"}

// Bad is what NG02's run left: the bad offers between a right one,
// "offer", and its call's delete, "delete", as Keys has them.
type Bad struct {
	Keys
}

// of returns which of badOffers has call as a call-id, or "".
func (b Bad) of(call any) string {
	for _, name := range badOffers {
		if slices.Contains(b.Entries[name], [2]any{"call-id", call}) {
			return name
		}
	}
	return ""
}

// taken says whether the gate answered the right offer ok.
func (b Bad) taken() bool { return NGDict(b.Replies["offer"])["result"] == "ok" }

// BadRefused judges ng02-refused: the gate refused each bad offer for
// what is wrong with it and journaled none. Only a whole journal with the
// right offer and the delete shows that. The reply to the reused request
// ID is judged only if the right offer was answered ok.
func BadRefused(b Bad) g1.Observation {
	var fails []string
	voids, names := b.holes(), badOffers
	if b.taken() {
		names = slices.Concat(badOffers, []string{"reused"})
	} else {
		voids = append(voids, "no record that the gate answered the right offer ok")
	}
	for _, name := range names {
		fail, void := b.unrefused(name, "offer "+name, badRefusal(name, b.Entries[name]))
		fails, voids = append(fails, fail...), append(voids, void...)
	}
	journaled := map[any]int{}
	for _, r := range b.Records {
		if r.Kind != journal.Request {
			continue
		}
		if name := b.of(r.CallID); name != "" {
			fails = append(fails, fmt.Sprintf("the gate journaled offer %s, call %s", name, r.CallID))
		}
		journaled[r.ID]++
	}
	for _, name := range []string{"offer", "delete"} {
		if id := key(b.Entries[name], "dra-request-id"); journaled[id] == 0 {
			voids = append(voids, fmt.Sprintf("the journal has no request ID %v, the %s of the right call", id, name))
		}
	}
	id := key(b.Entries["offer"], "dra-request-id")
	if n := journaled[id]; n > 1 {
		fails = append(fails, fmt.Sprintf("the gate journaled request ID %v %d times", id, n))
	}
	return g1.NewObservation("ng02-refused", fails, voids)
}

// badRefusal returns the error-reason the gate gives bad offer name, from
// its entries.
func badRefusal(name string, entries [][2]any) string {
	switch name {
	case "1":
		return refusal("missing", entries)
	case "4", "8":
		return refusal("proto", entries)
	case "5":
		return refusal("repeated", entries)
	case "6":
		return `key "dra-relay-epoch" repeated`
	case "7":
		return `key "call-id" repeated`
	case "reused":
		return fmt.Sprintf("request ID %q reused with other content", key(entries, "dra-request-id"))
	}
	return refusal("stale", entries)
}
