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
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// heldSocket starts a sleeper that alone holds a new UDP socket, and
// returns it with the socket's inode.
func heldSocket(t *testing.T) (*exec.Cmd, uint64) {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.File()
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	err = unix.Fstat(int(f.Fd()), &st)
	cmd := sleeper(t, f)
	testProcs(t, cmd.Process.Pid)
	if err = errors.Join(err, f.Close(), c.Close()); err != nil {
		t.Fatal(err)
	}
	return cmd, st.Ino
}

// Isolation without a record kills, by the socket scan, the process on a
// block's gateIngress that passes the caller check for the one Pod its
// cgroup names; a holder of no Pod only gets logged.
func TestIsolateKillsHolder(t *testing.T) {
	tn := newStartNode(t)
	relay, a := heldSocket(t)
	other, b := heldSocket(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {Complete: true, Sockets: []sockdiag.Socket{
		{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("10.77.0.11:25001"), Inode: a},
		{Proto: sockdiag.UDP, Local: netip.MustParseAddrPort("0.0.0.0:25001"), Inode: b}}}}
	const pod = "8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"
	setVar(t, &podUIDs, func(pid int) ([]string, error) {
		if pid == relay.Process.Pid {
			return []string{pod}, nil
		}
		return nil, nil
	})
	tn.Caller = func(_, _ int, podUID string) (proc.Identity, error) {
		if podUID != pod {
			return proc.Identity{}, fmt.Errorf("checked for Pod %q", podUID)
		}
		return proc.Identity{}, nil
	}
	tn.api.put(v1alpha1.EndpointOwnershipStatus{Generation: 3, WriterIncarnation: 1})
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
	if err := other.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = other.Wait()
	if st, ok := other.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGTERM {
		t.Errorf("the other holder ended with %v, want SIGTERM", err)
	}
}

// isolating returns a node whose next round isolates, after a transfer (row
// 7) or for another node's writeID (row 10), and the relay on its block.
func isolating(t *testing.T, row int) (*testNode, *exec.Cmd) {
	t.Helper()
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	relay, inode := heldSocket(t)
	tn.DumpPorts = func(ctx context.Context, _ sockdiag.Proto, _ netip.Addr, _, _ uint16) (sockdiag.Dump, error) {
		return gateDump("10.77.0.11:25001", inode), ctx.Err()
	}
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	if row == 7 {
		tn.transferHere()
	} else {
		st := tn.api.eo.Status
		st.WriteID = ids.WriteID{7: 99}.String()
		tn.api.put(st)
	}
	return tn, relay
}

// A round that isolates kills the relays whatever its commit returns.
func TestIsolateKillsWhateverCommit(t *testing.T) {
	for _, row := range []int{7, 10} {
		tn, relay := isolating(t, row)
		tn.Ledger.frozen = time.Now().Add(time.Hour)
		if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("row %d: %v, want ErrRetry", row, err)
		}
		err := waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
			t.Errorf("row %d: relay ended with %v, want SIGKILL", row, err)
		}
	}
}

// badIP is an advertisedIP that the CRD admits and no block parses with.
const badIP = "169.254.1.1"

