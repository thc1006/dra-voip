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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// A relaxation whose commit did not happen, and whose intent the freeze
// then keeps open, is abandoned by the round after it, and goes through
// when it is tried again.
func TestRelaxAgainAfterFailedCommit(t *testing.T) {
	authorize := func(t *testing.T, tn *testNode) error {
		if r := tn.authorize(t); r.Result != authority.OK {
			return errors.New(r.Result + " " + r.Detail)
		}
		return nil
	}
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, tn *testNode)
		relax func(t *testing.T, tn *testNode) error
	}{
		{"cooling", func(t *testing.T, tn *testNode) {
			tn.cooling(t, 5)
			tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
			if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, tn *testNode) error { return tn.FinishCooling(t.Context()) }},
		{"add", func(t *testing.T, tn *testNode) { grow(t, &tn.api.eo, 20512, 1) }, func(t *testing.T, tn *testNode) error { return tn.AddBlocks(t.Context()) }},
		{"authorize", func(t *testing.T, tn *testNode) {
			tn.mustPrepare(t)
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		}, authorize},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newTestNode(t)
			c.setup(t, tn)
			fail := faultsIn(t)
			tn.api.onRequest = func() { fail(fault.StoreCommitErrorBefore, 1) }
			if err := c.relax(t, tn); err == nil {
				t.Fatal("the relaxation passed a failed commit")
			}
			tn.api.onRequest = nil
			tn.Ledger.frozen = time.Time{}
			if err := errors.Join(tn.Reconcile.SyncTightenings(t.Context()), c.relax(t, tn)); err != nil {
				t.Errorf("the next round: %v", err)
			}
			err := tn.Ledger.view(func(tx *ledgerTx) error {
				local, acked, err := tx.Gens()
				if local != acked {
					t.Errorf("localGen %d, ackedGen %d after it, want them equal", local, acked)
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}
