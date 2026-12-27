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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Transfer judges a run of the transfer case from dir, which transfer.sh
// filled: the path case's checks of relay-2 and its call on the new owner,
// and what became of relay-1, whose RelayEpoch the old owner left behind.
// A file it cannot read makes the error one of the setup.
func Transfer(dir string) error {
	var before v1alpha1.EndpointOwnership
	var eos v1alpha1.EndpointOwnershipList
	var old, left, re v1alpha1.RelayEpoch
	var evs corev1.EventList
	err := errors.Join(ReadJSON(dir, "record-before.json", &before), ReadJSON(dir, "endpointownerships.json", &eos),
		ReadJSON(dir, "relayepoch-old.json", &old), ReadJSON(dir, "relayepoch-old-after.json", &left),
		ReadJSON(dir, "relayepoch.json", &re), ReadJSON(dir, "events.json", &evs))
	at, terr := os.ReadFile(filepath.Join(dir, "transfer-time.txt"))
	watch, werr := os.ReadFile(filepath.Join(dir, "sets-watch.jsonl"))
	sets, serr := readSets(watch)
	s, perr := strconv.ParseFloat(strings.TrimSpace(string(at)), 64)
	if err := errors.Join(err, terr, werr, serr, perr); err != nil {
		return errors.Join(fmt.Errorf("setup: %w", err), Path(dir))
	}
	return errors.Join(handedOver(before, eos.Items, old, re), stale(sets, old, left, re, s), refusedOnce(evs.Items, old, s), Path(dir))
}

// setSeen is a SetAuthority as the driver's watch saw it at At, in Unix
// seconds.
type setSeen struct {
	At    float64
	Event struct{ Object v1alpha1.SetAuthority }
}

func readSets(b []byte) ([]setSeen, error) {
	var out []setSeen
	for l := range bytes.Lines(b) {
		var s setSeen
		if err := json.Unmarshal(l, &s); err != nil {
			return nil, fmt.Errorf("sets-watch.jsonl line %d: %w", len(out)+1, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// handedOver returns an error unless the record of old's block went from
// old's node to re's, which wrote it, and re has a block it did not have.
func handedOver(before v1alpha1.EndpointOwnership, eos []v1alpha1.EndpointOwnership, old, re v1alpha1.RelayEpoch) error {
	if _, err := BlockOf([]v1alpha1.EndpointOwnership{before}, old); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if _, err := BlockOf([]v1alpha1.EndpointOwnership{before}, re); err == nil {
		return fmt.Errorf("relay-2 has block %s, which the old owner had", re.Spec.Block)
	}
	for _, eo := range eos {
		if eo.Name != before.Name || len(eo.Spec.Owners) == 0 {
			continue
		}
		o := eo.Spec.Owners[len(eo.Spec.Owners)-1]
		if old.Spec.Node == re.Spec.Node || o.NodeName != re.Spec.Node || o.Incarnation != re.Spec.Incarnation || eo.Status.WriterIncarnation != o.Incarnation {
			return fmt.Errorf("%s has owner %s at %d and writer %d, relay-1 is of %s, relay-2 of %s at %d",
				eo.Name, o.NodeName, o.Incarnation, eo.Status.WriterIncarnation, old.Spec.Node, re.Spec.Node, re.Spec.Incarnation)
		}
		return nil
	}
	return fmt.Errorf("no record %s with an owner after the transfer", before.Name)
}

// graceOwner is how long after the transfer voip-controller may take to
// see the new owner: it looks at the RelayEpochs every second.
const graceOwner = 10 * time.Second

// stale returns an error unless old's set was a candidate for old before
// the transfer, at at, and not from graceOwner after it on, and re's set
// only ever was one for re. left, old at the end, must still be there and
// running, or nothing tried to use it. The watch went on for as long as
// relay-2 ran if it has the end of re's candidate.
func stale(sets []setSeen, old, left, re v1alpha1.RelayEpoch, at float64) error {
	if p := left.Status.Node.Phase; left.UID != old.UID || p != "Registrable" {
		return fmt.Errorf("setup: relay-1's RelayEpoch is %s in phase %q after the call, want %s still Registrable", left.UID, p, old.UID)
	}
	var errs []error
	var was, is, over bool
	var last *setSeen // of old's set, before graceOwner ends
	end := at + graceOwner.Seconds()
	for i, s := range sets {
		sa := s.Event.Object.Spec
		switch sa.SetID {
		case old.Spec.SetID:
			if s.At <= end {
				last = &sets[i]
			}
			was = was || s.At < at && sa.Candidate && sa.ClaimUID == old.Spec.ClaimUID && sa.Epoch == old.Spec.Epoch
			if s.At > end && sa.Candidate {
				errs = append(errs, fmt.Errorf("set %d is a candidate under Claim %s %.1f s after the transfer", sa.SetID, sa.ClaimUID, s.At-at))
			}
		case re.Spec.SetID:
			over = is && !sa.Candidate
			if !sa.Candidate {
				continue
			}
			is = true
			if sa.ClaimUID != re.Spec.ClaimUID || sa.Epoch != re.Spec.Epoch {
				errs = append(errs, fmt.Errorf("set %d is a candidate under Claim %s and epoch %s, not relay-2's", sa.SetID, sa.ClaimUID, sa.Epoch))
			}
		}
	}
	if last != nil && last.Event.Object.Spec.Candidate {
		errs = append(errs, fmt.Errorf("set %d is still a candidate %s after the transfer", old.Spec.SetID, graceOwner))
	}
	if !was {
		errs = append(errs, fmt.Errorf("setup: the watch has no candidate set %d of relay-1 before the transfer", old.Spec.SetID))
	}
	if !is {
		errs = append(errs, fmt.Errorf("set %d of relay-2 never was a candidate", re.Spec.SetID))
	} else if !over {
		errs = append(errs, fmt.Errorf("setup: the watch ends before set %d of relay-2 stopped being a candidate", re.Spec.SetID))
	}
	return errors.Join(errs...)
}

// refusedOnce returns an error unless one Event says that old's node does
// not own its block, and came after the transfer, at at.
func refusedOnce(evs []corev1.Event, old v1alpha1.RelayEpoch, at float64) error {
	var n int32
	for _, e := range evs {
		if e.Reason == "NotBlockOwner" && e.InvolvedObject.UID == old.UID {
			n += max(e.Count, 1)
			// An Event's time has whole seconds.
			if e.FirstTimestamp.Unix() < int64(at) {
				return fmt.Errorf("the Event NotBlockOwner of RelayEpoch %s at %s came before the transfer", old.Name, e.FirstTimestamp.UTC().Format(time.TimeOnly))
			}
		}
	}
	if n != 1 {
		return fmt.Errorf("%d Events NotBlockOwner of RelayEpoch %s, want 1", n, old.Name)
	}
	return nil
}
