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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const testMachine = "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22"

// testSocket is an abstract socket name of this test in this process only.
func testSocket(t *testing.T) string {
	return fmt.Sprintf("@dra-voip-node-test-%d-%s", os.Getpid(), t.Name())
}

func TestOpenStateFirstStart(t *testing.T) {
	dir := t.TempDir()
	lock, db, err := openState(dir, testSocket(t), testMachine)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := openState(dir, testSocket(t)+"-2", testMachine); err == nil || !strings.Contains(err.Error(), "flock") {
		t.Errorf("second open while the first holds the lock file: %v, want the flock refused", err)
	}
	if _, _, err := openState(t.TempDir(), testSocket(t), testMachine); err == nil || !strings.Contains(err.Error(), "network namespace") {
		t.Errorf("second open while the first holds the socket: %v, want the socket refused", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	// A later start opens the same database: CreateDB would refuse it.
	lock, db, err = openState(dir, testSocket(t), testMachine)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	_ = db.Close()
	_ = lock.Close()
}

func TestOpenStateLeftNewDB(t *testing.T) {
	for _, c := range []struct {
		name  string
		files []string
	}{
		{"new only", []string{state.NewDBName}},
		{"both", []string{state.NewDBName, state.DBName}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range c.files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := openState(dir, testSocket(t), testMachine)
			if err == nil || !strings.Contains(err.Error(), state.NewDBName) {
				t.Errorf("open with %q: %v, want %s refused", c.files, err, state.NewDBName)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, state.NewDBName)); string(b) != "x" {
				t.Errorf("%s changed to %q", state.NewDBName, b)
			}
			// The lock is free again.
			lock, err := state.AcquireLock(testSocket(t), filepath.Join(dir, "lock"))
			if err != nil {
				t.Fatalf("lock after a refused start: %v", err)
			}
			_ = lock.Close()
		})
	}
}

// testEO is testRecord with testBlock, owned by testMachine, never written.
func testEO() v1alpha1.EndpointOwnership {
	var eo v1alpha1.EndpointOwnership
	eo.Name = testRecord
	eo.Spec = v1alpha1.EndpointOwnershipSpec{Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4",
		Blocks: []v1alpha1.BlockEntry{{Name: testBlock, AdvertisedIP: "10.77.0.11", MediaFirst: 20000, MediaLast: 20255,
			GateIngress:   v1alpha1.ListenerSpec{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001},
			RelayBackend:  v1alpha1.ListenerSpec{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
			KamailioSetID: 1, Authority: "dra"}},
		Owners: []v1alpha1.Owner{{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 1}}}
	return eo
}

// newStartNode is a testNode on a state.db without its record, and an
// API server with testEO.
func newStartNode(t *testing.T) *testNode {
	tn := newTestNode(t)
	dir := t.TempDir()
	if err := state.CreateDB(dir, testMachine); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// The boot of the Reconciler's bootNonce, as Run stores it.
	err = state.Update(db, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}) })
	if err != nil {
		t.Fatal(err)
	}
	tn.Ledger = &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: tn.grantFiles, StartCheck: tn.recheckStart}
	cfg := tn.Reconcile.Config
	cfg.Ledger = tn.Ledger
	tn.Reconcile = reconcile.New(cfg)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	return tn
}

func (tn *testNode) gen(t *testing.T) (state.Gen, error) {
	t.Helper()
	var g state.Gen
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { g, err = tx.Gen(testRecord); return err })
	return g, err
}

func TestReconcileStartInitializesThenSyncs(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("row 6: %v", err)
	}
	g, err := tn.gen(t)
	if err != nil || g.LocalGen != 1 || g.AckedGen != 1 || g.Incarnation != 1 {
		t.Fatalf("record after row 6: %+v, %v; want incarnation 1 at generation 1", g, err)
	}
	if b := tn.block(t); b.State != "Available" {
		t.Errorf("block %s is %s, want Available", testBlock, b.State)
	}
	st := tn.api.eo.Status
	if st.Generation != 1 || st.WriterIncarnation != 1 || st.BootNonce != (ids.Nonce{9}).String() {
		t.Errorf("external status %+v; want generation 1 written by incarnation 1 with this boot's nonce", st)
	}
	// The next start of the same boot finds the record in step: row 12.
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("row 12: %v", err)
	}
	if g2, err := tn.gen(t); err != nil || g2.LocalGen != 1 || g2.AckedGen != 1 {
		t.Errorf("record after row 12: %+v, %v; want generation 1", g2, err)
	}
}

