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
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// authorize asks for testUID's start from this process.
func (tn *testNode) authorize(t *testing.T) authority.Reply {
	t.Helper()
	return claimSocket{tn.Node, testUID}.AuthorizeStart(context.Background(), authority.Caller{PID: os.Getpid()}, 1)
}

// An epoch keeps the protocol of its AuthorizeStart; one whose intent was
// written under schema 1, with none, is of v 1.
func TestEpochProtocol(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	r := claimSocket{tn.Node, testUID}.AuthorizeStart(context.Background(), authority.Caller{PID: os.Getpid()}, 2)
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil {
		t.Fatalf("reply %+v, %v", r, err)
	}
	if e := tn.epochOf(t, epoch); e.Proto != 2 {
		t.Errorf("epoch of v 2 has protocol %d", e.Proto)
	}
	old := ids.EpochID{7}
	err = tn.Ledger.update(context.Background(), func(tx *ledgerTx) error {
		return tn.Node.addEpoch(tx, reconcile.Body{Block: testBlock, ClaimUID: testUID, Epoch: old, CallerBootID: testUID})
	})
	if e := tn.epochOf(t, old); err != nil || e.Proto != 1 {
		t.Errorf("epoch of an intent without a protocol: protocol %d, %v; want 1", e.Proto, err)
	}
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
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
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
		want := state.Epoch{Block: testBlock, ClaimUID: testUID, CallerPID: uint32(os.Getpid()), CallerStart: 7, BootID: testUID,
			RelayEpoch: v1alpha1.RelayEpochName("worker-a", testBlock, r.Epoch, false), Proto: 1}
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
	r := claimSocket{tn.Node, testUID}.AuthorizeStart(context.Background(), authority.Caller{Pidfd: pidfd, PID: os.Getpid()}, 1)
	if r.Result != authority.CallerRejected || !strings.Contains(r.Detail, "caller check cgroup") {
		t.Errorf("reply %+v, want CallerRejected naming the cgroup check", r)
	}
	if b := tn.block(t); b.State != "Prepared" {
		t.Errorf("block %s, want Prepared", b.State)
	}
}

// ownSocket returns the inode of a UDP socket this process holds.
func ownSocket(t *testing.T) uint64 {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	testProcs(t, os.Getpid())
	f, err := c.File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino
}

// gateDump is a complete UDP dump with one socket on addr.
func gateDump(addr string, inode uint64) sockdiag.Dump {
	return sockdiag.Dump{Complete: true, Sockets: []sockdiag.Socket{{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort(addr), Inode: inode}}}
}

// Rows 5 to 7 of the table, the gateIngress rules of Review Focus 4
// among them.
func TestAuthorizeScanAndRetired(t *testing.T) {
	own := ownSocket(t)
	tcp := func(addr string, inode uint64) sockdiag.Dump {
		return sockdiag.Dump{Complete: true, Sockets: []sockdiag.Socket{{Proto: sockdiag.TCP, Local: netip.MustParseAddrPort(addr), Inode: inode}}}
	}
	gate := gateDump("10.77.0.11:25001", own)
	two := gateDump("10.77.0.11:25001", own)
	two.Sockets = append(two.Sockets, gateDump("0.0.0.0:25001", 77).Sockets...)
	media := gateDump("10.77.0.11:20010", 77)
	media.Sockets = append(media.Sockets, gate.Sockets...)
	orphan := gateDump("10.77.0.11:25001", own)
	orphan.Sockets = append(orphan.Sockets, gateDump("10.77.0.11:25001", 0).Sockets...)
	for _, c := range []struct {
		name    string
		retired bool
		udp     sockdiag.Dump
		tcp     sockdiag.Dump
		want    string
	}{
		{"retired", true, gate, tcp("10.9.9.9:1", 5), authority.Retired},
		{"media", false, media, tcp("10.9.9.9:1", 5), authority.SocketConflict},
		{"relayBackend", false, gate, tcp("127.0.0.1:26001", 5), authority.SocketConflict},
		{"relayBackend orphan", false, gate, tcp("127.0.0.1:26001", 0), authority.Unavailable},
		{"incomplete", false, sockdiag.Dump{Sockets: gate.Sockets}, tcp("10.9.9.9:1", 5), authority.Unavailable},
		{"no gateIngress socket", false, gateDump("10.9.9.9:1", 5), tcp("10.9.9.9:1", 5), authority.Unavailable},
		{"two on gateIngress", false, two, tcp("10.9.9.9:1", 5), authority.SocketConflict},
		{"orphan on gateIngress", false, orphan, tcp("10.9.9.9:1", 5), authority.Unavailable},
		{"gateIngress on 0.0.0.0", false, gateDump("0.0.0.0:25001", own), tcp("10.9.9.9:1", 5), authority.SocketConflict},
		{"gateIngress not the caller's", false, gateDump("10.77.0.11:25001", 77), tcp("10.9.9.9:1", 5), authority.SocketConflict},
		{"gateIngress mapped into IPv6", false, gateDump("[::ffff:10.77.0.11]:25001", own), tcp("10.9.9.9:1", 5), authority.OK},
	} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.api.eo.Spec.Blocks = []v1alpha1.BlockEntry{{Name: testBlock, Retired: c.retired}}
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: c.udp, sockdiag.TCP: c.tcp}
		r := tn.authorize(t)
		if r.Result != c.want {
			t.Errorf("%s: reply %+v, want %s", c.name, r, c.want)
		}
		if want := map[bool]string{true: "Starting", false: "Prepared"}[c.want == authority.OK]; tn.block(t).State != want {
			t.Errorf("%s: block %s, want %s", c.name, tn.block(t).State, want)
		}
	}
}

