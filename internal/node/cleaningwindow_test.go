//go:build linux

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
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// A block that goes from Cleaning to Cooling keeps no quiet window.
func TestCoolingEndsQuietWindow(t *testing.T) {
	tn := newTestNode(t)
	tn.drained(t, "")
	tn.cleaned(t)
	if b := tn.block(t); b.State != "Cleaning" || b.QuietBootID != testUID {
		t.Fatalf("block %s, quiet window of boot %q; want Cleaning with one of this boot", b.State, b.QuietBootID)
	}
	tn.Boottime = func() int64 { return 42 + int64(QuietWindow) }
	tn.cleaned(t)
	if b := tn.block(t); b.State != "Cooling" || b.QuietBootID != "" || b.QuietBoottime != 0 {
		t.Errorf("block %s, quiet window of boot %q from %d; want Cooling with none", b.State, b.QuietBootID, b.QuietBoottime)
	}
}

// A block quarantined while its media counter is read gets no quiet window
// and stays Quarantined.
func TestQuietWindowAfterQuarantine(t *testing.T) {
	tn := newTestNode(t)
	tn.drained(t, "")
	counter := tn.Media
	tn.Media = func(ctx context.Context, block string) (MediaCount, error) {
		tn.setBlock(t, "Quarantined", false)
		return counter(ctx, block)
	}
	tn.cleaned(t)
	if b := tn.block(t); b.State != "Quarantined" || b.QuietBootID != "" {
		t.Errorf("block %s, quiet window of boot %q; want Quarantined with none", b.State, b.QuietBootID)
	}
}

// A relay that still serves is not asked for cleaning evidence, which
// counts only from its end on.
func TestNoEvidenceWhileServing(t *testing.T) {
	tn := newTestNode(t)
	epoch := tn.serving(t, new(true))
	tn.changeEpoch(t, epoch, func(e *state.Epoch) { e.RegisteredToken = "token" })
	if req := tn.evidenceRound(t, epoch, nil); req != "" {
		t.Errorf("request %q while Serving, want none", req)
	}
}

// An offer whose CAS got no answer is completed with the media counter of
// its own block.
func TestOfferReadsItsCounter(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	tn.api.lostCAS = 1
	if err := tn.FinishCooling(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	var read []string
	counter := tn.Media
	tn.Media = func(ctx context.Context, block string) (MediaCount, error) {
		read = append(read, block)
		return counter(ctx, block)
	}
	if err := errors.Join(tn.Reconcile.SyncTightenings(t.Context()), tn.FinishCooling(t.Context())); err != nil {
		t.Fatal(err)
	}
	if want := []string{testBlock}; !slices.Equal(read, want) || tn.block(t).State != "Available" {
		t.Errorf("counters read %q, block %s; want %q, Available", read, tn.block(t).State, want)
	}
}

// Only a Cooling block is offered again, however long one of another state
// has been without a holder.
func TestFinishCoolingLeavesOtherStates(t *testing.T) {
	for _, st := range []string{"Quarantined", "Draining", "Cleaning", "Prepared"} {
		tn := newTestNode(t)
		tn.cooling(t, 5)
		tn.setBlock(t, st, false)
		tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
		if err := tn.FinishCooling(t.Context()); err != nil || tn.block(t).State != st {
			t.Errorf("FinishCooling: %v, block %s, want %s", err, tn.block(t).State, st)
		}
	}
}
