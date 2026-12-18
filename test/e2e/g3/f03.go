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

package g3

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Deleted is what F03's run saw: F02's, each version of the RelayEpochs a
// watch saw, and the BlockQuarantines at the end.
type Deleted struct {
	Cut
	Epochs      []Seen[v1alpha1.RelayEpoch]
	Quarantines []v1alpha1.BlockQuarantine
}

// claimDeleted returns when relay-a's claim was first seen deleted, or a
// zero time.
func (c Cut) claimDeleted() time.Time {
	for _, cl := range c.Claims {
		if cl.Object.UID == c.Claim.UID && cl.Object.DeletionTimestamp != nil {
			return cl.Object.DeletionTimestamp.UTC()
		}
	}
	return time.Time{}
}

// F03Precondition judges f03-precondition: F02's run could be judged, as
// held says, the API server accepted the variant's delete inside the
// cut, and relay-a still ran after it.
func F03Precondition(d Deleted) g1.Observation {
	start, release, voids := d.held()
	del := d.claimDeleted()
	node, _ := block(d.Claim)
	if d.Variant != "pod" && d.Variant != "claim" {
		voids = append(voids, fmt.Sprintf("unknown variant %q", d.Variant))
	} else if why := d.stepDone(node, start, release); why != "" {
		voids = append(voids, why)
	}
	if del.Before(start) || !del.Before(release) {
		voids = append(voids, fmt.Sprintf("relay-a's claim was deleted at %s, not inside the cut", del))
	}
	if _, after := d.alive(del); !after {
		voids = append(voids, "the heartbeat listed no voip-relay of relay-a after the delete")
	}
	return g1.NewObservation("f03-precondition", nil, voids)
}

// F03 judges the run of test/e2e/g3/f02.sh or f02lab.sh in dir with
// F02_VARIANT pod or claim.
func F03(dir string) ([]g1.Observation, error) {
	var d Deleted
	var err error
	if d.Cut, err = readCut(dir); err != nil {
		return nil, err
	}
	if d.Epochs, err = seen[v1alpha1.RelayEpoch](filepath.Join(dir, "relayepochs-watch.json")); err != nil {
		return nil, err
	}
	var quarantines v1alpha1.BlockQuarantineList
	if err := readJSON(filepath.Join(dir, "bq-after.json"), &quarantines); err != nil {
		return nil, err
	}
	d.Quarantines = quarantines.Items
	return []g1.Observation{F03Precondition(d), SchedulerLayer("f03-scheduler-layer", d.Cut), DriverLayer("f03-driver-layer", d.Cut)}, nil
}
