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
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// A quiet window ends once both clocks say so, and a wait that had ended
// when the last round began is no reason for a round.
func TestNextWait(t *testing.T) {
	const s = int64(time.Second)
	const earlier = "0f1e2d3c-4b5a-4968-8776-655443322110"
	for _, c := range []struct {
		name string
		b    state.BlockRecord
		want time.Duration // 0 for no wait
	}{
		{"Serving", state.BlockRecord{State: "Serving", StateBootID: testUID, StateBoottime: 80 * s}, 0},
		{"no quiet window yet", state.BlockRecord{State: "Cleaning", StateBootID: testUID, StateBoottime: 95 * s}, evidenceRetry},
		{"no quiet window until the deadline", state.BlockRecord{State: "Cleaning", StateBootID: testUID, StateBoottime: 99*s - int64(CleaningDeadline) - 1}, 0},
		{"quiet window", state.BlockRecord{State: "Cleaning", StateBootID: testUID, QuietBootID: testUID, QuietBoottime: 93 * s, QuietFloor: 50 * s}, 3 * time.Second},
		{"quiet window past a suspend", state.BlockRecord{State: "Cleaning", StateBootID: testUID, QuietBootID: testUID, QuietBoottime: 20 * s, QuietFloor: 64 * s}, 4 * time.Second},
		{"quiet window of an earlier boot", state.BlockRecord{State: "Cleaning", StateBootID: testUID, QuietBootID: earlier, QuietBoottime: 93 * s}, evidenceRetry},
		{"Cooling", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 72 * s}, 2 * time.Second},
		{"Cooling of an earlier boot", state.BlockRecord{State: "Cooling", StateBootID: earlier, StateBoottime: 72 * s}, 0},
		{"Cooling with a holder", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 72 * s, ClaimUID: testUID}, 0},
		{"Cooling that ended in the round", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 695 * s / 10}, -500 * time.Millisecond},
		{"Cooling that ended before it", state.BlockRecord{State: "Cooling", StateBootID: testUID, StateBoottime: 69 * s}, 0},
	} {
		tn := newTestNode(t)
		tn.Boottime, tn.Monotonic = func() int64 { return 100 * s }, func() int64 { return 60 * s }
		if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				c.b.Def = b.Def
				*b = c.b
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
		if got, ok := tn.nextWait(99*s, 59*s); got != c.want || ok != (c.want != 0) {
			t.Errorf("%s: %v, %t; want %v", c.name, got, ok, c.want)
		}
	}
}

// The first wait of two blocks to end counts, whichever block it is.
func TestNextWaitOfTwo(t *testing.T) {
	const s = int64(time.Second)
	for _, left := range [][2]int64{{2, 4}, {4, 2}} {
		tn := newTestNode(t)
		tn.Boottime, tn.Monotonic = func() int64 { return 100 * s }, func() int64 { return 60 * s }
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
		if got, ok := tn.nextWait(99*s, 59*s); got != 2*time.Second || !ok {
			t.Errorf("blocks with %v s left: %v, %t; want 2s", left, got, ok)
		}
	}
}

// cleaningEpoch is a confirmed epoch of testBlock, registered in Kamailio,
// whose relay just ended after its drain and whose claim was unprepared.
func (tn *testNode) cleaningEpoch(t *testing.T) ids.EpochID {
	t.Helper()
	epoch := ids.EpochID{3}
	name := v1alpha1.RelayEpochName(tn.NodeName, testBlock, epoch.String(), false)
	if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if err := tx.AddEpoch(testRecord, epoch, state.Epoch{Block: testBlock, ClaimUID: testUID, BootID: tn.BootID,
			Confirmed: true, RelayEpoch: name, End: "PlannedEnd", RegisteredToken: "t1"}); err != nil {
			return err
		}
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.StateBootID, b.StateBoottime, b.Epoch = "Cleaning", tn.BootID, tn.Boottime(), epoch
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	tn.res.objs = map[string]*v1alpha1.RelayEpoch{name: {ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.RelayEpochSpec{Epoch: epoch.String()}}}
	return epoch
}