// A first initialization whose witness request fails is done on the next
// round: the generation the failed one took is not left unsynced.
func TestReconcileStartRetriesInit(t *testing.T) {
	tn := newStartNode(t)
	tn.api.statusErrs = 1
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("first round: %v, want a retry", err)
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("second round: %v", err)
	}
	if g, err := tn.gen(t); err != nil || g.LocalGen != 1 || g.AckedGen != 1 || tn.api.eo.Status.Generation != 1 {
		t.Errorf("record %+v, %v, external generation %d; want generation 1 on both sides", g, err, tn.api.eo.Status.Generation)
	}
}

// A first initialization whose CAS took effect without an answer is
// committed on the next round (row 5).
func TestReconcileStartCompletesInit(t *testing.T) {
	tn := newStartNode(t)
	tn.api.lostCAS = 1
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("second round: %v", err)
	}
	if g, err := tn.gen(t); err != nil || g.LocalGen != 1 || g.AckedGen != 1 || tn.api.eo.Status.Generation != 1 {
		t.Errorf("record %+v, %v, external generation %d; want generation 1 on both sides", g, err, tn.api.eo.Status.Generation)
	}
}

// A crash between an initialization's intent and its CAS leaves the
// intent open, unsent or sent without effect. Later rounds settle it and
// initialize the record.
func TestReconcileStartInitLeftOpen(t *testing.T) {
	for _, st := range []reconcile.IntentState{reconcile.Written, reconcile.Sent} {
		tn := newStartNode(t)
		// A first try whose witness request failed stores the record.
		tn.api.statusErrs = 1
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
			t.Fatalf("state %d: first try: %v, want a retry", st, err)
		}
		in := reconcile.Intent{TxnID: ids.TxnID{7}, Kind: reconcile.Init6, Init: true, TargetGen: 1, BaseRV: tn.api.eo.ResourceVersion, State: st}
		err := tn.Ledger.Update(func(tx reconcile.Tx) error {
			if err := tx.WriteIntent(in); err != nil || st != reconcile.Sent {
				return err
			}
			w, err := tx.NextWriteID()
			if err != nil {
				return err
			}
			return tx.AddAttempt(in.TxnID, w)
		})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			err = tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
		}
		if g, gerr := tn.gen(t); err != nil || g.LocalGen != 1 || g.AckedGen != 1 || tn.api.eo.Status.Generation != 1 {
			t.Errorf("state %d: second round %v, record %+v, %v, external generation %d; want generation 1 on both sides",
				st, err, g, gerr, tn.api.eo.Status.Generation)
		}
	}
}

func TestReconcileStartRefusesOtherRows(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(tn *testNode)
		row  int
	}{
		{"written before", func(tn *testNode) { tn.api.eo.Status.Generation, tn.api.eo.Status.WriterIncarnation = 3, 1 }, 9},
		{"socket on the block", func(tn *testNode) {
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 5)}
		}, 9},
		{"other machine", func(tn *testNode) { tn.api.eo.Spec.Owners[0].MachineUUID = testUID }, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newStartNode(t)
			c.edit(tn)
			err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
			var row *RowError
			if !errors.As(err, &row) || row.Row != c.row {
				t.Fatalf("reconcileStart: %v, want row %d refused", err, c.row)
			}
			if _, err := tn.gen(t); err == nil {
				t.Error("a refused row stored the record")
			}
		})
	}
}

func TestReconcileStartWaitsForScan(t *testing.T) {
	tn := newStartNode(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.TCP: {}}
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("with an incomplete scan: %v, want a retry", err)
	}
}

// An AuthorizeStart whose CAS took effect without an answer is committed
// at start while its caller runs, and abandoned once it has ended (row 5).
func TestReconcileStartAuthorizeRow5(t *testing.T) {
	for _, c := range []struct {
		alive bool
		want  string
	}{{true, "Starting"}, {false, "Prepared"}} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		tn.api.lostCAS = 1
		if r := tn.authorize(t); r.Result != authority.Unavailable {
			t.Fatalf("alive %v: reply %+v, want Unavailable", c.alive, r)
		}
		tn.Alive = func(proc.Identity) (bool, error) { return c.alive, nil }
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}) })
		if err != nil {
			t.Fatal(err)
		}
		ext := tn.api.eo.DeepCopy()
		if err := tn.reconcileStart(context.Background(), ext); err != nil {
			t.Fatalf("alive %v: reconcileStart: %v", c.alive, err)
		}
		g, err := tn.gen(t)
		if want := uint64(ext.Status.Generation); err != nil || g.LocalGen != want || g.AckedGen != want {
			t.Errorf("alive %v: gens local %d acked %d, %v; want %d", c.alive, g.LocalGen, g.AckedGen, err, want)
		}
		if b := tn.block(t); b.State != c.want {
			t.Errorf("alive %v: block %s, want %s", c.alive, b.State, c.want)
		}
	}
}

