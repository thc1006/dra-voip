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

// Package gatefault holds the faults.json and the judges of the gate's
// fault cases: M10, M11, M16 and NG05, and NG09 and NG10 from the same runs.
// It also holds the faults.json of M05, M14, NG11 and NG15, whose judges are in
// their own packages.
package gatefault

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/thc1006/dra-voip/internal/fault"
)

// journalDir is the claim's journal directory in the relay's container,
// where a faults build reads faults.json.
const journalDir = "/var/lib/dra-voip/journal"

// entry is one entry of faults.json, as internal/fault reads it.
type entry struct {
	Point   string `json:"point"`
	Command string `json:"command,omitempty"`
	Call    string `json:"call,omitempty"`
	Action  string `json:"action"`
	File    string `json:"file,omitempty"`
	Delay   string `json:"delay,omitempty"`
	Count   int    `json:"count"`
}

// Release returns the file, in the relay's container, whose creation ends
// a pause at point.
func Release(point string) string {
	return journalDir + "/release-" + strings.ReplaceAll(point, "/", "-")
}

func pause(point, command string) entry {
	return entry{Point: point, Command: command, Action: "pause", File: Release(point), Count: 1}
}

var faults = map[string][]entry{
	// c3's hold keeps Kamailio's delete of c4 waiting until after the cutoff.
	// The gate's own is held as well, or it would settle c4 before.
	"M05": {
		{Point: fault.GateRequestRead, Command: "offer", Call: "m05c3-", Action: "pause", File: Release(fault.GateRequestRead), Count: 1},
		{Point: fault.GateOfferReplyHeld, Call: "m05c4-", Action: "delay", Delay: "1s", Count: 1},
		{Point: fault.GateOwnDeleteHeld, Call: "m05c4-", Action: "hold", File: Release(fault.GateOwnDeleteHeld), Count: 1},
	},
	"M10":  {pause(fault.GateRequestRead, "offer")},
	"M11":  {pause(fault.DrainBeforeClose, ""), pause(fault.GateOfferAdmitted, "")},
	"M16":  {{Point: fault.GateOfferReplyLost, Action: "drop", Count: 1}},
	"M17":  {pause(fault.GateOfferBeforeExchange, "")},
	"NG05": {pause(fault.GateOfferAdmitted, "")},

	"M17/before-child": {pause(fault.RelayBeforeChild, "")},
	// Longer than T1, after which the caller sends the INVITE again, and
	// shorter than Kamailio's rtpengine_tout_ms.
	"M14": {{Point: fault.GateRequestRead, Command: "offer", Call: "m14h-", Action: "delay", Delay: "750ms", Count: 1}},
	// Within the deadline, for ua-b's re-INVITE to come before the reply.
	"NG15/race": {{Point: fault.GateRollbackReplyHeld, Call: "ng15h-", Action: "delay", Delay: "300ms", Count: 1}},
	// Past the gate's deadline of 500 ms, and past its drain of 2 s more.
	"NG15/late":       {{Point: fault.GateRollbackReplyHeld, Call: "ng15h-", Action: "delay", Delay: "1s", Count: 1}},
	"NG15/past-drain": {{Point: fault.GateRollbackReplyHeld, Call: "ng15h-", Action: "delay", Delay: "3s", Count: 1}},
	// The reply comes after the gate's deadline, so the gate owes a delete.
	// Kamailio's delete would clear the tombstone too, so it is held as well.
	// Kamailio pings the held gate and answers no sample meanwhile, so R
	// closes only after a round of pings.
	"NG11/tombstone": {
		{Point: fault.GateOfferReplyHeld, Action: "delay", Delay: "1s", Count: 1},
		pause(fault.DrainBeforeClose, ""),
		{Point: fault.GateOwnDeleteHeld, Action: "hold", File: Release(fault.GateOwnDeleteHeld), Count: 1},
		pause(fault.GateRequestRead, "delete"),
	},
}

// Faults returns the faults.json that arms the relay for the case, or for
// a variant by case/variant.
func Faults(caseID string) ([]byte, error) {
	e, ok := faults[caseID]
	if !ok {
		return nil, fmt.Errorf("no gate faults for case %q", caseID)
	}
	return json.Marshal(e)
}
