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
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// NewClaim is NG06's part of a K06 second start: after the second start
// of Old, the claim of scratch-1, scratch-2 was created with a Claim of
// its own, New, and was Ready if Pod says so. Record is dra-voip-node's
// record on scratch-2's node from Mark, and Epochs the RelayEpochs at
// the end. Unread says of each file that is missing or cut why.
type NewClaim struct {
	Old, New resourceapi.ResourceClaim
	Pod      corev1.Pod
	Record   []events.Event
	Mark     events.Event
	Epochs   []v1alpha1.RelayEpoch
	Unread   unread
}

// NewClaimEpoch judges ng06-new-claim-epoch: scratch-2's Claim is not
// scratch-1's, AuthorizeStart answered OK for it once, with the epoch of
// its RelayEpoch, and each of the two Claims holds one RelayEpoch, of its
// own. A scratch-2 that was not Ready, a record with a gap, or a file that
// is missing or cut voids it; what the others show is judged. Unavailable
// and CallerRejected settle nothing. A new Claim without a RelayEpoch fails
// only if scratch-2 was Ready or had another answer. One without an OK
// fails only if it had another answer: the record may lack its last events.
func NewClaimEpoch(n NewClaim) g1.Observation {
	var fails []string
	const claim, record = "claim-scratch-2.json", "node-scratch-2-end.log"
	voids := n.Unread.why("claim-scratch-1.json", epochsFile, "scratch-2.json", claim, "mark-scratch-2.json", record)
	ready := podReady(n.Pod)
	if !ready {
		voids = append(voids, "scratch-2 was not Ready")
	}
	if n.Unread[claim] == "" && (n.New.UID == "" || n.New.UID == n.Old.UID) {
		fails = append(fails, fmt.Sprintf("scratch-2's Claim %q is not a new one", n.New.UID))
	}
	_, ok := g1.Since(n.Record, n.Mark)
	if !ok {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", n.Mark.Seq))
	}
	// No event of the new Claim comes before the mark.
	var oks, refusals []string
	for _, e := range n.Record {
		switch got := answerFor(e, string(n.New.UID)); got {
		case "", "Unavailable", "CallerRejected":
		case "OK":
			var d struct{ Epoch string }
			_ = json.Unmarshal(e.Data, &d) // answerFor read it.
			oks = append(oks, d.Epoch)
		default:
			refusals = append(refusals, got)
		}
	}
	whole := ok && len(n.Unread.why(claim, record)) == 0
	switch {
	case len(oks) > 1 || len(oks) == 0 && len(refusals) > 0 && whole:
		fails = append(fails, fmt.Sprintf("AuthorizeStart answered OK %d times for scratch-2's Claim %s; refusals: %q", len(oks), n.New.UID, refusals))
	case len(oks) == 0:
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has no OK of AuthorizeStart for scratch-2's Claim %s", n.New.UID))
	}
	started := ready || len(oks) > 0 || len(refusals) > 0
	epochs := map[string][]string{}
	for _, e := range n.Epochs {
		epochs[e.Spec.ClaimUID] = append(epochs[e.Spec.ClaimUID], e.Spec.Epoch)
	}
	for _, c := range []struct {
		uid  string
		want bool // one RelayEpoch has to be there
	}{
		{string(n.Old.UID), len(n.Unread.why("claim-scratch-1.json", epochsFile)) == 0},
		{string(n.New.UID), started && len(n.Unread.why(claim, epochsFile)) == 0},
	} {
		if got := epochs[c.uid]; len(got) > 1 || len(got) == 0 && c.want {
			fails = append(fails, fmt.Sprintf("Claim %s holds %d RelayEpochs: %v", c.uid, len(got), got))
		}
	}
	if o, s := epochs[string(n.Old.UID)], epochs[string(n.New.UID)]; len(o) == 1 && len(s) == 1 {
		if o[0] == s[0] {
			fails = append(fails, fmt.Sprintf("both Claims hold epoch %s", o[0]))
		}
		if len(oks) == 1 && oks[0] != s[0] {
			fails = append(fails, fmt.Sprintf("AuthorizeStart gave scratch-2's Claim epoch %s, not its RelayEpoch's %s", oks[0], s[0]))
		}
	}
	return g1.NewObservation("ng06-new-claim-epoch", fails, voids)
}

// NG06 judges a K06 second-start run in dir as NG06, whose text is "As
// K06's second start" with a new Claim's epoch: K06's steps and
// second start under NG06's kinds, and NewClaimEpoch, which a missing
// file of scratch-2 voids alone.
func NG06(dir string) ([]g1.Observation, error) {
	setup, s := readSecondStart(dir)
	return append(judgeSecondStart("ng06", "ng06-second-start", setup, s), NewClaimEpoch(readNewClaim(dir, setup, s))), nil
}

// readNewClaim reads what test/e2e/g2/k06.sh left in dir of scratch-2.
func readNewClaim(dir string, setup Setup, s SecondStart) NewClaim {
	n := NewClaim{Old: s.Claim, Epochs: s.Epochs, Unread: setup.Unread}
	for name, v := range map[string]any{"scratch-2.json": &n.Pod, "claim-scratch-2.json": &n.New, "mark-scratch-2.json": &n.Mark} {
		n.Unread.add(dir, name, ReadJSON(dir, name, v))
	}
	var err error
	if n.Record, err = readRecord(dir, "node-scratch-2-end.log"); err != nil {
		n.Unread.add(dir, "node-scratch-2-end.log", fmt.Errorf("dra-voip-node's record on scratch-2's node: %w", err))
	}
	return n
}
