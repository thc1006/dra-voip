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
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeExternal is an API server that only answers reads, with eo.
type fakeExternal struct{ eo v1alpha1.EndpointOwnership }

func (f *fakeExternal) Get(context.Context, string) (*v1alpha1.EndpointOwnership, time.Time, error) {
	return f.eo.DeepCopy(), time.Now(), nil
}

func (f *fakeExternal) UpdateStatus(context.Context, *v1alpha1.EndpointOwnership, string) (*v1alpha1.EndpointOwnership, error) {
	return nil, errors.New("fakeExternal: no writes")
}

func (f *fakeExternal) Watch(context.Context, string, string) (<-chan *v1alpha1.EndpointOwnership, error) {
	return nil, errors.New("fakeExternal: no watch")
}

// testNode is a Node on testDB, with testBlock Available and its events
// in log.
type testNode struct {
	*Node
	log bytes.Buffer
	api fakeExternal
}

func newTestNode(t *testing.T) *testNode {
	t.Helper()
	db := testDB(t)
	addBlock(t, db)
	tn := &testNode{}
	root := t.TempDir()
	n := &Node{Record: testRecord, BootID: testUID, Boottime: func() int64 { return 42 },
		Claims: filepath.Join(root, "claims"), Journal: filepath.Join(root, "journal"), CDI: filepath.Join(root, "cdi"),
		RelayUID: os.Getuid(), Namespaces: []string{"voip-demo"}}
	for _, d := range []string{n.Claims, n.Journal, n.CDI} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	n.Events = events.New(&tn.log, testUID, func() (int64, int64) { return 0, 0 })
	n.Ledger = &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: n.grantFiles}
	n.Reconcile = reconcile.New(reconcile.Config{Name: testRecord, Ledger: n.Ledger, External: &tn.api})
	tn.Node = n
	return tn
}

// block reads testBlock.
func (tn *testNode) block(t *testing.T) state.BlockRecord {
	t.Helper()
	var b state.BlockRecord
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		var err error
		b, _, err = tx.Block(testRecord, testBlock)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCommitBlockStateWritesEvent(t *testing.T) {
	tn := newTestNode(t)
	err := tn.commitBlockState(context.Background(), testBlock, "Cleaning", func(*ledgerTx) error { return errors.New("no") })
	if err == nil || tn.block(t).State != "Available" || tn.log.Len() != 0 {
		t.Fatalf("failed change: %v, block %s, events %q", err, tn.block(t).State, tn.log.String())
	}
	if err := tn.commitBlockState(context.Background(), testBlock, "Cleaning", func(*ledgerTx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Cleaning" || b.StateBootID != testUID || b.StateBoottime != 42 {
		t.Errorf("block %+v, want Cleaning since boottime 42 of boot %s", b, testUID)
	}
	want := `"kind":"block-state","data":{"block":"` + testBlock + `","from":"Available","to":"Cleaning"}`
	if !strings.Contains(tn.log.String(), want) {
		t.Errorf("events %q, want %s", tn.log.String(), want)
	}
}

func TestGrantFilesFromBlock(t *testing.T) {
	tn := newTestNode(t)
	var got state.GrantFiles
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if _, err := tn.grantFiles(tx, reconcile.Body{Block: "ep-000000000000000000000000", ClaimUID: testUID}); err == nil {
			t.Error("files of a block that is not there")
		}
		var err error
		got, err = tn.grantFiles(tx, reconcile.Body{Block: testBlock, ClaimUID: testUID})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := files.DecodeEndpointJSON(bytes.TrimSuffix(got.Endpoint, []byte("\n")))
	if err != nil || e.DeviceName != testBlock || e.ClaimUID != testUID {
		t.Errorf("endpoint.json %+v, %v; want block %s of claim %s", e, err, testBlock, testUID)
	}
	if cdi, _, _ := files.CDISpec(testUID); !bytes.Equal(got.CDI, cdi) {
		t.Errorf("CDI spec %q, want %q", got.CDI, cdi)
	}
}

// The claim and block are checked again where the grant intent is written.
func TestGrantFilesRecheck(t *testing.T) {
	for _, c := range []struct {
		state, holder string
		revoke        bool
		want          string
	}{
		{"Available", "", true, ClaimRevoked},
		{"Cooling", "", false, "is Cooling"},
		{"Available", testPod, false, "held by"},
	} {
		tn := newTestNode(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			if c.revoke {
				if _, err := tx.AddClaim(state.Revoked, testUID, state.ClaimEntry{Source: state.SourceUnprepare}); err != nil {
					return err
				}
			}
			err := tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State, b.ClaimUID = c.state, c.holder
				return nil
			})
			if err != nil {
				return err
			}
			if _, err := tn.grantFiles(tx, reconcile.Body{Block: testBlock, ClaimUID: testUID}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s held by %q, revoked %v: %v, want %q", c.state, c.holder, c.revoke, err, c.want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
