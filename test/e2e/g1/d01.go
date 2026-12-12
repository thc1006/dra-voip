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

package g1

import (
	"bytes"
	"encoding/json"
	"maps"
	"time"

	drapb "k8s.io/kubelet/pkg/apis/dra/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
)

// Retry is what D01 measured around the Prepares of a claim that was
// prepared before: the replies to the Prepares the test sent, or what
// dra-voip-node answered to those kubelet sent (Again) after the Pod's
// sandbox was stopped and the sandbox before and after (Sandboxes), the
// CDI ID kubelet's DRA checkpoint holds for the claim, and before and
// after them the keys of claims.granted, the record's status.generation,
// the claim's RelayEpochs (Epochs) and the SHA-256 of the claim's CDI
// spec and endpoint.json by path. A zero generation was not measured: a
// record that a node wrote has one of at least 1. In reply-timeout
// (Delayed) a fault point delays the reply to the first Prepare; Again
// is then every Prepare of the claim, Hits the delays in the node's
// fault-hits.log, Failed kubelet's FailedPrepareDynamicResources events
// of the Pod and Journal kubelet's journal in short-iso-precise form.
// Gap is whether the record Again was read from misses an event.
// Committed is whether claims.granted held the claim when measured
// before.
type Retry struct {
	UID                     string
	Replies                 [][]byte
	Again                   []string
	Gap                     bool
	Sandboxes               [2]string
	Delayed                 bool
	Hits                    int
	Failed                  int
	Journal                 string
	Checkpoint              string
	Committed               bool
	Granted, Generation     [2]int64
	Epochs                  [2]int64
	FilesBefore, FilesAfter map[string]string
}

// SameUID judges d01-same-cdi, d01-no-new-grant and d01-no-cas. Each
// RelayEpoch the claim gains comes with the CAS of a relay's
// AuthorizeStart, which is not a retry's.
func SameUID(r Retry) []Observation {
	same, grant, cas := check{kind: "d01-same-cdi"}, check{kind: "d01-no-new-grant"}, check{kind: "d01-no-cas"}
	want := files.CDIID(r.UID)
	switch r.Checkpoint {
	case "":
		same.voidf("observation-requirement", "kubelet's DRA checkpoint holds no CDI ID for claim %s", r.UID)
	case want:
	default:
		same.fail("kubelet's DRA checkpoint holds %s for claim %s, not %s", r.Checkpoint, r.UID, want)
	}
	sb := r.Sandboxes
	switch {
	case r.Delayed:
		// kubelet calls again after its 45 s timeout; with an empty
		// journal, its events alone show the retry.
		calls, first, _ := kubeletLines(r.Journal, `"Calling NodePrepareResources rpc"`, `uid:\"`+r.UID+`\"`)
		again := first.IsZero() || len(calls) >= 2 && calls[1].Sub(calls[0]) >= 45*time.Second
		if r.Hits == 0 || r.Failed == 0 || !again || len(r.Again) < 2 {
			same.voidf("observation-requirement", "fault point %s delayed %d replies; %d Prepares of claim %s failed for kubelet, whose journal calls it at %v; %d answered",
				fault.PrepareBeforeReply, r.Hits, r.Failed, r.UID, calls, len(r.Again))
		}
	case len(r.Replies) < 2 && (len(r.Again) == 0 || sb[0] == "" || sb[1] == "" || sb[0] == sb[1]):
		same.voidf("observation-requirement", "%d replies, and %d Prepares of claim %s after sandbox %q was replaced by %q",
			len(r.Replies), len(r.Again), r.UID, sb[0], sb[1])
	}
	if r.Gap {
		same.voidf("observation-requirement", "dra-voip-node's record misses an event, which may be a Prepare of claim %s", r.UID)
	}
	for i, got := range r.Again {
		if got != want {
			same.fail("Prepare %d of claim %s after the sandbox was stopped gave %s, not %s", i+1, r.UID, got, want)
		}
	}
	for i, b := range r.Replies {
		var reply drapb.NodePrepareResourcesResponse
		if err := json.Unmarshal(b, &reply); err != nil {
			same.fail("reply %d: %v", i+1, err)
			continue
		}
		c := reply.Claims[r.UID]
		if c == nil || c.Error != "" || len(c.Devices) != 1 || len(c.Devices[0].CdiDeviceIds) != 1 || c.Devices[0].CdiDeviceIds[0] != want {
			same.fail("reply %d for claim %s is not the one device %s: %s", i+1, r.UID, want, b)
		}
		if i > 0 && !bytes.Equal(b, r.Replies[0]) {
			same.fail("reply %d differs from reply 1", i+1)
		}
	}
	if !r.Committed {
		grant.voidf("observation-requirement", "claim %s was not in claims.granted when the node was measured before", r.UID)
		cas.voidf("observation-requirement", "claim %s was not in claims.granted when the node was measured before", r.UID)
		return []Observation{same.done(), grant.done(), cas.done()}
	}
	if r.Granted[1] != r.Granted[0] {
		grant.fail("claims.granted went from %d to %d keys", r.Granted[0], r.Granted[1])
	}
	switch {
	case r.Generation[0] == 0 || r.Generation[1] == 0:
		cas.voidf("observation-requirement", "the record's status.generation was not measured: %d, then %d", r.Generation[0], r.Generation[1])
	case r.Generation[1]-r.Generation[0] != r.Epochs[1]-r.Epochs[0]:
		cas.fail("the record's status.generation went from %d to %d, and the claim's RelayEpochs from %d to %d",
			r.Generation[0], r.Generation[1], r.Epochs[0], r.Epochs[1])
	}
	if len(r.FilesBefore) != 2 {
		cas.voidf("observation-requirement", "the hashes of %d files, not of the CDI spec and endpoint.json", len(r.FilesBefore))
	}
	if !maps.Equal(r.FilesBefore, r.FilesAfter) {
		cas.fail("the claim's files changed: %v, then %v", r.FilesBefore, r.FilesAfter)
	}
	return []Observation{same.done(), grant.done(), cas.done()}
}

// PreparedAgain returns what each prepare-result event of claim uid
// after event after gives: the CDI ID, or "error: " and the error.
func PreparedAgain(record []events.Event, uid string, after uint64) []string {
	var out []string
	for _, e := range record {
		var d struct{ Claim, CDIID, Error string }
		if e.Seq <= after || e.Kind != "prepare-result" || json.Unmarshal(e.Data, &d) != nil || d.Claim != uid {
			continue
		}
		if d.CDIID != "" {
			out = append(out, d.CDIID)
		} else {
			out = append(out, "error: "+d.Error)
		}
	}
	return out
}

// stateCopy is a shell script that writes the file $1, a node's state.db,
// once two copies of it, taken one right after the other, agree, so that
// no write of dra-voip-node falls into it. It fails after five tries,
// and on a signal removes its copies before it exits.
const stateCopy = `set -e
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
trap 'exit 1' HUP INT TERM
for try in 1 2 3 4 5; do
	cp "$1" "$d/a"
	cp "$1" "$d/b"
	if cmp -s "$d/a" "$d/b"; then
		cat "$d/a"
		exit
	fi
done
echo "$1 changed between two copies in each of five tries" >&2
exit 1
`
