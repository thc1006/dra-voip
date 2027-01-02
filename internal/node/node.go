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
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// MediaCount is a read of a block's media counter: its inbound
// packets, its handle and its table's handle.
type MediaCount struct{ Packets, Handle, Table uint64 }

// Node is dra-voip-node's driver for the blocks of one ownership record.
type Node struct {
	NodeName  string
	Record    string
	Ledger    *Ledger
	Reconcile *reconcile.Reconciler
	Events    *events.Recorder
	BootID    string
	Boottime  func() int64 // CLOCK_BOOTTIME, ns
	Monotonic func() int64 // CLOCK_MONOTONIC, ns

	Claims, Journal, CDI string // files.ClaimsDir, JournalDir and CDIDir outside tests
	RelayUID             int
	Namespaces           []string                     // where relay Pods run
	Addresses            func() ([]netip.Addr, error) // the host's IPv4 addresses
	Metrics              []endpoint.HostListener      // this process's metrics listener, if any
	// PortLimits reads the host's port sysctls.
	PortLimits func() (endpoint.NodeFacts, error)
	// Dump scans the host's network namespace: sockdiag.Read outside tests.
	Dump func(ctx context.Context, p sockdiag.Proto) (sockdiag.Dump, error)
	// DumpPorts scans ports first to last for a listener on bind only:
	// sockdiag.ReadPorts.
	DumpPorts func(ctx context.Context, p sockdiag.Proto, bind netip.Addr, first, last uint16) (sockdiag.Dump, error)
	// Caller checks a claim socket's caller for Pod podUID: proc.CheckCaller.
	Caller           func(pidfd, pid int, podUID string) (proc.Identity, error)
	RelayEpochs      RelayEpochs
	BlockQuarantines BlockQuarantines
	HolderReleases   HolderReleases
	// AddressPartitions, if set, says which media ports the record may publish.
	AddressPartitions AddressPartitions
	// KubeletCheckpoint is kubelet.CheckpointPath outside tests.
	KubeletCheckpoint string
	// Alive tells whether a relay still runs: proc.Identity.Alive.
	Alive func(proc.Identity) (bool, error)
	// Media reads block's media counter, nftcount media-<block>, and then
	// the handle of its table.
	Media func(ctx context.Context, block string) (MediaCount, error)
	// Access, if set, fails unless a rule of the node's table uses counter:
	// nftcount.Read.
	Access func(ctx context.Context, counter string) error
	// SelfCheck is hostcheck.SelfCheck outside tests.
	SelfCheck func(context.Context) hostcheck.Report
	// kubeEvents sends the Events about the node's Node.
	kubeEvents *publish.NodeEvents
	// lostCommit is the note that a start of this boot found state.db may
	// have lost its last commit, until row 13 isolates the record; "" for
	// none.
	lostCommit string
	// cleaning, if set, gets a value when a block went to Cleaning; Run sets it.
	cleaning chan struct{}
	// publishTainted publishes the blocks and waits for block's taint; Run sets it.
	publishTainted func(ctx context.Context, block string) error
	// publishTaints publishes the blocks' new taints only; Run sets it.
	publishTaints func(ctx context.Context) error

	mu      sync.Mutex
	uids    map[string]*locks.Lock
	servers map[string]*authority.Server  // by claim UID
	relays  map[ids.EpochID]proc.Identity // authorized by this process
	closed  sync.WaitGroup                // the requests of closed sockets
	left    map[ids.EpochID]state.Epoch   // watched epochs of the record's archives; the round's own
	gone    map[string]podGone            // by claim UID; the periodic round's own
	listed  int64                         // CLOCK_BOOTTIME of the last list of claims, 0 for none
	unowned map[uint64]int64              // sockets without a holder in the last scan, and CLOCK_MONOTONIC of the first; the round's own
	sockets map[string]string             // by block, the last scan's sockets as recorded; the round's own
	swept   map[string]string             // by block, the holder CollectEpochs ran for; the round's own
	old     map[ids.EventID]bool          // old events reported; the round's own
	frozen  atomic.Bool                   // Available blocks publish Frozen; the start, freeze and judge set it
	freezes int                           // times freeze ran
	notMine atomic.Bool                   // another machine owned the record at the last reconcile (row 3); as frozen

	ranges atomic.Pointer[map[string]v1alpha1.AddressPartitionSpec] // by advertised address, as last read
	// unread is set by entries while an AddressPartition of an Available
	// block, or a port sysctl, is not read.
	unread atomic.Bool
	noCRD  atomic.Bool // the API server does not serve AddressPartitions

	withheld atomic.Pointer[[]string] // blocks published Frozen while Available, as the record did not offer them

	drains map[ids.EpochID]v1alpha1.Drain // as each RelayEpoch asked when last read
	asks   map[ids.EpochID]evidenceAsk    // for Kamailio's cleaning evidence, by epoch
	never  map[ids.EpochID]bool           // Cleaning epochs whose ended RelayEpoch is not registered

	lateStatus map[string]statusWrite // by RelayEpoch, the last write that returned an error; the round's own

	conflicts map[ids.EpochID]state.DrainReport // second drain reports whose commit failed, for relayEnded
	unstored  map[string]string                 // by block, the first reason of a quarantine whose commit failed; noted at state.UnstoredPath

	access accessReport // the last report of missing access rules; the round's own

	stats map[ids.EpochID]authority.Stats // the largest totals each relay reported
	rtp   map[string]blockRTP             // by block, of its last relay
}