// Row 1 of the table: the process that got the epoch gets it again; any
// other process gets AlreadyAuthorized.
func TestAuthorizeSameProcessAgain(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	first := tn.authorize(t)
	if again := tn.authorize(t); again.Result != authority.OK || again.Epoch != first.Epoch {
		t.Errorf("again: reply %+v, want epoch %s", again, first.Epoch)
	}
	tn.Caller = func(_, pid int, _ string) (proc.Identity, error) {
		return proc.Identity{PID: pid, StartTicks: 8, BootID: testUID, PIDNamespace: 1}, nil
	}
	if other := tn.authorize(t); other.Result != authority.AlreadyAuthorized {
		t.Errorf("other process: reply %+v, want AlreadyAuthorized", other)
	}
	if b := tn.block(t); b.Epoch.String() != first.Epoch {
		t.Errorf("block epoch %v, want %s", b.Epoch, first.Epoch)
	}
}

// Kubelet may start a Pod with the CDI device of an earlier allocation
// without calling the driver: Pod B presents the device of claim C, which
// Pod A holds and started on. B gets no start, and the block's record,
// here and on the API, stays as it is.
func TestAuthorizeOtherPodPresentsDevice(t *testing.T) {
	tn := newTestNode(t)
	pod := testPod // of the process that asks
	tn.Caller = func(_, pid int, podUID string) (proc.Identity, error) {
		if pod != podUID {
			return proc.Identity{}, fmt.Errorf("caller in Pod %s, not %s", pod, podUID)
		}
		return proc.Identity{PID: pid, StartTicks: 7, BootID: testUID, PIDNamespace: 1}, nil
	}
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	if r := tn.authorize(t); r.Result != authority.OK {
		t.Fatalf("Pod A: reply %+v", r)
	}
	before, versions := tn.block(t), len(tn.api.history)
	pod = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	if r := tn.authorize(t); r.Result != authority.CallerRejected && r.Result != authority.AlreadyAuthorized {
		t.Errorf("Pod B: reply %+v, want %s or %s", r, authority.CallerRejected, authority.AlreadyAuthorized)
	}
	if b := tn.block(t); !reflect.DeepEqual(b, before) || len(tn.api.history) != versions {
		t.Errorf("block %+v with %d record versions, want %+v with %d", b, len(tn.api.history), before, versions)
	}
}