// An entry that does not parse is an error and does not keep the record's
// blocks from being isolated, also when it stands for the one with the
// relay. After a transfer the relay is killed and nothing is initialized.
func TestIsolateBesideBadEntry(t *testing.T) {
	entries := map[string]func(eo *v1alpha1.EndpointOwnership){
		"added": func(eo *v1alpha1.EndpointOwnership) {
			bad := eo.Spec.Blocks[0]
			bad.Name, bad.AdvertisedIP, bad.KamailioSetID, bad.GateIngress.Port = "ep-000000000000000000000000", badIP, 9999, 25099
			eo.Spec.Blocks = append(eo.Spec.Blocks, bad)
		},
		"wrong name": func(eo *v1alpha1.EndpointOwnership) { eo.Spec.Blocks[0].Name = "ep-000000000000000000000000" },
		"bad field":  func(eo *v1alpha1.EndpointOwnership) { eo.Spec.Blocks[0].AdvertisedIP = badIP },
	}
	for _, c := range []struct {
		name string
		rows []int
		run  func(ctx context.Context, tn *testNode) error
	}{
		{"start", []int{3, 7, 9, 10, 13}, func(ctx context.Context, tn *testNode) error { return tn.reconcileStart(ctx, tn.api.eo.DeepCopy()) }},
		{"round", []int{3, 7, 9, 10, 13}, func(ctx context.Context, tn *testNode) error { return tn.reconcileRound(ctx) }},
		{"Prepare", []int{3, 9, 10, 13}, func(ctx context.Context, tn *testNode) error { _, err := tn.isolateStale(ctx); return err }},
	} {
		for _, row := range c.rows {
			for entry, change := range entries {
				t.Run(fmt.Sprintf("%s row %d %s", c.name, row, entry), func(t *testing.T) {
					tn := newStartNode(t)
					tn.toRow(t, row)
					change(&tn.api.eo)
					relay := tn.relayOnGate(t)
					err := c.run(t.Context(), tn)
					_, field := errors.AsType[*endpoint.FieldError](err)
					_, undecided := errors.AsType[*endpoint.UndecidedError](err)
					if !field && !undecided || !tn.Ledger.refused.Load() {
						t.Errorf("%v, noted as refused: %t; want the entry's error and true", err, tn.Ledger.refused.Load())
					}
					if _, ok := errors.AsType[*RowError](err); ok {
						t.Errorf("%v, want no row error, which may end Run", err)
					}
					checkKilled(t, relay)
					want := "Quarantined"
					if row == 7 {
						want = "Available" // still the old record's
					}
					if row == 9 && entry == "bad field" {
						want = "" // neither the record nor state.db gives the block
					}
					if b, ok := tn.stored(t, testBlock); ok != (want != "") || b.State != want {
						t.Errorf("block %q, stored %t; want %q", b.State, ok, want)
					}
					if got := len(tn.api.eo.Status.Conflicts); (got == 1) != (row != 7 && row != 13) {
						t.Errorf("%d conflicts", got)
					}
				})
			}
		}
	}
}

// A retired entry that does not parse is no error, and the block that
// state.db holds in its place is isolated.
func TestIsolateBadRetiredEntry(t *testing.T) {
	for _, row := range []int{3, 10, 13} {
		tn := newStartNode(t)
		tn.toRow(t, row)
		tn.api.eo.Spec.Blocks[0].AdvertisedIP, tn.api.eo.Spec.Blocks[0].Retired = badIP, true
		relay := tn.relayOnGate(t)
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Errorf("row %d: %v", row, err)
		}
		checkKilled(t, relay)
		if got := tn.block(t).State; got != "Quarantined" {
			t.Errorf("row %d: block %s, want Quarantined", row, got)
		}
	}
}

// A block that state.db holds and the record does not list is isolated with
// the others, and its relay is killed.
func TestIsolateUnlistedBlock(t *testing.T) {
	for _, row := range []int{3, 7, 10, 13} {
		for _, start := range []bool{false, true} {
			t.Run(fmt.Sprintf("row %d, start %t", row, start), func(t *testing.T) {
				tn := newStartNode(t)
				eo, _ := grownEO(t, 20256)
				tn.api.eo.Spec = eo.Spec
				tn.toRow(t, row)
				tn.api.eo.Spec.Blocks = tn.api.eo.Spec.Blocks[1:]
				relay := tn.relayOnGate(t)
				run := tn.reconcileRound
				if start {
					run = func(ctx context.Context) error { return tn.reconcileStart(ctx, tn.record()) }
				}
				err := run(t.Context())
				if _, refused := errors.AsType[*RowError](err); refused != (start && row == 3) || !refused && err != nil {
					t.Error(err)
				}
				checkKilled(t, relay)
				for _, name := range []string{testBlock, eo.Spec.Blocks[1].Name} {
					if b, ok := tn.stored(t, name); !ok || b.State != "Quarantined" {
						t.Errorf("block %s %q, stored %t; want Quarantined", name, b.State, ok)
					}
				}
			})
		}
	}
}

