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

package labctl

import (
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestDiskFloorBoundary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		roles []string
		floor int64
	}{
		{"image", []string{"image"}, 27 * gib},
		{"state", []string{"state"}, 5 * gib},
		{"evidence", []string{"evidence"}, 3 * gib},
		{"one file system", []string{"image", "state", "evidence"}, 35 * gib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := lab.MountFree{Roles: tc.roles, AvailKiB: tc.floor, InodesFree: minFreeInodes}
			if why := checkMounts([]lab.MountFree{at}); len(why) != 0 {
				t.Errorf("%d KiB free: refused %q, want it to pass", at.AvailKiB, why)
			}
			at.AvailKiB--
			why := checkMounts([]lab.MountFree{at})
			if len(why) != 1 || !strings.HasPrefix(why[0], "precondition/disk-space:") {
				t.Errorf("%d KiB free: %q, want one disk-space reason", at.AvailKiB, why)
			}
		})
	}
}

func TestMemoryNeed(t *testing.T) {
	five := lab.G0b()
	// 24 GiB for the VMs, 256 MiB for each and 2 GiB for the host.
	if got, want := memNeedKiB(five), int64(28573696); got != want {
		t.Errorf("five VMs need %d KiB, want %d", got, want)
	}
	six := five
	six.VMs = append(slices.Clone(five.VMs), lab.WorkerC())
	if got, want := memNeedKiB(six), int64(28573696+(6144+256)<<10); got != want {
		t.Errorf("six VMs need %d KiB, want %d", got, want)
	}
}
