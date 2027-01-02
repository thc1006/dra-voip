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
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// servedBy has relay serve block for claim uid under a new epoch, which
// has a RelayEpoch.
func (tn *testNode) servedBy(t *testing.T, block, uid string, relay *exec.Cmd, epoch ids.EpochID) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e := state.Epoch{Block: block, ClaimUID: uid, CallerPID: uint32(relay.Process.Pid), CallerStart: 7, BootID: tn.BootID, Proto: 2, Confirmed: true}
		return errors.Join(tx.AddEpoch(testRecord, epoch, e), tx.ChangeBlock(testRecord, block, func(b *state.BlockRecord) error {
			b.State, b.ClaimUID, b.PodUID, b.Epoch = "Serving", uid, testPod, epoch
			return nil
		}))
	})
	err = errors.Join(err, tn.relayEpoch(t.Context(), epoch, testPod), os.Mkdir(filepath.Join(tn.Claims, uid), 0o700))
	if err != nil {
		t.Fatal(err)
	}
}

// twoEpochs are the epochs of twoServing's blocks.
var twoEpochs = []ids.EpochID{{1}, {2}}

// twoServing is startTwo with each block Serving. It returns the blocks
// and their relays.
func twoServing(t *testing.T) (*testNode, []string, []*exec.Cmd) {
	t.Helper()
	tn, other := startTwo(t)
	blocks, relays := []string{testBlock, other}, []*exec.Cmd{sleeper(t), sleeper(t)}
	for i, uid := range []string{testUID, otherUID} {
		tn.servedBy(t, blocks[i], uid, relays[i], twoEpochs[i])
	}
	return tn, blocks, relays
}

// wantStates checks the state of each block of blocks.
func (tn *testNode) wantStates(t *testing.T, name, want string, blocks ...string) {
	t.Helper()
	for _, block := range blocks {
		if b, _ := tn.stored(t, block); b.State != want {
			t.Errorf("%s: block %s is %s, want %s", name, block, b.State, want)
		}
	}
}

// A restart watches the relay of every block again, as the process that the
// epoch names, and a quarantine of each block kills its relay.
func TestRewatchEveryRelay(t *testing.T) {
	tn, blocks, relays := twoServing(t)
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, relay := range relays {
		got, want := tn.relays[twoEpochs[i]], proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: tn.BootID}
		if got.PIDNamespace = 0; got != want {
			t.Errorf("block %s: watched %+v, want %+v", blocks[i], got, want)
		}
	}
	for _, block := range blocks {
		if err := tn.quarantine(t.Context(), block, "Serving", "ForeignSocket"); err != nil {
			t.Errorf("block %s: %v", block, err)
		}
	}
	for _, relay := range relays {
		checkKilled(t, relay)
	}
}

// A round kills the relay of every Quarantined block.
func TestRoundKillsEachRelayOfQuarantined(t *testing.T) {
	tn, blocks, relays := twoServing(t)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		move := func(b *state.BlockRecord) error { b.State = "Quarantined"; return nil }
		return errors.Join(tx.ChangeBlock(testRecord, blocks[0], move), tx.ChangeBlock(testRecord, blocks[1], move))
	})
	if err = errors.Join(err, tn.rewatch(t.Context()), tn.WatchEpochs(t.Context())); err != nil {
		t.Fatal(err)
	}
	for _, relay := range relays {
		checkKilled(t, relay)
	}
}

// A start in a new boot ends the epoch of every relay of the boot before.
func TestRewatchEndsEachOfEarlierBoot(t *testing.T) {
	tn, blocks, _ := twoServing(t)
	tn.reboot(t)
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, epoch := range twoEpochs {
		if got := tn.ended(t, epoch); got != "BootChange" {
			t.Errorf("epoch %v ended as %q, want BootChange", epoch, got)
		}
	}
	tn.wantStates(t, "new boot", "Quarantined", blocks...)
}

// A forced drain stops the relay of the block it names, whichever of the
// node's blocks that is, also after a block never authorized.
func TestForcedStopOfEachBlock(t *testing.T) {
	tn, blocks, _ := twoServing(t)
	eo := testEO()
	b := grow(t, &eo, 20768, 2)
	for k := int32(3); endpoint.DeviceName(b) > min(blocks[0], blocks[1]); k++ {
		b = grow(t, &eo, 20768, k) // state.db lists the blocks by name
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBlock(testRecord, tn.available(b)) })
	if err != nil {
		t.Fatal(err)
	}
	for _, epoch := range twoEpochs {
		tn.askDrain(t, epoch, v1alpha1.Drain{Requested: true, Force: true})
	}
	if err := tn.SyncEpochStatus(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.wantStates(t, "forced drain", "Quarantined", blocks...)
}

// The RelayEpoch of each block's relay that went away is created again.
func TestRelayEpochOfEachBlockLost(t *testing.T) {
	tn, blocks, _ := twoServing(t)
	tn.res.objs = nil
	if err := tn.SyncRelayEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, epoch := range twoEpochs {
		if name := tn.recorded(t, epoch); tn.res.objs[name] == nil {
			t.Errorf("block %s: no RelayEpoch %s", blocks[i], name)
		}
	}
}

// The periodic scan finds a foreign socket on any block.
func TestScanEveryBlock(t *testing.T) {
	for i, media := range []string{"10.77.0.11:20001", "10.77.0.11:20513"} {
		tn, blocks, relays := twoServing(t)
		for j, epoch := range twoEpochs {
			tn.watch(blocks[j], epoch, proc.Identity{PID: relays[j].Process.Pid, StartTicks: 7, BootID: testUID, PIDNamespace: 1})
		}
		_, inode := childSocket(t)
		tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump(media, inode)}
		if err := tn.ScanSockets(t.Context()); err != nil {
			t.Fatal(err)
		}
		tn.wantStates(t, media, "Quarantined", blocks[i])
		tn.wantStates(t, media, "Serving", blocks[1-i])
	}
}