// An AuthorizeStart whose CAS answer was lost is settled when its relay
// asks again, whether or not a round has sent the CAS again first. Another
// process of the Pod that asks first is not given that start.
func TestAuthorizeAfterLostCAS(t *testing.T) {
	for _, c := range []struct{ round, other bool }{{false, false}, {true, false}, {false, true}} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		tn.api.lostCAS = 1
		if r := tn.authorize(t); r.Result != authority.Unavailable {
			t.Fatalf("%+v: first request %+v, want Unavailable", c, r)
		}
		if c.round {
			_ = tn.Reconcile.SyncTightenings(context.Background())
		}
		if c.other {
			caller := tn.Caller
			tn.Caller = func(_, pid int, _ string) (proc.Identity, error) {
				return proc.Identity{PID: pid, StartTicks: 8, BootID: testUID, PIDNamespace: 1}, nil
			}
			if r := tn.authorize(t); r.Result != authority.Unavailable || tn.block(t).State != "Prepared" {
				t.Errorf("%+v: another process: %+v, block %s; want Unavailable and Prepared", c, r, tn.block(t).State)
			}
			tn.Caller = caller
		}
		r := tn.authorize(t)
		epoch, err := ids.ParseEpochID(r.Epoch)
		if r.Result != authority.OK || err != nil {
			t.Fatalf("%+v: the relay asks again: %+v, %v", c, r, err)
		}
		if b := tn.block(t); b.State != "Starting" || b.Epoch != epoch {
			t.Errorf("%+v: block %s with epoch %v, want Starting with %v", c, b.State, b.Epoch, epoch)
		}
		err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			open, err := tx.Intents(testRecord)
			if len(open) != 0 {
				t.Errorf("%+v: intents %+v, want none", c, open)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A start whose intent was abandoned, as by a quarantine of the block, does
// not commit.
func TestCommitAuthorizeAbandoned(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	in := reconcile.Intent{TxnID: ids.TxnID{8}, Kind: reconcile.AuthorizeStart, TargetGen: 9, State: reconcile.Confirmed,
		Body: reconcile.Body{Block: testBlock, ToState: "Starting", ClaimUID: testUID, PodUID: testPod, Epoch: ids.EpochID{3},
			CallerPID: 1, CallerStart: 7, CallerBootID: testUID}}
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		_, acked, err := tx.Gens()
		return errors.Join(err, tx.SetGens(in.TargetGen, acked), tx.WriteIntent(in), tx.Abandon(in.TxnID))
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.setBlock(t, "Quarantined", false)
	err = tn.commitAuthorize(t.Context(), in)
	if err == nil || !strings.Contains(err.Error(), "not confirmed and open") || tn.block(t).State != "Quarantined" {
		t.Errorf("commitAuthorize: %v, block %s; want the intent refused, Quarantined", err, tn.block(t).State)
	}
}

// A scan of gateIngress alone that is incomplete may miss another socket,
// so the start waits.
func TestAuthorizeWaitsForGateScan(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	gate := gateDump("10.77.0.11:25001", ownSocket(t))
	gate.Complete = false
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gate}
	tn.DumpPorts = func(_ context.Context, _ sockdiag.Proto, _ netip.Addr, first, _ uint16) (sockdiag.Dump, error) {
		return sockdiag.Dump{Complete: first != 25001}, nil
	}
	if r := tn.authorize(t); r.Result != authority.Unavailable || tn.block(t).State != "Prepared" {
		t.Errorf("reply %+v, block %s; want %s, Prepared", r, tn.block(t).State, authority.Unavailable)
	}
}

// After a lost CAS answer, the relay ends and a new process of its Pod
// asks: the ended caller's start is abandoned without its CAS sent again,
// and the new process gets one of its own.
func TestAuthorizeAfterCallerEnded(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.casErrs = 1
	if r := tn.authorize(t); r.Result != authority.Unavailable {
		t.Fatalf("first request %+v, want Unavailable", r)
	}
	tn.Caller = func(_, pid int, _ string) (proc.Identity, error) {
		return proc.Identity{PID: pid, StartTicks: 8, BootID: testUID, PIDNamespace: 1}, nil
	}
	tn.Alive = func(id proc.Identity) (bool, error) { return id.StartTicks == 8, nil }
	cas := 0
	tn.api.onCAS = func() { cas++ }
	var r authority.Reply
	for range 2 {
		r = tn.authorize(t)
	}
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil || cas != 1 {
		t.Fatalf("the new process asks twice: %+v, %v, %d CASes; want OK after its own", r, err, cas)
	}
	err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e, _, err := tx.Epoch(testRecord, epoch)
		if b, _, _ := tx.Block(testRecord, testBlock); b.State != "Starting" || b.Epoch != epoch || e.CallerStart != 8 {
			t.Errorf("block %s with epoch %v of caller start %d, want Starting with %v of start 8", b.State, b.Epoch, e.CallerStart, epoch)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The round sends a start's CAS of unknown outcome again while its caller
// runs, and abandons the start without a CAS once the caller has ended.
func TestSyncTighteningsAuthorizeCaller(t *testing.T) {
	for _, c := range []struct {
		alive     bool
		cas       int
		abandoned bool
	}{{true, 1, false}, {false, 0, true}} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		tn.api.casErrs = 1
		if r := tn.authorize(t); r.Result != authority.Unavailable {
			t.Fatalf("%+v: reply %+v, want Unavailable", c, r)
		}
		tn.Alive = func(proc.Identity) (bool, error) { return c.alive, nil }
		cas := 0
		tn.api.onCAS = func() { cas++ }
		err := tn.Reconcile.SyncTightenings(t.Context())
		var in reconcile.Intent
		err = errors.Join(err, tn.Ledger.view(func(tx *ledgerTx) error {
			open, err := tx.Intents()
			if len(open) == 1 {
				in = open[0]
			}
			return err
		}))
		if err != nil || cas != c.cas || in.Abandoned != c.abandoned {
			t.Errorf("%+v: SyncTightenings: %v, %d CASes, intent abandoned %v", c, err, cas, in.Abandoned)
		}
	}
}

// Row 1 compares the whole caller: a process of another boot, or with
// another PID, and the same start time gets AlreadyAuthorized.
func TestAuthorizeOtherBootOrPID(t *testing.T) {
	for _, c := range []struct {
		name  string
		other func(pid int) proc.Identity
	}{
		{"other boot", func(pid int) proc.Identity {
			return proc.Identity{PID: pid, StartTicks: 7, BootID: otherUID, PIDNamespace: 1}
		}},
		{"other PID", func(pid int) proc.Identity {
			return proc.Identity{PID: pid + 1, StartTicks: 7, BootID: testUID, PIDNamespace: 1}
		}},
	} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		if r := tn.authorize(t); r.Result != authority.OK {
			t.Fatalf("%s: first request %+v", c.name, r)
		}
		tn.Caller = func(_, pid int, _ string) (proc.Identity, error) { return c.other(pid), nil }
		if r := tn.authorize(t); r.Result != authority.AlreadyAuthorized {
			t.Errorf("%s: reply %+v, want AlreadyAuthorized", c.name, r)
		}
	}
}

// insertAt runs f once, as the scan of AuthorizeStart reads the UDP
// sockets: after its read of state.db and before its intent.
func (tn *testNode) insertAt(t *testing.T, f func()) {
	t.Helper()
	gate := gateDump("10.77.0.11:25001", ownSocket(t))
	done := false
	tn.Dump = func(_ context.Context, p sockdiag.Proto) (sockdiag.Dump, error) {
		if p != sockdiag.UDP {
			return sockdiag.Dump{Complete: true}, nil
		}
		if !done {
			done = true
			f()
		}
		return gate, nil
	}
}

// The transaction of the intent checks the revocation again (design
// L267): an Unprepare after the read refuses the start.
func TestAuthorizeRechecksRevocation(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	var want state.BlockRecord
	tn.insertAt(t, func() {
		if err := tn.unprepare(t, testUID); err != nil {
			t.Fatal(err)
		}
		want = tn.block(t)
	})
	if r := tn.authorize(t); r.Result != authority.Revoked {
		t.Errorf("reply %+v, want %s", r, authority.Revoked)
	}
	if b := tn.block(t); b.State != want.State || b.ClaimUID != want.ClaimUID || b.Epoch != want.Epoch {
		t.Errorf("block %s held by %q with epoch %v, want %s held by %q with %v", b.State, b.ClaimUID, b.Epoch, want.State, want.ClaimUID, want.Epoch)
	}
}

// A record that retires the block after the read of rows 5 to 7 refuses
// the start: the check is made again on the base of the CAS.
func TestAuthorizeRechecksRetired(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.api.eo.Spec.Blocks = []v1alpha1.BlockEntry{{Name: testBlock}}
	tn.insertAt(t, func() {
		tn.api.eo.Spec.Blocks[0].Retired = true
		tn.api.put(tn.api.eo.Status)
	})
	if r := tn.authorize(t); r.Result != authority.Retired {
		t.Errorf("reply %+v, want %s", r, authority.Retired)
	}
	if b := tn.block(t); b.State != "Prepared" || b.Epoch != (ids.EpochID{}) {
		t.Errorf("block %s with epoch %v, want Prepared without one", b.State, b.Epoch)
	}
}

// A claim is authorized once (design L262): a second request of the same
// relay, read before the first one committed, gets no epoch of its own.
func TestAuthorizeTwiceOneEpoch(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	var first authority.Reply
	tn.insertAt(t, func() { first = tn.authorize(t) })
	second := tn.authorize(t)
	if first.Result != authority.OK {
		t.Fatalf("first reply %+v", first)
	}
	if second.Result != authority.Unavailable && second != first {
		t.Errorf("second reply %+v, want Unavailable or %+v", second, first)
	}
	if b := tn.block(t); b.Epoch.String() != first.Epoch {
		t.Errorf("block epoch %v, want %s", b.Epoch, first.Epoch)
	}
	recorded := 0
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		for _, e := range slices.Compact([]string{first.Epoch, second.Epoch}) {
			id, err := ids.ParseEpochID(e)
			if err != nil {
				continue
			}
			_, ok, err := tx.Epoch(testRecord, id)
			if ok {
				recorded++
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || recorded != 1 {
		t.Errorf("%d epochs of the claim in state.db, %v; want 1", recorded, err)
	}
	if n := len(tn.res.objs); n != 1 {
		t.Errorf("%d RelayEpochs, want 1", n)
	}
}

// A request whose ctx ends after its CAS took effect still commits
// (decision 8, T_post), so that no intent stays open.
func TestAuthorizeCanceledAtCAS(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tn.api.onCAS = cancel
	claimSocket{tn.Node, testUID}.AuthorizeStart(ctx, authority.Caller{PID: os.Getpid()}, 1)
	tn.api.onCAS = nil
	b := tn.block(t)
	if b.State != "Starting" {
		t.Errorf("block %s, want Starting", b.State)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if open, err := tx.Intents(testRecord); err != nil || len(open) != 0 {
			t.Errorf("intents %+v, %v; want none", open, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := tn.authorize(t); r.Result != authority.OK || r.Epoch != b.Epoch.String() {
		t.Errorf("again: reply %+v, want OK with epoch %v", r, b.Epoch)
	}
}

// The transaction of the intent checks the holder and the state again:
// a block let go or tightened after the read is not started.
func TestAuthorizeRechecksHolderAndState(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(b *state.BlockRecord)
	}{
		{"holder cleared", func(b *state.BlockRecord) { b.ClaimUID = "" }},
		{"Quarantined", func(b *state.BlockRecord) { b.State = "Quarantined" }},
	} {
		tn := newTestNode(t)
		tn.mustPrepare(t)
		tn.insertAt(t, func() {
			err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { c.change(b); return nil })
			})
			if err != nil {
				t.Fatal(err)
			}
		})
		if r := tn.authorize(t); r.Result != authority.NotPrepared {
			t.Errorf("%s: reply %+v, want %s", c.name, r, authority.NotPrepared)
		}
		if b := tn.block(t); b.Epoch != (ids.EpochID{}) {
			t.Errorf("%s: block %s with epoch %v, want none", c.name, b.State, b.Epoch)
		}
	}
}

// An AuthorizeStart that finds the record to freeze or to isolate publishes
// the taints of the record's blocks at once, also when another check ends
// the freeze before its answer.
func TestAuthorizePublishesTaints(t *testing.T) {
	conflict := func(t *testing.T, tn *testNode) error { return tn.addConflict(t.Context(), 1, "DuplicateIdentity") }
	ahead := func(_ *testing.T, tn *testNode) error {
		eo := tn.record()
		eo.Status.TxnID = ids.TxnID{1}.String()
		eo.Status.Generation += 5
		tn.restore(eo)
		return nil
	}
	settled := func(t *testing.T, tn *testNode) error {
		eo := tn.record()
		tn.bqs.onCreate = func(*v1alpha1.BlockQuarantine) {
			tn.restore(eo)
			if _, _, _, _, err := tn.judge(t.Context()); err != nil || tn.frozen.Load() {
				t.Errorf("another check: %v, frozen %t; want it not frozen", err, tn.frozen.Load())
			}
		}
		return ahead(t, tn)
	}
	retired := func(_ *testing.T, tn *testNode) error { tn.retireAddress(); return nil }
	for _, c := range []struct {
		name   string
		left   bool // an earlier AuthorizeStart got no answer
		change func(*testing.T, *testNode) error
		result string
		want   [2]string // the taints of testBlock and the other block
	}{
		{"conflict", false, conflict, authority.Unavailable, [2]string{"Prepared", "Frozen"}},
		{"conflict on a start left open", true, conflict, authority.Unavailable, [2]string{"Prepared", "Frozen"}},
		{"row 13 on a start left open", true, ahead, authority.NotPrepared, [2]string{"Quarantined", "Quarantined"}},
		{"row 13, settled before the answer", true, settled, authority.NotPrepared, [2]string{"Quarantined", "Quarantined"}},
		{"address retired on a start left open", true, retired, authority.OK, [2]string{"Starting", "Frozen"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn, pb, other, taints := publishAvailable(t)
			tn.mustPrepare(t)
			pb.republish(t, tn)
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
			if c.left {
				tn.api.lostCAS = 1
				if r := tn.authorize(t); r.Result != authority.Unavailable {
					t.Fatalf("reply %+v, want Unavailable", r)
				}
				tn.confirmOpen(t)
			}
			if err := c.change(t, tn); err != nil {
				t.Fatal(err)
			}
			if r := tn.authorize(t); r.Result != c.result {
				t.Fatalf("reply %+v, want %s", r, c.result)
			}
			if want := (taintsPlugin{testBlock: c.want[0], other: c.want[1]}); !maps.Equal(taints, want) {
				t.Errorf("published taints %v, want %v", taints, want)
			}
		})
	}
}
