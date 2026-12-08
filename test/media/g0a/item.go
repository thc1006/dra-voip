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

package g0a

import (
	"context"
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// RunItem runs call c as RunM01 does, as variant of item caseID of the G0
// baseline, with nftclock at host path bin where the item injects.
func RunItem(ctx context.Context, rt *containers.Runtime, td Tcpdump, dir, runID string, c Call, bin, caseID, variant string) (Session, error) {
	d := defaultDeps(rt, td)
	switch caseID {
	case "T1":
		delay, err := time.ParseDuration(variant)
		if err != nil {
			return Session{}, err
		}
		return runT1(ctx, d, dir, runID, c, bin, delay)
	}
	return Session{}, fmt.Errorf("g0a does not run item %s, variant %q", caseID, variant)
}
