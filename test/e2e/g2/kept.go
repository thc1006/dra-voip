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
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Kept returns an error unless a, the RelayEpoch of a call's relay at the
// end, has the Claim UID and epoch it had before the drain, and during,
// the RelayEpochs while the call ran in the drain, has it Draining with
// them and no other RelayEpoch of its block.
func Kept(before v1alpha1.RelayEpoch, during []v1alpha1.RelayEpoch, a v1alpha1.RelayEpoch) error {
	var errs []error
	same := func(when string, re v1alpha1.RelayEpoch) {
		if re.Spec.ClaimUID != a.Spec.ClaimUID || re.Spec.Epoch != a.Spec.Epoch {
			errs = append(errs, fmt.Errorf("%s the drain, RelayEpoch %s had Claim UID %s and epoch %s; at the end %s and %s",
				when, re.Name, re.Spec.ClaimUID, re.Spec.Epoch, a.Spec.ClaimUID, a.Spec.Epoch))
		}
	}
	same("before", before)
	found := false
	for _, re := range during {
		switch {
		case re.Name == a.Name:
			found = true
			same("during", re)
			if re.Status.Node.Phase != "Draining" {
				errs = append(errs, fmt.Errorf("during the drain, RelayEpoch %s was %q, want Draining", re.Name, re.Status.Node.Phase))
			}
		case re.Spec.Block == a.Spec.Block:
			errs = append(errs, fmt.Errorf("during the drain, RelayEpoch %s also had block %s", re.Name, re.Spec.Block))
		}
	}
	if !found {
		errs = append(errs, fmt.Errorf("during the drain, no RelayEpoch %s", a.Name))
	}
	return errors.Join(errs...)
}

// Only returns an error unless records hold no call but callIDs.
func Only(records []journal.Record, callIDs ...string) error {
	var others []string
	for _, r := range records {
		if r.CallID != "" && !slices.Contains(callIDs, r.CallID) && !slices.Contains(others, r.CallID) {
			others = append(others, r.CallID)
		}
	}
	if len(others) > 0 {
		return fmt.Errorf("the journal has calls %q besides %s", others, strings.Join(callIDs, " "))
	}
	return nil
}

// waiting returns an error unless pods has Pod name with no node, as the
// scheduler found no block for its claim.
func waiting(pods []corev1.Pod, name string) error {
	for _, p := range pods {
		if p.Name != name {
			continue
		}
		for _, c := range p.Status.Conditions {
			if p.Spec.NodeName == "" && c.Type == corev1.PodScheduled && c.Reason == corev1.PodReasonUnschedulable && strings.Contains(c.Message, "cannot allocate all claims") {
				return nil
			}
		}
		return fmt.Errorf("%s was on node %q with conditions %v, not waiting for a block", name, p.Spec.NodeName, p.Status.Conditions)
	}
	return fmt.Errorf("no Pod %s while call A ran", name)
}

// sameBoot returns an error unless boots, a kernel boot ID a line, has
// one ID on each line: the nodes share one clock.
func sameBoot(boots []byte) error {
	ids := strings.Fields(string(boots))
	if len(ids) < 3 || slices.ContainsFunc(ids, func(id string) bool { return id != ids[0] }) {
		return fmt.Errorf("the nodes have boot IDs %q, want one for all three", ids)
	}
	return nil
}
