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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/state"
)

// authorize asks for testUID's start from this process.
func (tn *testNode) authorize(t *testing.T) authority.Reply {
	t.Helper()
	return claimSocket{tn.Node, testUID}.AuthorizeStart(context.Background(), authority.Caller{PID: os.Getpid()})
}

// mustPrepare grants testBlock to testUID through the API.
func (tn *testNode) mustPrepare(t *testing.T) {
	t.Helper()
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorizeStartStarts(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	r := tn.authorize(t)
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil {
		t.Fatalf("reply %+v, %v", r, err)
	}
	if b := tn.block(t); b.State != "Starting" || b.Epoch != epoch || b.ClaimUID != testUID {
		t.Errorf("block %s with epoch %v held by %q, want Starting with %v", b.State, b.Epoch, b.ClaimUID, epoch)
	}
	err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e, ok, err := tx.Epoch(testRecord, epoch)
		want := state.Epoch{Block: testBlock, ClaimUID: testUID, CallerPID: uint32(os.Getpid()), CallerStart: 7, BootID: testUID}
		if !ok || e != want {
			t.Errorf("epoch %+v, want %+v", e, want)
		}
		if open, _ := tx.Intents(testRecord); len(open) != 0 {
			t.Errorf("intents %+v", open)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `"kind":"authorize-result","data":{"claim":"` + testUID + `","detail":"","epoch":"` + r.Epoch + `","result":"OK"}`
	if !strings.Contains(tn.log.String(), want) {
		t.Errorf("events %q, want %s", tn.log.String(), want)
	}
}

// Rows 2 to 4 of the table: a revoked claim that was authorized gets
// AlreadyAuthorized, not Revoked.
func TestAuthorizeRefusals(t *testing.T) {
	for _, c := range []struct {
		name    string
		prepare bool
		state   string
		revoke  bool
		epoch   bool
		want    string
	}{
		{"never granted", false, "Available", false, false, authority.NotPrepared},
		{"not Prepared", true, "Cooling", false, false, authority.NotPrepared},
		{"revoked", true, "Prepared", true, false, authority.Revoked},
		{"authorized", true, "Starting", false, true, authority.AlreadyAuthorized},
		{"authorized and revoked", true, "Starting", true, true, authority.AlreadyAuthorized},
	} {
		tn := newTestNode(t)
		if c.prepare {
			tn.prepared(t)
		}
		tn.setBlock(t, c.state, c.revoke)
		if c.epoch {
			tn.addEpoch(t, testUID)
		}
		before := tn.block(t)
		if r := tn.authorize(t); r.Result != c.want {
			t.Errorf("%s: reply %+v, want %s", c.name, r, c.want)
		}
		if b := tn.block(t); b.State != before.State || b.Epoch != before.Epoch {
			t.Errorf("%s: block %s with epoch %v, want it unchanged", c.name, b.State, b.Epoch)
		}
	}
}

// addEpoch records that uid was authorized on testBlock.
func (tn *testNode) addEpoch(t *testing.T, uid string) ids.EpochID {
	t.Helper()
	epoch := ids.EpochID{3}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if err := tx.AddEpoch(testRecord, epoch, state.Epoch{Block: testBlock, ClaimUID: uid, BootID: testUID}); err != nil {
			return err
		}
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.Epoch = epoch
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return epoch
}

// The detail of CallerRejected names the check that failed (Review Focus 1).
func TestCallerRejectedNamesFailedCheck(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	host, err := proc.SelfNetNS()
	if err != nil {
		t.Fatal(err)
	}
	other := func(int) (string, error) { return "0::/kubepods/pod" + testUID + "/x\n", nil }
	tn.Caller = func(pidfd, pid int, podUID string) (proc.Identity, error) {
		return proc.CheckCaller(pidfd, pid, podUID, proc.ProbeNetNSMode(), host, other)
	}
	pidfd, err := proc.PidfdOpen(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.NewFile(uintptr(pidfd), "pidfd").Close() }()
	r := claimSocket{tn.Node, testUID}.AuthorizeStart(context.Background(), authority.Caller{Pidfd: pidfd, PID: os.Getpid()})
	if r.Result != authority.CallerRejected || !strings.Contains(r.Detail, "caller check cgroup") {
		t.Errorf("reply %+v, want CallerRejected naming the cgroup check", r)
	}
	if b := tn.block(t); b.State != "Prepared" {
		t.Errorf("block %s, want Prepared", b.State)
	}
}
