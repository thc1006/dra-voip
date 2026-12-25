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

package kube

import (
	"fmt"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// EpochOwned returns nil if re is of a block that its node owns: the
// block's record, in records, gives the block re's set, and its last owner
// is re's node at re's incarnation. After a change of owner the new one
// must have written the record.
func EpochOwned(records []v1alpha1.EndpointOwnership, re *v1alpha1.RelayEpoch) error {
	for _, eo := range records {
		for _, b := range eo.Spec.Blocks {
			if b.Name != re.Spec.Block {
				continue
			}
			if b.KamailioSetID != re.Spec.SetID {
				return fmt.Errorf("block %s has set %d, not %d", b.Name, b.KamailioSetID, re.Spec.SetID)
			}
			if len(eo.Spec.Owners) == 0 {
				return fmt.Errorf("block %s has no owner", b.Name)
			}
			o := eo.Spec.Owners[len(eo.Spec.Owners)-1]
			if o.NodeName != re.Spec.Node || o.Incarnation != re.Spec.Incarnation {
				return fmt.Errorf("block %s is owned by node %s at incarnation %d, not by %s at %d",
					b.Name, o.NodeName, o.Incarnation, re.Spec.Node, re.Spec.Incarnation)
			}
			// Only a later owner has a block to take over.
			if len(eo.Spec.Owners) > 1 && eo.Status.WriterIncarnation != o.Incarnation {
				return fmt.Errorf("node %s has not taken over block %s yet", o.NodeName, b.Name)
			}
			return nil
		}
	}
	return fmt.Errorf("no EndpointOwnership has block %s", re.Spec.Block)
}
