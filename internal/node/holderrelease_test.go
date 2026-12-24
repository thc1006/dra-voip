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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/state"
)

// revocation returns uid's revocation, if any.
func (tn *testNode) revocation(t *testing.T, uid string) (state.ClaimEntry, bool) {
	t.Helper()
	var e state.ClaimEntry
	var ok bool
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { e, ok, err = tx.Claim(state.Revoked, uid); return err })
	if err != nil {
		t.Fatal(err)
	}
	return e, ok
}

// A holder in Prepared, Cleaning or Cooling is revoked and cleared as
// Unprepare does; Prepared moves to Cleaning (design L796).
func TestClearHolder(t *testing.T) {
	for _, c := range []struct{ from, to string }{{"Prepared", "Cleaning"}, {"Cleaning", "Cleaning"}, {"Cooling", "Cooling"}} {
		tn := newTestNode(t)
		tn.prepared(t)
		tn.setBlock(t, c.from, false)
		if refusal, err := tn.clearHolder(t.Context(), testBlock, testUID); refusal != "" || err != nil {
			t.Fatalf("%s: clearHolder = %q, %v", c.from, refusal, err)
		}
		if b := tn.block(t); b.State != c.to || b.ClaimUID != "" || b.PodUID != "" {
			t.Errorf("%s: block %+v, want %s with no holder", c.from, b, c.to)
		}
		if e, ok := tn.revocation(t, testUID); !ok || e.Source != state.SourceClearHolder || e.Block != testBlock {
			t.Errorf("%s: revocation %+v, %t; want one of %s by %s", c.from, e, ok, testBlock, state.SourceClearHolder)
		}
		if _, _, err := tn.grantFilesOnDisk(); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: files on disk: %v", c.from, err)
		}
		if _, err := os.Lstat(filepath.Join(tn.Claims, testUID)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: config directory: %v", c.from, err)
		}
		if n := tn.storedFiles(t); n != 0 {
			t.Errorf("%s: %d stored files, want 0", c.from, n)
		}
	}
}

// A block whose relay may still run, or that is not held by the claim,
// keeps its holder and the claim is not revoked.
func TestClearHolderRefused(t *testing.T) {
	for _, c := range []struct{ state, block, uid, want string }{
		{"Starting", testBlock, testUID, "block " + testBlock + " is Starting, not Prepared, Cleaning or Cooling"},
		{"Serving", testBlock, testUID, "is Serving"},
		{"Draining", testBlock, testUID, "is Draining"},
		{"Quarantined", testBlock, testUID, "is Quarantined"},
		{"Retired", testBlock, testUID, "is Retired"},
		{"Prepared", testBlock, otherUID, "claim " + otherUID + " does not hold block " + testBlock},
		{"Prepared", "ep-000000000000000000000000", testUID, "block ep-000000000000000000000000 is not on this node"},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State = c.state
				if c.state == "Retired" {
					b.RetiredFrom = "Quarantined"
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		refusal, err := tn.clearHolder(t.Context(), c.block, c.uid)
		if err != nil || !strings.Contains(refusal, c.want) {
			t.Errorf("%s %s of %s: clearHolder = %q, %v; want a refusal with %q", c.state, c.uid, c.block, refusal, err, c.want)
		}
		if b := tn.block(t); b.State != c.state || b.ClaimUID != testUID {
			t.Errorf("%s %s of %s: block %+v, want %s held by %s", c.state, c.uid, c.block, b, c.state, testUID)
		}
		if _, ok := tn.revocation(t, c.uid); ok {
			t.Errorf("%s %s of %s: revoked", c.state, c.uid, c.block)
		}
		if _, _, err := tn.grantFilesOnDisk(); err != nil {
			t.Errorf("%s %s of %s: files on disk: %v", c.state, c.uid, c.block, err)
		}
	}
}
