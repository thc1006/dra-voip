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
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// The CDI spec and config directory of a claim state.db does not know,
// or knows only by an ended epoch, move to the archive; those of a claim
// that holds a block, has an epoch not ended or an open grant intent stay
// (decision 22).
func TestArchiveOrphans(t *testing.T) {
	tn := newTestNode(t)
	const held, live, ended, unknown = "9f8e7d6c-5b4a-4392-8170-6f5e4d3c2b1a", "2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e",
		"3c4d5e6f-7a8b-4c9d-8e1f-2a3b4c5d6e7f", "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	tn.openGrant(t, reconcile.Sent)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return errors.Join(tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.ClaimUID = held; return nil }),
			tx.AddEpoch(testRecord, ids.EpochID{4}, state.Epoch{Block: testBlock, ClaimUID: live, BootID: testUID}),
			tx.AddEpoch(testRecord, ids.EpochID{5}, state.Epoch{Block: testBlock, ClaimUID: ended, BootID: testUID, End: "exited"}))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{testUID, held, live, ended, unknown} {
		writeClaimFiles(t, tn, uid)
	}
	arch, err := tn.archiveOrphans(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		uid   string
		moved bool
	}{{testUID, false}, {held, false}, {live, false}, {ended, true}, {unknown, true}} {
		in, out := []string{filepath.Join(tn.CDI, files.CDIFileName(c.uid)), filepath.Join(tn.Claims, c.uid, "endpoint.json")},
			[]string{filepath.Join(arch, files.CDIFileName(c.uid)), filepath.Join(arch, c.uid, "endpoint.json")}
		if c.moved {
			in, out = out, in
		}
		for _, p := range in {
			if b, err := os.ReadFile(p); err != nil || string(b) != c.uid {
				t.Errorf("%s: %q, %v; want it there", p, b, err)
			}
		}
		for _, p := range out {
			if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s is there: %v", p, err)
			}
		}
	}
}

// writeClaimFiles writes a CDI spec and a config directory of claim uid.
func writeClaimFiles(t *testing.T, tn *testNode, uid string) {
	t.Helper()
	err := errors.Join(os.WriteFile(filepath.Join(tn.CDI, files.CDIFileName(uid)), []byte(uid), 0o644),
		os.Mkdir(filepath.Join(tn.Claims, uid), 0o700),
		os.WriteFile(filepath.Join(tn.Claims, uid, "endpoint.json"), []byte(uid), 0o600))
	if err != nil {
		t.Fatal(err)
	}
}
