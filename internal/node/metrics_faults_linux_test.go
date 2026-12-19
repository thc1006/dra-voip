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
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/state"
)

// A quiet window that starts again in a commit that fails is not counted
// or logged.
func TestQuietWindowRestartNotCommitted(t *testing.T) {
	metrics.QuietWindowRestarts.Reset()
	tn := newTestNode(t)
	epoch := tn.drained(t, "")
	tn.Media = media(5)
	tn.cleaned(t)
	faultsIn(t)(fault.StoreCommitErrorBefore, 1)
	_, err := tn.quiet(t.Context(), testBlock, epoch, MediaCount{Packets: 5, Handle: 10, Table: 3}, 0)
	if _, ok := errors.AsType[*state.CommitError](err); !ok {
		t.Fatalf("quiet window started again: %v, want a commit error", err)
	}
	if n := testutil.CollectAndCount(metrics.QuietWindowRestarts); n != 0 {
		t.Errorf("%d restart series after the commit failed, want none", n)
	}
	if n := strings.Count(tn.log.String(), `"kind":"quiet-window"`); n != 1 {
		t.Errorf("%d quiet-window events, want only the committed one", n)
	}
}