// The rounds start at any time in the quiet window. The block is Cooling
// when that ends and Available 30 s later, never sooner; a packet seen only
// then, or an offer that still fails, is judged as in any other round.
func TestWaitRounds(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		name   string
		offset time.Duration // of the first round's period in the window
		packet bool          // on the media ports from the end of Cooling on
		down   bool          // the API server is gone from then on
		want   string
		ended  time.Duration // after the quiet window began
		rounds int
	}{
		{"offered", 2300 * ms, false, false, "Available", 40 * time.Second, 9},
		{"a tick just before each end", 4900 * ms, false, false, "Available", 40900 * ms, 9},
		{"a packet", 2300 * ms, true, false, "Quarantined", 40 * time.Second, 9},
		{"no API server", 2300 * ms, false, true, "Cooling", 0, 14},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tn := newTestNode(t)
				begin := time.Now()
				tn.Boottime = func() int64 { return 42 + int64(time.Since(begin)) }
				tn.Monotonic = tn.Boottime
				tn.answer(t, tn.cleaningEpoch(t), 0)
				time.Sleep(c.offset)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var cooled, ended time.Duration
				var boot int64
				rounds := 0
				_ = tn.Reconcile.Periodic(ctx, reconcile.Period, func(ctx context.Context) error {
					boot = tn.Boottime()
					rounds++
					now := time.Since(begin)
					over := cooled != 0 && now >= cooled+CoolingTime
					if over && c.packet {
						tn.Media = media(1)
					}
					if over && c.down {
						tn.api.getErrs = 100
					}
					err := errors.Join(tn.Clean(ctx), tn.SyncEpochStatus(ctx), tn.FinishCooling(ctx))
					switch state := tn.block(t).State; {
					case state == "Cooling" && cooled == 0:
						cooled = now
					case state == "Available" || state == "Quarantined":
						ended = now
						cancel()
					case now >= time.Minute:
						cancel()
					}
					return err
				}, func() (time.Duration, bool) { return tn.nextWait(boot, boot) }, nil)
				if got := tn.block(t).State; got != c.want || cooled < QuietWindow || ended != c.ended || c.ended != 0 && ended-cooled < CoolingTime || rounds != c.rounds {
					t.Errorf("Cooling after %v, %s after %v, %d rounds; want %s after %v, %d rounds", cooled, got, ended, rounds, c.want, c.ended, c.rounds)
				}
			})
		})
	}
}

// Before the quiet window a Cleaning block gets a round each second, which
// reads the executor's answer and asks again after one that does not hold.
// Without an answer it is Quarantined at the deadline, and no round more
// than the periodic ones runs then.
func TestCleaningRounds(t *testing.T) {
	for _, c := range []struct {
		name   string
		calls  int // requests answered with a call left, before those that hold
		answer bool
		want   string
		after  time.Duration // from the start of Cleaning
		asked  int
		later  int // rounds from then until 150 s
	}{
		{"answered", 2, true, "Cooling", 14 * time.Second, 3, 29},
		{"no answer", 0, false, "Quarantined", 121 * time.Second, 1, 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tn := newTestNode(t)
				begin := time.Now()
				tn.Boottime = func() int64 { return 42 + int64(time.Since(begin)) }
				tn.Monotonic = tn.Boottime
				re := tn.res.objs[tn.recorded(t, tn.cleaningEpoch(t))]
				ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second+time.Millisecond)
				defer cancel()
				var boot int64
				var moved time.Duration
				asked := map[string]bool{}
				later := 0
				_ = tn.Reconcile.Periodic(ctx, reconcile.Period, func(ctx context.Context) error {
					boot = tn.Boottime()
					if moved != 0 {
						later++
					}
					// The executor read the request between the rounds.
					if req := re.Status.Node.EvidenceRequest; req != "" && c.answer {
						ev := v1alpha1.CleaningEvidence{Nonce: req, FirstToken: "t1", TokenStable: true, OutOfCandidates: true}
						if len(asked) <= c.calls {
							ev.Unterminated = 1
						}
						re.Status.Kamailio.Evidence = ev
					}
					err := errors.Join(tn.Clean(ctx), tn.SyncEpochStatus(ctx))
					asked[re.Status.Node.EvidenceRequest] = true
					if state := tn.block(t).State; state != "Cleaning" && moved == 0 {
						moved = time.Since(begin)
						if state != c.want {
							t.Errorf("block %s, want %s", state, c.want)
						}
					}
					return err
				}, func() (time.Duration, bool) { return tn.nextWait(boot, boot) }, nil)
				if moved != c.after || len(asked) != c.asked || later != c.later {
					t.Errorf("moved after %v, %d requests, %d rounds later; want %v, %d, %d", moved, len(asked), later, c.after, c.asked, c.later)
				}
			})
		})
	}
}

// The end of a relay, or of a claim that never started one, asks for the
// waits again, as no round may have seen the block go to Cleaning.
func TestCleaningWakes(t *testing.T) {
	for _, started := range []bool{false, true} {
		tn := newTestNode(t)
		tn.cleaning = make(chan struct{}, 1)
		if started {
			tn.drained(t, "t1")
		} else {
			tn.unprepared(t)
		}
		select {
		case <-tn.cleaning:
		default:
			t.Errorf("relay started %t: no wake with the block %s", started, tn.block(t).State)
		}
	}
}
