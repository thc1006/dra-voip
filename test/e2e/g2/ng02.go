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
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// badOffers are the offers of ngsend's ng02 template, by their numbers.
// Another one, reused, has the request ID and the call of the right offer
// and another SDP.
var badOffers = []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "11"}

// Bad is what NG02's run left: the bad offers between a right one,
// "offer", and its call's delete, "delete", as Keys has them; the requests
// that RTPengine got by the capture; and why the capture may lack some.
type Bad struct {
	Keys
	Backend   []ngstream.Message
	NoBackend []string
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
	voids = append(voids, b.unknown(names...)...)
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

// BadNotForwarded judges ng02-not-forwarded: RTPengine got no bad offer.
// Only a whole capture with the right offer and the delete shows that.
// Another SDP on the right call is the reused offer, if the gate took the
// right one.
func BadNotForwarded(b Bad) g1.Observation {
	var fails []string
	voids := slices.Concat(b.NoBackend, b.unknown(badOffers...))
	call, sdp := key(b.Entries["offer"], "call-id"), key(b.Entries["offer"], "sdp")
	seen := map[any]bool{}
	for _, m := range b.Backend {
		id, cmd := m.Value["call-id"], m.Value["command"]
		switch name := b.of(id); {
		case name != "":
			fails = append(fails, fmt.Sprintf("RTPengine got offer %s, call %v", name, id))
		case id != call:
		case cmd == "offer" && m.Value["sdp"] != sdp:
			if seen["offer"] || b.taken() {
				fails = append(fails, "RTPengine got offer reused, the right offer's call with another SDP")
			}
		default:
			seen[cmd] = true
		}
	}
	for _, cmd := range []string{"offer", "delete"} {
		if !seen[cmd] {
			voids = append(voids, fmt.Sprintf("the capture has no %s of call %v to RTPengine", cmd, call))
		}
	}
	return g1.NewObservation("ng02-not-forwarded", fails, voids)
}

// NG02 judges the run of NG02 in dir, which test/e2e/g2/m18.sh drives
// with M18_PART=ng02 on the lab.
func NG02(dir string) ([]g1.Observation, error) {
	b := Bad{Keys: readKeys(dir, "ng02")}
	var relay struct{ Device string }
	var errs []error
	if err := ReadJSON(dir, "relay-1-block.json", &relay); err != nil {
		errs = []error{err}
	} else {
		b.Backend, errs = BackendRequests(dir, relay.Device)
	}
	_, b.NoBackend = CaptureHoles(dir, "relay-worker-a", capture.Stats{})
	for _, err := range errs {
		b.NoBackend = append(b.NoBackend, "the capture of the backend: "+g0a.MaskText(dir, err.Error()))
	}
	return []g1.Observation{BadRefused(b), BadNotForwarded(b)}, nil
}
