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
// is missing or cut voids it; what the others show is judged. That the new
// Claim got nothing fails only if scratch-2.json was read.
func NewClaimEpoch(n NewClaim) g1.Observation {
	var fails []string
	const pod, claim, record = "scratch-2.json", "claim-scratch-2.json", "node-scratch-2-end.log"
	voids := n.Unread.why("claim-scratch-1.json", epochsFile, pod, claim, "mark-scratch-2.json", record)
	if !podReady(n.Pod) {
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
	var oks []string
	for _, e := range n.Record {
		var d struct{ Claim, Result, Epoch string }
		if e.Kind == "authorize-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == string(n.New.UID) && d.Result == "OK" {
			oks = append(oks, d.Epoch)
		}
	}
	if len(oks) > 1 || ok && len(oks) == 0 && len(n.Unread.why(pod, claim, record)) == 0 {
		fails = append(fails, fmt.Sprintf("AuthorizeStart answered OK %d times for scratch-2's Claim %s", len(oks), n.New.UID))
	}
	epochs := map[string][]string{}
	for _, e := range n.Epochs {
		epochs[e.Spec.ClaimUID] = append(epochs[e.Spec.ClaimUID], e.Spec.Epoch)
	}
	for _, c := range []struct {
		claim resourceapi.ResourceClaim
		files []string
	}{{n.Old, []string{"claim-scratch-1.json", epochsFile}}, {n.New, []string{pod, claim, epochsFile}}} {
		got := epochs[string(c.claim.UID)]
		if len(got) > 1 || len(got) == 0 && len(n.Unread.why(c.files...)) == 0 {
			fails = append(fails, fmt.Sprintf("Claim %s holds %d RelayEpochs: %v", c.claim.UID, len(got), got))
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