// After a transfer, a block that no entry of the record gives is isolated
// also when a later round or start does the isolation: one not listed, or one
// whose retired entry does not parse. One that the status lists is Retired.
// The claims that the owners retired are stored before the isolation.
func TestTransferUnlistedRetried(t *testing.T) {
	for _, entry := range []string{"none", "retired", "retired and in the status"} {
		for _, start := range []bool{false, true} {
			tn, want := newStartNode(t), "Quarantined"
			eo, _ := grownEO(t, 20256)
			tn.api.eo.Spec = eo.Spec
			tn.toRow(t, 7)
			if entry == "none" {
				tn.api.eo.Spec.Blocks = tn.api.eo.Spec.Blocks[1:]
			} else {
				tn.api.eo.Spec.Blocks[0].AdvertisedIP, tn.api.eo.Spec.Blocks[0].Retired = badIP, true
			}
			if entry == "retired and in the status" {
				tn.api.eo.Status.RetiredBlocks, want = []v1alpha1.RetiredBlock{{Name: testBlock}}, "Retired"
			}
			tn.api.eo.Spec.Owners[0].RetiredClaimUIDs = []string{testUID}
			run := tn.reconcileRound
			if start {
				run = func(ctx context.Context) error { return tn.reconcileStart(ctx, tn.record()) }
			}
			// Writes are refused from the transfer's commit on.
			now := tn.Ledger.Now
			tn.Ledger.Now = func() time.Time {
				if g, err := tn.gen(t); err == nil && g.Incarnation == 2 {
					tn.Ledger.frozen = now().Add(time.Hour)
				}
				return now()
			}
			if err := run(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
				t.Fatalf("entry %s, start %t: %v with the isolation refused, want ErrRetry", entry, start, err)
			}
			tn.Ledger.Now, tn.Ledger.frozen = now, time.Time{}
			if err := tn.unused(t.Context(), testUID); err == nil {
				t.Errorf("entry %s, start %t: the retired claim counts as unused", entry, start)
			}
			relay := tn.relayOnGate(t)
			if err := run(t.Context()); err != nil {
				t.Errorf("entry %s, start %t: %v", entry, start, err)
			}
			checkKilled(t, relay)
			if b, ok := tn.stored(t, testBlock); !ok || b.State != want {
				t.Errorf("entry %s, start %t: block %q, stored %t; want %s", entry, start, b.State, ok, want)
			}
		}
	}
}

// The relay on the gateIngress of an entry that does not parse is killed
// while state.db holds no block, and none is stored for the entry.
func TestKillHolderOfBadEntry(t *testing.T) {
	for _, row := range []int{3, 9} {
		for _, retired := range []bool{false, true} {
			tn := newStartNode(t)
			if row == 3 {
				tn.api.eo.Spec.Owners[0].MachineUUID = testUID // without a start before
			} else {
				tn.toRow(t, row)
			}
			tn.api.eo.Spec.Blocks[0].AdvertisedIP, tn.api.eo.Spec.Blocks[0].Retired = badIP, retired
			relay := tn.relayOnGate(t)
			err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
			if _, ok := errors.AsType[*endpoint.UndecidedError](err); ok == retired {
				t.Errorf("row %d, retired %t: %v", row, retired, err)
			}
			checkKilled(t, relay)
			if b, ok := tn.stored(t, testBlock); ok || len(tn.api.eo.Status.Conflicts) != 1 {
				t.Errorf("row %d, retired %t: block %q, stored %t, conflicts %+v; want no block and one conflict", row, retired, b.State, ok, tn.api.eo.Status.Conflicts)
			}
		}
	}
}

// A second start fails at the entry too. On row 3 it adds the conflict
// again once the first is acknowledged, as the isolation is not complete.
func TestBadEntrySecondStart(t *testing.T) {
	for row, conflicts := range map[int]int{3: 2, 10: 1} {
		tn := newStartNode(t)
		tn.Ledger.Mirror = t.TempDir()
		tn.toRow(t, row)
		tn.api.eo.Spec.Blocks[0].AdvertisedIP = badIP
		for range 2 {
			err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
			if _, ok := errors.AsType[*endpoint.UndecidedError](err); !ok {
				t.Errorf("row %d: %v, want the entry's error", row, err)
			}
			if row == 3 {
				tn.api.eo.Spec.ConflictAck = 1
			}
		}
		if got := len(tn.api.eo.Status.Conflicts); got != conflicts {
			t.Errorf("row %d: %d conflicts, want %d", row, got, conflicts)
		}
	}
}

// A start fails at an entry that does not parse also on a row that does not
// isolate, before (row 6) and after the record is initialized (row 12).
func TestStartBadEntry(t *testing.T) {
	for _, row := range []int{6, 12} {
		tn := newStartNode(t)
		if row == 12 {
			tn.toRow(t, row)
		}
		tn.api.eo.Spec.Blocks[0].AdvertisedIP = badIP
		err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
		if _, ok := errors.AsType[*endpoint.UndecidedError](err); !ok {
			t.Errorf("row %d: %v, want the entry's error", row, err)
		}
		if b, ok := tn.stored(t, testBlock); ok != (row == 12) || ok && b.State != "Available" {
			t.Errorf("row %d: block %q, stored %t", row, b.State, ok)
		}
	}
}

// The note of a lost commit stays while an entry does not parse, so that
// the next start isolates again.
func TestBadEntryKeepsLostCommit(t *testing.T) {
	tn := newStartNode(t)
	tn.toRow(t, 12)
	tn.lostCommit = "lost"
	tn.api.eo.Spec.Blocks[0].AdvertisedIP = badIP
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err == nil || tn.lostCommit == "" {
		t.Errorf("%v, note %q; want an error and the note kept", err, tn.lostCommit)
	}
}

