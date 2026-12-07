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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// unprepare unprepares claim uid and returns its result.
func (tn *testNode) unprepare(t *testing.T, uid string) error {
	t.Helper()
	c := kubeletplugin.NamespacedObject{UID: types.UID(uid)}
	res, err := tn.UnprepareResourceClaims(context.Background(), []kubeletplugin.NamespacedObject{c})
	if err != nil {
		t.Fatal(err)
	}
	return res[c.UID]
}

// revoked reports whether uid has a revocation.
func (tn *testNode) revoked(t *testing.T, uid string) bool {
	t.Helper()
	var ok bool
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		var err error
		_, ok, err = tx.Claim(state.Revoked, uid)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// A Prepared block that was never authorized goes to Cleaning, and the
// claim's files go (design L298, L300, L303).
func TestUnprepareReleasesPrepared(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Cleaning" || b.ClaimUID != "" || b.PodUID != "" {
		t.Errorf("block %+v, want Cleaning with no holder", b)
	}
	if _, _, err := tn.grantFilesOnDisk(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("files on disk: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(tn.Claims, testUID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config directory: %v", err)
	}
	if !tn.revoked(t, testUID) {
		t.Error("no revocation")
	}
	if !strings.Contains(tn.log.String(), `"from":"Prepared","to":"Cleaning"`) {
		t.Errorf("events %q", tn.log.String())
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), ClaimRevoked) {
		t.Errorf("Prepare after Unprepare = %v, want %s", err, ClaimRevoked)
	}
	// kubelet may call again.
	if err := tn.unprepare(t, testUID); err != nil {
		t.Errorf("second Unprepare: %v", err)
	}
}

// The revocation abandons an open grant intent of the claim, in the same
// transaction (design L300).
func TestUnprepareAbandonsGrantIntent(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if abandoned, err := tx.Abandoned(testRecord, in.TxnID); err != nil || !abandoned {
			t.Errorf("intent abandoned %v, %v", abandoned, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), ClaimRevoked) {
		t.Errorf("Prepare = %v, want %s", err, ClaimRevoked)
	}
}
