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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// A Cooling that had ended when the last round began, or that no time ends,
// is no reason for a round.
func TestNextWait(t *testing.T) {
	const s = int64(time.Second)
	const earlier = "0f1e2d3c-4b5a-4968-8776-655443322110"
	for _, c := range []struct {
		name string
		b    state.BlockRecord
		want time.Duration // 0 for no wait
	}{
		{"Serving", state.BlockRecord{State: "Serving", StateBootID: testUID, StateBoottime: 80 * s}, 0},
		{"Cooling", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 72 * s}, 2 * time.Second},
		{"Cooling of an earlier boot", state.BlockRecord{State: "Cooling", StateBootID: earlier, StateBoottime: 72 * s}, 0},
		{"Cooling with a holder", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 72 * s, ClaimUID: testUID}, 0},
		{"Cooling that ended in the round", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 695 * s / 10}, -500 * time.Millisecond},
		{"Cooling that ended before it", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 69 * s}, 0},
	} {
		tn := newTestNode(t)
		tn.Boottime = func() int64 { return 100 * s }
		if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				c.b.Def = b.Def
				*b = c.b
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
		if got, ok := tn.nextWait(99 * s); got != c.want || ok != (c.want != 0) {
			t.Errorf("%s: %v, %t; want %v", c.name, got, ok, c.want)
		}
	}
}

// The first wait of two blocks to end counts, whichever block it is.
func TestNextWaitOfTwo(t *testing.T) {
	const s = int64(time.Second)
	for _, left := range [][2]int64{{2, 4}, {4, 2}} {
		tn := newTestNode(t)
		tn.Boottime = func() int64 { return 100 * s }
		other := addBlockOf(t, tn, endpoint.BuildAuthority, 9)
		if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			for i, name := range []string{testBlock, other} {
				if err := tx.ChangeBlock(testRecord, name, func(b *state.BlockRecord) error {
					b.State, b.StateBoottime = "Cooling", 70*s+left[i]*s
					return nil
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got, ok := tn.nextWait(99 * s); got != 2*time.Second || !ok {
			t.Errorf("blocks with %v s left: %v, %t; want 2s", left, got, ok)
		}
	}
}