// A round and a request that isolate for row 13 at the same time share the
// note of a lost commit, and it is removed. A start reads it meanwhile.
func TestLostCommitOfRoundAndRequest(t *testing.T) {
	tn := newStartNode(t)
	tn.toRow(t, 13)
	note := filepath.Join(t.TempDir(), "lost-commit")
	if err := os.WriteFile(note, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tn.lostCommit = note
	// The race detector may miss a write of a goroutine that has ended, so
	// none ends before the others are done.
	var wg, done sync.WaitGroup
	done.Add(3)
	for _, run := range []func() error{
		func() error {
			// Once the file is gone, only the mutex orders this read and the
			// write of the one that removed it.
			for deadline := time.Now().Add(publishWait); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if _, err := os.Stat(note); err != nil {
					break
				}
			}
			return tn.reconcileStart(t.Context(), tn.record())
		},
		func() error { return tn.reconcileRound(t.Context()) },
		func() error { _, err := tn.isolateStale(t.Context()); return err },
	} {
		wg.Go(func() {
			err := run()
			done.Done()
			done.Wait()
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := os.Stat(note); !errors.Is(err, fs.ErrNotExist) || tn.lostCommit != "" {
		t.Errorf("note %v, lostCommit %q; want none", err, tn.lostCommit)
	}
}

// An isolation also stores the quarantine of a block that was not stored,
// as an event of its own before the row's, once its commit works. A forced
// stop stored so still ends the relay's epoch. Another block's stays kept.
func TestIsolateStoresKeptReason(t *testing.T) {
	tn, relay := startedRelay(t)
	epoch, gen := tn.block(t).Epoch, tn.localGen(t)
	tn.Ledger.Mirror = t.TempDir()
	tn.Ledger.frozen = time.Now().Add(time.Hour)
	if err := tn.quarantine(t.Context(), testBlock, "Starting", "ForcedStop"); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("quarantine: %v, want ErrRetry", err)
	}
	checkKilled(t, relay)
	const other = "ep-0123456789abcdef01234567"
	tn.unstored[other] = "SharedClaim"
	blocks, err := allBlocks(&tn.api.eo)
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.isolate(t.Context(), &tn.api.eo, blocks, 10); !errors.Is(err, reconcile.ErrRetry) || tn.unstored[testBlock] != "ForcedStop" {
		t.Errorf("isolation while commits fail: %v, reason kept %q; want ErrRetry, ForcedStop", err, tn.unstored[testBlock])
	}
	tn.Ledger.frozen = time.Time{}
	if err := tn.isolate(t.Context(), &tn.api.eo, blocks, 10); err != nil || tn.localGen(t) != gen {
		t.Errorf("isolation: %v, gen %d; want gen %d", err, tn.localGen(t), gen)
	}
	if left, want := tn.noted(t), map[string]string{other: "SharedClaim"}; !maps.Equal(left, want) || !maps.Equal(tn.unstored, want) {
		t.Errorf("after the isolation: reasons kept %v, noted %v; want %v", tn.unstored, left, want)
	}
	var got []string
	var last state.Event
	for _, bq := range tn.bqs.objs {
		got = append(got, bq.Spec.Reason+" from "+bq.Spec.BlockState)
		if e := tn.event(t, bq); e.ObservedAt > last.ObservedAt {
			last = e
		}
	}
	if last.Reason != "DuplicateIdentity" {
		t.Errorf("last event for %s, want DuplicateIdentity", last.Reason)
	}
	slices.Sort(got)
	if want := []string{"DuplicateIdentity from Starting", "ForcedStop from Starting"}; !slices.Equal(got, want) {
		t.Errorf("BlockQuarantines %q, want %q", got, want)
	}
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) != "ForcedStop" {
		t.Errorf("%v, end %s; want ForcedStop", err, tn.ended(t, epoch))
	}
}

// Once the context has ended, holders are still killed, with a deadline.
func TestKillHoldersContextEnded(t *testing.T) {
	tn := newTestNode(t)
	relay, inode := heldSocket(t)
	tn.DumpPorts = func(ctx context.Context, _ sockdiag.Proto, _ netip.Addr, _, _ uint16) (sockdiag.Dump, error) {
		if d, ok := ctx.Deadline(); !ok || time.Until(d) <= 0 || time.Until(d) > 5*time.Second {
			t.Errorf("socket scan with deadline %v, %t; want one within 5 s", d, ok)
		}
		return gateDump("10.77.0.11:25001", inode), ctx.Err()
	}
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	gate := endpoint.Listener{Transport: "UDP", BindIP: netip.MustParseAddr("10.77.0.11"), Port: 25001}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	if err := tn.killHolders(ctx, &v1alpha1.EndpointOwnership{}, []endpoint.Block{{GateIngress: gate}}); err != nil {
		t.Error(err)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}

// A holder that only an incomplete answer shows is killed too.
func TestIsolateKillsShownHolder(t *testing.T) {
	tn := newTestNode(t)
	relay, inode := heldSocket(t)
	tn.DumpPorts = func(context.Context, sockdiag.Proto, netip.Addr, uint16, uint16) (sockdiag.Dump, error) {
		return sockdiag.Dump{Sockets: gateDump("10.77.0.11:25001", inode).Sockets}, nil
	}
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	gate := endpoint.Listener{Transport: "UDP", BindIP: netip.MustParseAddr("10.77.0.11"), Port: 25001}
	if err := tn.killHolders(t.Context(), &v1alpha1.EndpointOwnership{}, []endpoint.Block{{GateIngress: gate}}); err != nil {
		t.Fatal(err)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}

// A holder in a Pod that fails the caller check, or in more Pods than one,
// is not a relay and gets no signal.
func TestKillHoldersSparesOtherPod(t *testing.T) {
	const pod = "8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"
	for _, c := range []struct {
		name  string
		pods  []string
		check error
	}{
		{"caller check fails", []string{pod}, errors.New("not the relay's container")},
		{"two Pods", []string{pod, testPod}, nil},
	} {
		tn := newTestNode(t)
		holder, inode := heldSocket(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", inode)}
		setVar(t, &podUIDs, func(int) ([]string, error) { return c.pods, nil })
		tn.Caller = func(int, int, string) (proc.Identity, error) { return proc.Identity{}, c.check }
		gate := endpoint.Listener{Transport: "UDP", BindIP: netip.MustParseAddr("10.77.0.11"), Port: 25001}
		if err := tn.killHolders(t.Context(), &v1alpha1.EndpointOwnership{}, []endpoint.Block{{GateIngress: gate}}); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		err := waitKilled(holder)
		if st, ok := holder.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGTERM {
			t.Errorf("%s: holder ended with %v, want SIGTERM", c.name, err)
		}
	}
}

// Each holder that a scan shows is killed when the scan of another block
// fails, or when one is incomplete.
func TestKillHoldersPastFailedScan(t *testing.T) {
	gate := func(port uint16) endpoint.Block {
		return endpoint.Block{GateIngress: endpoint.Listener{Transport: "UDP", BindIP: netip.MustParseAddr("10.77.0.11"), Port: port}}
	}
	relays, other, failed := gate(25001), gate(25002), errors.New("no dump")
	for _, c := range []struct {
		name     string
		blocks   []endpoint.Block
		err      error // of the other block's scan
		complete bool  // the scan of the relay's block
	}{
		{"first fails", []endpoint.Block{other, relays}, failed, true},
		{"last fails", []endpoint.Block{relays, other}, failed, true},
		{"first incomplete", []endpoint.Block{other, relays}, nil, true},
		{"last incomplete", []endpoint.Block{relays, other}, nil, true},
		{"own incomplete", []endpoint.Block{relays}, nil, false},
		{"first at its deadline", []endpoint.Block{other, relays}, context.DeadlineExceeded, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newTestNode(t)
			relay, inode := heldSocket(t)
			tn.Dump = func(context.Context, sockdiag.Proto) (sockdiag.Dump, error) { return sockdiag.Dump{}, nil }
			tn.DumpPorts = func(ctx context.Context, _ sockdiag.Proto, _ netip.Addr, first, _ uint16) (sockdiag.Dump, error) {
				if first == other.GateIngress.Port {
					if c.err == context.DeadlineExceeded {
						<-ctx.Done()
					}
					return sockdiag.Dump{}, c.err
				}
				d := gateDump("10.77.0.11:25001", inode)
				d.Complete = c.complete
				return d, ctx.Err()
			}
			setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
			synctest.Test(t, func(t *testing.T) {
				if err := tn.killHolders(t.Context(), &v1alpha1.EndpointOwnership{}, c.blocks); !errors.Is(err, reconcile.ErrRetry) || c.err != nil && !errors.Is(err, c.err) {
					t.Errorf("killHolders = %v, want ErrRetry with %v", err, c.err)
				}
			})
			checkKilled(t, relay)
		})
	}
}
