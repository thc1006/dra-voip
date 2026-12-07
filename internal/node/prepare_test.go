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
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

const testPod = "5d0e8a1c-2b3f-4c6d-9e7f-8a9b0c1d2e3f"

// openGrant writes a grant intent of testUID on testBlock that got to st.
func (tn *testNode) openGrant(t *testing.T, st reconcile.IntentState) reconcile.Intent {
	t.Helper()
	in := reconcile.Intent{TxnID: ids.TxnID{7}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID, PodUID: testPod}}
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		if err := tx.SetGens(1, 0); err != nil {
			return err
		}
		if err := tx.WriteIntent(in, reconcile.GrantFiles{}); err != nil {
			return err
		}
		in.State = st
		return tx.ChangeIntent(in)
	})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// grantFilesOnDisk reads testUID's files from disk.
func (tn *testNode) grantFilesOnDisk() (endpoint, cdi []byte, err error) {
	endpoint, err = os.ReadFile(filepath.Join(tn.Claims, testUID, files.EndpointName))
	if err != nil {
		return nil, nil, err
	}
	cdi, err = os.ReadFile(filepath.Join(tn.CDI, files.CDIFileName(testUID)))
	return endpoint, cdi, err
}

// checkGranted fails t unless testBlock is Prepared for testUID, with its
// files on disk, the grant recorded and no intent left.
func (tn *testNode) checkGranted(t *testing.T, name string) {
	t.Helper()
	if b := tn.block(t); b.State != "Prepared" || b.ClaimUID != testUID || b.PodUID != testPod || b.CDIID != files.CDIID(testUID) {
		t.Errorf("%s: block %+v", name, b)
	}
	if _, _, err := tn.grantFilesOnDisk(); err != nil {
		t.Errorf("%s: %v", name, err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if e, ok, err := tx.Claim(state.Granted, testUID); err != nil || !ok || e.Block != testBlock {
			t.Errorf("%s: granted %+v, %v, %v", name, e, ok, err)
		}
		open, err := tx.Intents(testRecord)
		if len(open) != 0 {
			t.Errorf("%s: intents %+v after the commit", name, open)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFillGrantCommits(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	if ok, err := tn.fillGrant(context.Background(), in); !ok || err != nil {
		t.Fatalf("fillGrant = %v, %v", ok, err)
	}
	tn.checkGranted(t, "fillGrant")
}

// An intent abandoned while its files were written does not commit.
func TestCommitGrantAbandoned(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.Abandon(in.TxnID) }); err != nil {
		t.Fatal(err)
	}
	if ok, err := tn.commitGrant(context.Background(), in, state.GrantFiles{}); ok || err != nil {
		t.Errorf("commitGrant = %v, %v; want false, nil", ok, err)
	}
	if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" || tn.log.Len() != 0 {
		t.Errorf("block %+v, events %q", b, tn.log.String())
	}
}
