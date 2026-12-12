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
	"errors"
	"testing"

	"github.com/thc1006/dra-voip/internal/state"
)

// Each fact state.db records gives its phase (decision 2).
func TestEpochPhase(t *testing.T) {
	confirmed := func(e *state.Epoch) { e.Confirmed = true }
	ready := func(e *state.Epoch) { e.Confirmed, e.ReadyToRegister = true, true }
	draining := func(e *state.Epoch) { ready(e); e.Draining.Source = "ReportDraining" }
	drained := func(e *state.Epoch) { draining(e); e.DrainReport.Seq = 7 }
	ended := func(e *state.Epoch) { drained(e); e.End = "PlannedEnd" }
	held := func(*state.BlockRecord) {}
	quarantined := func(b *state.BlockRecord) { b.State = "Quarantined" }
	for _, c := range []struct {
		name          string
		epoch         func(*state.Epoch)
		block         func(*state.BlockRecord)
		revoke        bool
		phase, reason string
	}{
		{"authorized", func(*state.Epoch) {}, held, false, "Starting", ""},
		{"confirmed", confirmed, held, false, "Serving", ""},
		{"ready", ready, held, false, "Registrable", ""},
		{"ready, revoked", ready, held, true, "Serving", ""},
		{"ready, holder cleared", ready, func(b *state.BlockRecord) { b.ClaimUID = "" }, false, "Serving", ""},
		{"draining", draining, held, false, "Draining", ""},
		{"drain report", drained, held, false, "DrainComplete", ""},
		{"quarantined", drained, quarantined, false, "Quarantined", ""},
		{"ended", ended, quarantined, false, "Ended", "PlannedEnd"},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
			if c.revoke {
				_, err = tx.AddClaim(state.Revoked, testUID, state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourceUnprepare})
			}
			return errors.Join(err, tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { c.block(b); return nil }),
				tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { c.epoch(e); return nil }))
		})
		if err != nil {
			t.Fatal(err)
		}
		var phase, reason string
		err = tn.Ledger.view(func(tx *ledgerTx) (err error) { phase, reason, err = tn.phase(tx, epoch); return err })
		if err != nil || phase != c.phase || reason != c.reason {
			t.Errorf("%s: phase %q, reason %q, %v; want %q, %q", c.name, phase, reason, err, c.phase, c.reason)
		}
	}
}
