//go:build dravoip_faults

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

package node

import (
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
)

// A Prepare call that fails at prepare/before-reply has handled each of
// its claims and committed the grant, so kubelet's next call gets the
// same CDI device without an API request.
func TestPrepareBeforeReplyFault(t *testing.T) {
	tn := newTestNode(t)
	failOnce(t, fault.PrepareBeforeReply)
	claims := []*resourceapi.ResourceClaim{testClaim(testUID), testClaim("not-a-uid")}
	if _, err := tn.PrepareResourceClaims(t.Context(), claims); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Prepare = %v, want EIO", err)
	}
	if n := strings.Count(tn.log.String(), `"kind":"prepare-result"`); n != len(claims) {
		t.Errorf("%d prepare results before the fault, want %d", n, len(claims))
	}
	tn.checkGranted(t, "first Prepare")
	requests := tn.api.requests
	if ids, err := tn.prepare(t); err != nil || !slices.Equal(ids, []string{files.CDIID(testUID)}) || tn.api.requests != requests {
		t.Errorf("second Prepare: CDI IDs %v, %v, %d API requests; want %s and none", ids, err, tn.api.requests-requests, files.CDIID(testUID))
	}
}
