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

package x04

import (
	"errors"
	"fmt"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Guard returns an error unless sets, one list of every SetAuthority, has
// one candidate, which names claim and epoch, and Kamailio's executor
// read back every set's spec. Kamailio picks a new call's set among the
// candidates, so a call placed then can only take that set.
func Guard(sets []v1alpha1.SetAuthority, claim, epoch string) error {
	var errs []error
	target := 0
	for _, sa := range sets {
		s, st := sa.Spec, sa.Status
		switch {
		case !s.Candidate:
		case s.ClaimUID == claim && s.Epoch == epoch:
			target++
		default:
			errs = append(errs, fmt.Errorf("set %d is a candidate of claim %s, epoch %s", s.SetID, s.ClaimUID, s.Epoch))
		}
		if st.ReadBack != "Matched" || st.Term != s.Term || st.Revision != s.Revision {
			errs = append(errs, fmt.Errorf("set %d read back %q at term %d, revision %d; want Matched at %d, %d", s.SetID, st.ReadBack, st.Term, st.Revision, s.Term, s.Revision))
		}
	}
	if target != 1 {
		errs = append(errs, fmt.Errorf("%d sets are candidates of claim %s, epoch %s; want 1", target, claim, epoch))
	}
	return errors.Join(errs...)
}