// A restart writes a held claim's files back from state.db and serves its
// socket; a revoked holder gets neither.
func TestRebuildHeldClaims(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		ep, cdi, err := tn.grantFilesOnDisk()
		if err != nil {
			t.Fatal(err)
		}
		tn.stopServing(testUID)
		if err := errors.Join(os.RemoveAll(filepath.Join(tn.Claims, testUID)), os.Remove(filepath.Join(tn.CDI, files.CDIFileName(testUID)))); err != nil {
			t.Fatal(err)
		}
		if revoke {
			tn.setBlock(t, "Prepared", true)
		}
		if err := tn.rebuild(t.Context()); err != nil {
			t.Fatalf("revoked %v: %v", revoke, err)
		}
		ep2, cdi2, err := tn.grantFilesOnDisk()
		_, askErr := tn.ask(testUID)
		switch {
		case revoke && (err == nil || askErr == nil):
			t.Errorf("revoked holder: files %v, socket %v; want neither", err, askErr)
		case !revoke && (err != nil || !bytes.Equal(ep, ep2) || !bytes.Equal(cdi, cdi2) || askErr != nil):
			t.Errorf("held claim: files %v (same %v %v), socket %v; want the stored bytes and the socket",
				err, bytes.Equal(ep, ep2), bytes.Equal(cdi, cdi2), askErr)
		}
	}
}

// An Unprepare during the CAS of an AuthorizeStart abandons the intent,
// whose CAS still takes effect. The next start finds that txnID on the
// record: row 11 takes the larger generations and goes on to row 12.
func TestReconcileStartRow11(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		if err := tn.unprepare(t, testUID); err != nil {
			t.Errorf("Unprepare in the CAS: %v", err)
		}
	}
	if r := tn.authorize(t); r.Result == authority.OK {
		t.Fatalf("reply %+v, want a refusal", r)
	}
	if err := tn.Reconcile.SyncTightenings(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}, FirstSeen: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	ext := tn.api.eo.DeepCopy()
	if err := tn.reconcileStart(context.Background(), ext); err != nil {
		t.Fatalf("reconcileStart: %v", err)
	}
	g, err := tn.gen(t)
	if want := uint64(ext.Status.Generation); err != nil || g.LocalGen < want || g.AckedGen != want {
		t.Errorf("gens local %d acked %d, %v; want acked %d", g.LocalGen, g.AckedGen, err, want)
	}
	if b := tn.block(t); b.State != "Cleaning" || b.Epoch != (ids.EpochID{}) {
		t.Errorf("block %s with epoch %v, want Cleaning with none", b.State, b.Epoch)
	}
}

// reboot moves tn to boot otherUID with nonce 10, after boot testUID with
// nonce 9, which wrote the record.
func (tn *testNode) reboot(t *testing.T) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return errors.Join(tx.AddBoot(testUID, state.Boot{Nonce: ids.Nonce{9}}), tx.AddBoot(otherUID, state.Boot{Nonce: ids.Nonce{10}}))
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.BootID = otherUID
	cfg := tn.Reconcile.Config
	cfg.BootNonce = ids.Nonce{10}
	tn.Reconcile = reconcile.New(cfg)
}