// uidLock returns uid's per-UID lock.
func (n *Node) uidLock(uid string) *locks.Lock {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.uids == nil {
		n.uids = map[string]*locks.Lock{}
	}
	l, ok := n.uids[uid]
	if !ok {
		l = locks.NewLock()
		n.uids[uid] = l
	}
	return l
}

// fill writes uid's files with Fill. A kubelet that gives up does not
// stop it (decision 8, T_post).
func (n *Node) fill(ctx context.Context, uid string,
	stored func(context.Context) (state.GrantFiles, bool, error),
	commit func(context.Context, state.GrantFiles) (bool, error)) (bool, error) {
	return files.Fill(context.WithoutCancel(ctx), uid, files.FillDeps{
		UIDLock: n.uidLock(uid), Claims: n.Claims, Journal: n.Journal, CDI: n.CDI,
		RelayUID: n.RelayUID, Events: n.Events, Files: stored, Commit: commit,
	})
}

// commitBlockState runs f on block in one local transaction. f makes its
// changes and returns the block's next state, which the block enters with
// this boot and its CLOCK_BOOTTIME. Every change of a block's state but
// isolate's goes through it, and is recorded once the transaction has
// committed. A block with a quarantine to store moves only to Quarantined
// first, which forgets the reason kept for it.
func (n *Node) commitBlockState(ctx context.Context, block string, f func(*ledgerTx, state.BlockRecord) (string, error)) error {
	var from, to string
	var epoch ids.EpochID
	var before state.BlockRecord
	var at int64
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		b, ok, err := tx.tx.Block(n.Record, block)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no block %s in %s", block, n.Record)
		}
		from, before = b.State, b
		if to, err = f(tx, b); err != nil || to == from {
			return err
		}
		n.mu.Lock()
		unstored := n.unstored[block]
		n.mu.Unlock()
		if unstored != "" && from != "Quarantined" && to != "Quarantined" {
			return fmt.Errorf("%w: block %s: its quarantine for %s is not stored yet", reconcile.ErrRetry, block, unstored)
		}
		return tx.tx.ChangeBlock(n.Record, block, func(b *state.BlockRecord) error {
			at = n.Boottime()
			b.State, b.StateBootID, b.StateBoottime = to, n.BootID, at
			epoch = b.Epoch
			return nil
		})
	})
	if err != nil || to == from {
		return err
	}
	switch to {
	case "Quarantined":
		n.forgetUnstored(block)
	case "Cleaning":
		select {
		case n.cleaning <- struct{}{}:
		default:
		}
	}
	_ = n.Events.Record("block-state", map[string]string{"block": block, "from": from, "to": to})
	n.observeStateTime(before, to, at)
	// A drain request goes again at each change (design L293).
	n.push(epoch)
	return nil
}

// grantFiles is Ledger.GrantFiles: a grant's endpoint.json and CDI spec,
// made from its block's canonical lines once the claim and block are
// checked again in the transaction of the intent (design L249).
func (n *Node) grantFiles(tx *state.LocalTx, body reconcile.Body) (state.GrantFiles, error) {
	if err := n.recheck(tx, body.ClaimUID, body.Block); err != nil {
		return state.GrantFiles{}, err
	}
	blk, err := n.blockOf(tx, body.Block)
	if err != nil {
		return state.GrantFiles{}, err
	}
	ep, err := files.EndpointJSON(body.ClaimUID, blk)
	if err != nil {
		return state.GrantFiles{}, err
	}
	cdi, _, err := files.CDISpec(body.ClaimUID)
	return state.GrantFiles{Endpoint: ep, CDI: cdi}, err
}

// blockOf returns block as its canonical lines in state.db give it.
func (n *Node) blockOf(tx *state.LocalTx, block string) (endpoint.Block, error) {
	b, ok, err := tx.Block(n.Record, block)
	if err != nil {
		return endpoint.Block{}, err
	}
	if !ok {
		return endpoint.Block{}, fmt.Errorf("no block %s in %s", block, n.Record)
	}
	return endpoint.ParseCanonical([]byte(strings.Join(b.Def, "\n") + "\n"))
}
