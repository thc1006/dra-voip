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

// Package g2 checks the G2 path on a kind cluster.
package g2

import (
	"errors"
	"fmt"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Drawn returns an error unless each of eos has more than one block and
// none of their blocks has the Kamailio set, gate port, backend port or
// media ports of the fixed inventory's first block, the ones other tests
// use. It does not draw the inventory again from the run's seed.
func Drawn(eos []v1alpha1.EndpointOwnership) error {
	if len(eos) == 0 {
		return errors.New("no EndpointOwnership")
	}
	var errs []error
	for _, eo := range eos {
		if len(eo.Spec.Blocks) < 2 {
			errs = append(errs, fmt.Errorf("%s has %d blocks, want more than one", eo.Name, len(eo.Spec.Blocks)))
		}
		for _, b := range eo.Spec.Blocks {
			if b.KamailioSetID == 1 || b.GateIngress.Port == 25001 || b.RelayBackend.Port == 26001 || b.MediaFirst <= 20255 && b.MediaLast >= 20000 {
				errs = append(errs, fmt.Errorf("%s block %s has set %d, gate port %d, backend port %d and media ports %d to %d: a fixed value",
					eo.Name, b.Name, b.KamailioSetID, b.GateIngress.Port, b.RelayBackend.Port, b.MediaFirst, b.MediaLast))
			}
		}
	}
	return errors.Join(errs...)
}