// A grant and a cooled block's relaxation of an earlier boot, whose CAS
// took effect without an answer, are abandoned at start with the grant's
// files, and the record gets this boot's nonce.
func TestReconcileStartEarlierBootRelaxation(t *testing.T) {
	for _, c := range []struct {
		name  string
		leave func(*testNode) error
		want  string
	}{
		{"grant", func(tn *testNode) error {
			_, err := tn.prepare(t)
			return errors.Join(err, os.Mkdir(filepath.Join(tn.Claims, testUID), 0o700),
				os.WriteFile(filepath.Join(tn.CDI, files.CDIFileName(testUID)), nil, 0o600))
		}, "Available"},
		{"cooled", func(tn *testNode) error {
			tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
			return tn.FinishCooling(t.Context())
		}, "Cooling"},
	} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		if c.name == "cooled" {
			tn.cooling(t, 0)
		}
		tn.api.lostCAS = 1
		if err := c.leave(tn); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("%s: %v, want an unknown CAS outcome", c.name, err)
		}
		tn.reboot(t)
		ext := tn.api.eo.DeepCopy()
		if err := tn.reconcileStart(t.Context(), ext); err != nil {
			t.Errorf("%s: reconcileStart: %v", c.name, err)
			continue
		}
		err := tn.Ledger.Update(func(tx reconcile.Tx) error {
			open, err := tx.Intents()
			if i := slices.IndexFunc(open, func(in reconcile.Intent) bool { return !in.Abandoned }); i >= 0 {
				t.Errorf("%s: intent %+v is open", c.name, open[i])
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		g, err := tn.gen(t)
		if want := uint64(ext.Status.Generation); err != nil || g.LocalGen != want || g.AckedGen != want {
			t.Errorf("%s: gens local %d acked %d, %v; want %d", c.name, g.LocalGen, g.AckedGen, err, want)
		}
		if b := tn.block(t); b.State != c.want || tn.api.eo.Status.BootNonce != (ids.Nonce{10}).String() {
			t.Errorf("%s: block %s, record's nonce %s; want %s and this boot's", c.name, b.State, tn.api.eo.Status.BootNonce, c.want)
		}
		_, cfgErr := os.Lstat(filepath.Join(tn.Claims, testUID))
		if _, err := os.Lstat(filepath.Join(tn.CDI, files.CDIFileName(testUID))); !errors.Is(err, fs.ErrNotExist) || !errors.Is(cfgErr, fs.ErrNotExist) {
			t.Errorf("%s: CDI spec %v, config directory %v; want both gone", c.name, err, cfgErr)
		}
	}
}

// An AuthorizeStart of an earlier boot, whose CAS took effect without an
// answer, is abandoned at start, and its block goes to Quarantined under
// the intent's epoch.
func TestReconcileStartEarlierBootAuthorize(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.lostCAS = 1
	if r := tn.authorize(t); r.Result != authority.Unavailable {
		t.Fatalf("reply %+v, want Unavailable", r)
	}
	var in reconcile.Intent
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		open, err := tx.Intents()
		if len(open) == 1 {
			in = open[0]
		}
		return err
	})
	if err != nil || in.Kind != reconcile.AuthorizeStart {
		t.Fatalf("intent %+v, %v; want one AuthorizeStart", in, err)
	}
	tn.reboot(t)
	tn.dumps = nil
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatalf("reconcileStart: %v", err)
	}
	err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e, ok, err := tx.Epoch(testRecord, in.Body.Epoch)
		if b, _, _ := tx.Block(testRecord, testBlock); b.State != "Quarantined" || b.Epoch != in.Body.Epoch || !ok || e.BootID != testUID {
			t.Errorf("block %s with epoch %v, epoch %+v stored %v; want Quarantined with %v of boot %s", b.State, b.Epoch, e, ok, in.Body.Epoch, testUID)
		}
		if abandoned, _ := tx.Abandoned(testRecord, in.TxnID); !abandoned {
			t.Error("the AuthorizeStart is not abandoned")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A relay authorized in an earlier boot ended with it: at start its epoch
// ends and its Starting block goes to Quarantined, since a Confirm may
// have started its RTPengine.
func TestRewatchEarlierBoot(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	tn.relays = nil
	tn.reboot(t)
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b, end := tn.block(t), tn.ended(t, epoch); b.State != "Quarantined" || b.Epoch != epoch || end == "" || len(tn.relays) != 0 {
		t.Errorf("block %s with epoch %v, end %q, %d relays watched; want Quarantined with %v, ended and none", b.State, b.Epoch, end, len(tn.relays), epoch)
	}
}

// A record that carries an earlier boot's bootNonce, as after a restore
// of etcd to before the boot, gets this boot's back once the table finds
// it normal and no intent is open, also with a tightening to sync.
func TestWriteBackNonce(t *testing.T) {
	quarantine := reconcile.Change{Block: testBlock, ToState: "Quarantined", Reason: "BootChange"}
	for _, c := range []struct {
		name  string
		setup func(*testNode) error
		want  ids.Nonce
	}{
		{"earlier boot", func(*testNode) error { return nil }, ids.Nonce{10}},
		{"tightening not synced", func(tn *testNode) error {
			return tn.Ledger.Update(func(tx reconcile.Tx) error { return tn.Reconcile.Tighten(tx, quarantine) })
		}, ids.Nonce{10}},
		{"intent open", func(tn *testNode) error {
			return tn.Ledger.Update(func(tx reconcile.Tx) error {
				in := reconcile.Intent{TxnID: ids.TxnID{1}, Kind: reconcile.AddBlock, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
				return tx.WriteIntent(in)
			})
		}, ids.Nonce{9}},
		{"foreign bootNonce", func(tn *testNode) error {
			st := tn.api.eo.Status
			st.BootNonce = ids.Nonce{7}.String()
			tn.api.put(st)
			return nil
		}, ids.Nonce{7}},
	} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		tn.reboot(t)
		if err := c.setup(tn); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := tn.writeBackNonce(t.Context()); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := tn.api.eo.Status.BootNonce; got != c.want.String() {
			t.Errorf("%s: record's bootNonce %s, want %s", c.name, got, c.want)
		}
		// Only this boot's bootNonce lets the tightening sync.
		if err := tn.Reconcile.SyncTightenings(t.Context()); c.want == (ids.Nonce{10}) && err != nil {
			t.Errorf("%s: sync after the write-back: %v", c.name, err)
		}
	}
}
