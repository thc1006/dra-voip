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
	"log/slog"
	"net/netip"
	"slices"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Why a Prepare refuses a claim (g1.md L465): its UID was unprepared,
// its block has another holder, the block is not Available, or another
// authority than this build's grants it.
const (
	ClaimRevoked        = "ClaimRevoked"
	BlockHeld           = "BlockHeld"
	BlockNotAvailable   = "BlockNotAvailable"
	BlockOtherAuthority = "BlockOtherAuthority"
)

// held are the states in which a block's holder may prepare it again.
var held = []string{"Prepared", "Starting", "Serving", "Draining"}

// errAbandoned stops a grant's commit when its intent was abandoned.
var errAbandoned = errors.New("grant intent abandoned")

// PrepareResourceClaims prepares each claim on its own: a claim that
// fails has the error in its result.
func (n *Node) PrepareResourceClaims(ctx context.Context, claims []*resourceapi.ResourceClaim) (map[types.UID]kubeletplugin.PrepareResult, error) {
	uids := make([]types.UID, len(claims))
	for i, c := range claims {
		uids[i] = c.UID
	}
	_ = n.Events.Record("prepare", map[string]any{"claims": uids})
	out := make(map[types.UID]kubeletplugin.PrepareResult, len(claims))
	for _, c := range claims {
		start := time.Now()
		dev, err := n.prepare(ctx, c)
		observePrepare(start, err)
		if err != nil {
			n.taint(ctx)
		}
		result := map[string]any{"claim": c.UID}
		if err != nil {
			result["error"], result["retry"] = err.Error(), errors.Is(err, reconcile.ErrRetry)
			out[c.UID] = kubeletplugin.PrepareResult{Err: err}
		} else {
			result["cdiID"] = dev.CDIDeviceIDs[0]
			out[c.UID] = kubeletplugin.PrepareResult{Devices: []kubeletplugin.Device{dev}}
		}
		_ = n.Events.Record("prepare-result", result)
	}
	if err := fault.Point(fault.PrepareBeforeReply); err != nil {
		return nil, err
	}
	return out, nil
}

// taint publishes the taints of the blocks' new states at once, even for
// a kubelet that gave up. The next round publishes what it could not.
func (n *Node) taint(ctx context.Context) {
	if n.publishTaints == nil {
		return
	}
	if err := n.publishTaints(context.WithoutCancel(ctx)); err != nil {
		slog.Info("taints not published, left to the next round", "err", err)
	}
}

func (n *Node) prepare(ctx context.Context, c *resourceapi.ResourceClaim) (kubeletplugin.Device, error) {
	uid := string(c.UID)
	if c.Status.Allocation == nil || len(c.Status.Allocation.Devices.Results) != 1 {
		return kubeletplugin.Device{}, fmt.Errorf("claim %s: not one allocated device", uid)
	}
	// No other form fits in a file name, a socket path and a CDI device.
	if err := files.ValidUID(uid); err != nil {
		return kubeletplugin.Device{}, err
	}
	r := c.Status.Allocation.Devices.Results[0]
	done, err := n.replayOrIsolate(ctx, uid, r.Device)
	if err != nil {
		return kubeletplugin.Device{}, err
	}
	if !done {
		pod, err := n.checkClaim(ctx, c)
		if err != nil {
			return kubeletplugin.Device{}, err
		}
		if err := n.grant(ctx, reconcile.Body{Block: r.Device, ToState: "Prepared", ClaimUID: uid, PodUID: pod}); err != nil {
			return kubeletplugin.Device{}, err
		}
	}
	// Once Prepare succeeds the relay starts, and after a force delete only
	// the taint keeps the scheduler off the block.
	if n.publishTainted != nil {
		// Prepare publishes no block untainted before state.db is checked
		// against the record.
		isolated, err := n.isolateStale(ctx)
		if err != nil && !isolated {
			return kubeletplugin.Device{}, err
		}
		// Blocks quarantined by an isolation that then failed are
		// published too.
		if perr := n.publishTainted(ctx, r.Device); perr != nil {
			return kubeletplugin.Device{}, errors.Join(err, fmt.Errorf("%w: block %s not shown tainted: %w", reconcile.ErrRetry, r.Device, perr))
		}
		switch {
		case err != nil:
			return kubeletplugin.Device{}, err
		case isolated:
			return kubeletplugin.Device{}, fmt.Errorf("claim %s: block %s is Quarantined", uid, r.Device)
		}
	}
	if err := n.serve(uid); err != nil {
		return kubeletplugin.Device{}, fmt.Errorf("%w: socket of %s: %w", reconcile.ErrRetry, uid, err)
	}
	return kubeletplugin.Device{Requests: []string{r.Request}, PoolName: r.Pool, DeviceName: r.Device,
		CDIDeviceIDs: []string{files.CDIID(uid)}}, nil
}

// replayOrIsolate is replay, and isolates at once, on a row that calls for
// it, if the record does not show the grant's CAS.
func (n *Node) replayOrIsolate(ctx context.Context, uid, block string) (bool, error) {
	done, err := n.replay(ctx, uid, block)
	if !errors.Is(err, errNotShown) {
		return done, err
	}
	switch isolated, ierr := n.isolateStale(ctx); {
	case ierr != nil:
		return false, ierr
	case isolated:
		return false, fmt.Errorf("claim %s: block %s is Quarantined", uid, block)
	}
	return false, err
}

// replay is item 1 of Prepare (design L237 to L239): a claim that holds
// block already gets its files again, and one with a grant intent open
// has it settled. It reports whether the claim holds block.
func (n *Node) replay(ctx context.Context, uid, block string) (bool, error) {
	var b state.BlockRecord
	var revoked bool
	var open *reconcile.Intent
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		var err error
		if b, _, err = tx.tx.Block(n.Record, block); err != nil {
			return err
		}
		if _, revoked, err = tx.tx.Claim(state.Revoked, uid); err != nil {
			return err
		}
		all, err := tx.Intents()
		if i := slices.IndexFunc(all, func(in reconcile.Intent) bool {
			return in.Kind == reconcile.Grant && !in.Abandoned && in.Body.ClaimUID == uid && in.Body.Block == block
		}); i >= 0 {
			open = &all[i]
		}
		return err
	})
	switch {
	case err != nil:
		return false, err
	case open != nil:
		if done, err := n.settle(ctx, *open); err != nil || done {
			return done, err
		}
		return n.replay(ctx, uid, block)
	case b.ClaimUID != uid:
		return false, nil
	case revoked:
		return false, fmt.Errorf("%s: claim %s was unprepared", ClaimRevoked, uid)
	case !slices.Contains(held, b.State):
		return false, fmt.Errorf("claim %s: block %s is %s", uid, block, b.State)
	}
	return n.fill(ctx, uid, func(ctx context.Context) (state.GrantFiles, bool, error) {
		return n.heldFiles(ctx, uid, block)
	}, func(context.Context, state.GrantFiles) (bool, error) { return true, nil })
}

// checkClaim is item 2 of Prepare (design L241 to L244) for a claim
// that holds no block yet. It returns the UID of the claim's Pod.
func (n *Node) checkClaim(ctx context.Context, c *resourceapi.ResourceClaim) (string, error) {
	uid := string(c.UID)
	r := c.Status.Allocation.Devices.Results[0]
	_, extended := c.Annotations[resourceapi.ExtendedResourceClaimAnnotation]
	var pod resourceapi.ResourceClaimConsumerReference
	if len(c.Status.ReservedFor) == 1 {
		pod = c.Status.ReservedFor[0]
	}
	switch {
	case !slices.Contains(n.Namespaces, c.Namespace):
		return "", fmt.Errorf("claim %s: namespace %q is not managed", uid, c.Namespace)
	case c.Annotations[resourceapi.PodResourceClaimAnnotation] == "", extended:
		return "", fmt.Errorf("claim %s is not a Pod's claim from a template", uid)
	case len(c.Status.ReservedFor) != 1 || pod.APIGroup != "" || pod.Resource != "pods":
		return "", fmt.Errorf("claim %s is not reserved for one Pod", uid)
	case r.AdminAccess != nil || len(r.Tolerations) > 0:
		return "", fmt.Errorf("claim %s: allocation with admin access or tolerations", uid)
	}
	return string(pod.UID), n.unused(ctx, uid)
}

// unused fails if uid was granted a block, revoked or retired before.
func (n *Node) unused(ctx context.Context, uid string) error {
	var granted, revoked, retired bool
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		var err error
		if _, granted, err = tx.tx.Claim(state.Granted, uid); err != nil {
			return err
		}
		if _, revoked, err = tx.tx.Claim(state.Revoked, uid); err != nil {
			return err
		}
		_, retired, err = tx.tx.Claim(state.Retired, uid)
		return err
	})
	switch {
	case err != nil:
		return err
	case revoked:
		return fmt.Errorf("%s: claim %s was unprepared", ClaimRevoked, uid)
	case granted:
		return fmt.Errorf("claim %s was granted a block before", uid)
	case retired:
		return fmt.Errorf("claim %s was retired with its block", uid)
	}
	return nil
}

// recheck fails unless uid is not revoked and block is free: items 2 to
// 4 of Prepare, again in a grant's transaction.
func (n *Node) recheck(tx *state.LocalTx, uid, block string) error {
	_, revoked, err := tx.Claim(state.Revoked, uid)
	if err != nil {
		return err
	}
	if revoked {
		return fmt.Errorf("%s: claim %s was unprepared", ClaimRevoked, uid)
	}
	b, _, err := tx.Block(n.Record, block)
	if err != nil {
		return err
	}
	if err := free(block, b); err != nil {
		return err
	}
	blk, err := n.blockOf(tx, block)
	if err != nil {
		return err
	}
	if err := served(block, blk); err != nil {
		return err
	}
	return n.overlap(tx, block)
}

// served fails unless blk is of the build's authority.
func served(block string, blk endpoint.Block) error {
	if blk.Authority != endpoint.BuildAuthority {
		return fmt.Errorf("%s: block %s is granted by %s, not %s", BlockOtherAuthority, block, blk.Authority, endpoint.BuildAuthority)
	}
	return nil
}

// overlap is the rest of item 3 of Prepare (design L245): no other block
// of the record that is not Available binds a port of block, unless it
// retired clean; a retired gateIngress stays taken.
func (n *Node) overlap(tx *state.LocalTx, block string) error {
	all, err := tx.Blocks(n.Record)
	if err != nil {
		return err
	}
	var cand endpoint.Placed
	var others []endpoint.Placed
	for _, b := range all {
		blk, err := n.blockOf(tx, b.Name)
		if err != nil {
			return err
		}
		p := endpoint.Placed{Name: b.Name, Block: blk, Retired: b.State == "Retired", Clean: &b.RetiredClean}
		switch {
		case b.Name == block:
			cand = p
		case b.State != "Available":
			others = append(others, p)
		}
	}
	for _, c := range endpoint.Collisions(others, nil, cand) {
		if c.Rule == endpoint.RuleBindTuple || c.Rule == endpoint.RuleGateReuse || c.Rule == endpoint.RuleRetiredUnclean {
			return fmt.Errorf("%w: block %s overlaps: %v", reconcile.ErrRetry, block, c)
		}
	}
	return nil
}

// free is items 3 and 4 of Prepare (design L245, L246): block b has no
// holder, which may let it go, and it is Available.
func free(block string, b state.BlockRecord) error {
	if b.ClaimUID != "" {
		return fmt.Errorf("%w: %s: block %s is held by claim %s", reconcile.ErrRetry, BlockHeld, block, b.ClaimUID)
	}
	if b.State != "Available" {
		return fmt.Errorf("%s: block %s is %s", BlockNotAvailable, block, b.State)
	}
	if b.Untrusted {
		return fmt.Errorf("%s: block %s is not trusted", BlockNotAvailable, block)
	}
	return nil
}

// grant is items 3 to 7 of Prepare (design L245 to L249): with the block
// free, its ports in a range of the record, no socket on them, its localIP
// on the host and its media counter readable, a relaxation grants it to the
// claim, and its files are written before the grant commits. Relax checks
// the time left, and the base it reads must list the block unretired.
func (n *Node) grant(ctx context.Context, body reconcile.Body) error {
	var b endpoint.Block
	err := n.Ledger.update(ctx, func(tx *ledgerTx) (err error) {
		if b, err = n.blockOf(tx.tx, body.Block); err != nil {
			return err
		}
		if err := served(body.Block, b); err != nil {
			return err
		}
		rec, _, err := tx.tx.Block(n.Record, body.Block)
		if err != nil {
			return err
		}
		if err := free(body.Block, rec); err != nil {
			return err
		}
		return n.overlap(tx.tx, body.Block)
	})
	if err != nil {
		return err
	}
	if err := n.inRange(b); err != nil {
		return fmt.Errorf("%s: %w", BlockNotAvailable, err)
	}
	if err := n.noSockets(ctx, b); err != nil {
		return err
	}
	addrs, err := n.Addresses()
	if err != nil {
		return fmt.Errorf("%w: host addresses: %w", reconcile.ErrRetry, err)
	}
	if !slices.Contains(addrs, b.LocalIP) {
		return fmt.Errorf("%w: localIP %v of block %s is on no interface", reconcile.ErrRetry, b.LocalIP, body.Block)
	}
	if _, err := n.Media(ctx, body.Block); err != nil {
		return fmt.Errorf("%w: counter %s in table inet %s: %w", reconcile.ErrRetry, nftcount.MediaCounter(body.Block), nftcount.Table, err)
	}
	in, err := n.Reconcile.Relax(ctx, reconcile.Grant, body, func(eo *v1alpha1.EndpointOwnership) error {
		if !offers(eo, body.Block) {
			n.withhold(body.Block)
		}
		if !listed(eo, body.Block) {
			return fmt.Errorf("%w: %s: record %s does not list block %s", reconcile.ErrRetry, BlockNotAvailable, eo.Name, body.Block)
		}
		if retires(eo, body.Block) {
			return fmt.Errorf("%s: block %s is retired", BlockNotAvailable, body.Block)
		}
		return nil
	})
	if errors.Is(err, reconcile.ErrTable) {
		n.freeze()
	}
	if err != nil {
		return err
	}
	committed, err := n.fillGrant(ctx, in)
	if err == nil && !committed {
		err = fmt.Errorf("%w: grant of block %s abandoned", reconcile.ErrRetry, body.Block)
	}
	return err
}

// noSockets is item 5 of Prepare (design L247): no socket in the host's
// network namespace on b's media range, gateIngress or relayBackend. A
// scan that is not complete, or finds only sockets without an owner, may
// come out clear later.
func (n *Node) noSockets(ctx context.Context, b endpoint.Block) error {
	media, gate, backend, err := n.scans(ctx, b)
	if err != nil {
		return err
	}
	for _, c := range []struct {
		what string
		scan sockdiag.Scan
	}{
		{"media", media},
		{"gateIngress", gate},
		{"relayBackend", backend},
	} {
		ok, retry := c.scan.Grantable()
		switch {
		case retry:
			return fmt.Errorf("%w: %s of %s: scan incomplete or sockets closing", reconcile.ErrRetry, c.what, endpoint.DeviceName(b))
		case !ok:
			return fmt.Errorf("%s of %s: socket %v is bound", c.what, endpoint.DeviceName(b), c.scan.Live[0].Local)
		}
	}
	return nil
}

// scans reads the sockets on b's media range, gateIngress and
// relayBackend, each from a dump of the sockets that may collide only.
func (n *Node) scans(ctx context.Context, b endpoint.Block) (media, gate, backend sockdiag.Scan, err error) {
	if media, err = n.occupied(ctx, b.LocalIP, sockdiag.UDP, b.MediaFirst, b.MediaLast); err != nil {
		return media, gate, backend, err
	}
	if gate, err = n.occupied(ctx, b.GateIngress.BindIP, sockdiag.UDP, b.GateIngress.Port, b.GateIngress.Port); err != nil {
		return media, gate, backend, err
	}
	backend, err = n.occupied(ctx, b.RelayBackend.BindIP, sockdiag.TCP, b.RelayBackend.Port, b.RelayBackend.Port)
	return media, gate, backend, err
}

// occupied scans the sockets of p on ports first to last that a listener
// on bind collides with, from a dump of those sockets only.
func (n *Node) occupied(ctx context.Context, bind netip.Addr, p sockdiag.Proto, first, last uint16) (sockdiag.Scan, error) {
	s, err := sockdiag.Reader{All: n.Dump, Ports: n.DumpPorts}.Occupied(ctx, bind, p, first, last)
	if err != nil {
		return s, fmt.Errorf("%w: %w", reconcile.ErrRetry, err)
	}
	return s, nil
}

// dumps scans the host's UDP and TCP sockets.
func (n *Node) dumps(ctx context.Context) (udp, tcp sockdiag.Dump, err error) {
	if udp, err = n.Dump(ctx, sockdiag.UDP); err != nil {
		return udp, tcp, fmt.Errorf("%w: UDP scan: %w", reconcile.ErrRetry, err)
	}
	if tcp, err = n.Dump(ctx, sockdiag.TCP); err != nil {
		return udp, tcp, fmt.Errorf("%w: TCP scan: %w", reconcile.ErrRetry, err)
	}
	return udp, tcp, nil
}

// heldFiles returns the files stored for uid's grant of block while uid
// holds it and is not revoked.
func (n *Node) heldFiles(ctx context.Context, uid, block string) (state.GrantFiles, bool, error) {
	var f state.GrantFiles
	ok := false
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		b, _, err := tx.tx.Block(n.Record, block)
		if err != nil || b.ClaimUID != uid {
			return err
		}
		if _, revoked, err := tx.tx.Claim(state.Revoked, uid); err != nil || revoked {
			return err
		}
		f, err = tx.tx.GrantFilesFor(n.Record, uid, b.EndpointSHA256, b.CDISHA256)
		ok = err == nil
		return err
	})
	return f, ok, err
}

// settle finishes a claim's open grant intent: one whose CAS took effect
// gets its files and commits once resume passes it, and one whose CAS never
// went out is abandoned. It reports whether the grant committed.
func (n *Node) settle(ctx context.Context, in reconcile.Intent) (bool, error) {
	if in.State == reconcile.Written {
		// The Prepare that wrote it ended before its CAS.
		return false, n.Ledger.update(ctx, func(tx *ledgerTx) error { return tx.Abandon(in.TxnID) })
	}
	in, err := n.resume(ctx, in)
	if err != nil {
		return false, err
	}
	return n.fillGrant(ctx, in)
}

// fillGrant writes the files of grant intent in, whose CAS took effect,
// and commits it. It reports false when the intent was abandoned first.
func (n *Node) fillGrant(ctx context.Context, in reconcile.Intent) (bool, error) {
	return n.fill(ctx, in.Body.ClaimUID, func(ctx context.Context) (state.GrantFiles, bool, error) {
		return n.intentFiles(ctx, in)
	}, func(ctx context.Context, back state.GrantFiles) (bool, error) {
		return n.commitGrant(ctx, in, back)
	})
}

// intentFiles returns the files stored with grant intent in while it is
// open and its claim not revoked.
func (n *Node) intentFiles(ctx context.Context, in reconcile.Intent) (state.GrantFiles, bool, error) {
	var f state.GrantFiles
	ok := false
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		stored, found, err := tx.tx.Intent(n.Record, in.TxnID)
		if err != nil || !found {
			return err
		}
		abandoned, err := tx.tx.Abandoned(n.Record, in.TxnID)
		if err != nil || abandoned {
			return err
		}
		if _, revoked, err := tx.tx.Claim(state.Revoked, in.Body.ClaimUID); err != nil || revoked {
			return err
		}
		f, err = tx.tx.GrantFilesFor(n.Record, in.Body.ClaimUID, stored.EndpointSHA256, stored.CDISHA256)
		ok = err == nil
		return err
	})
	return f, ok, err
}

// commitGrant commits grant intent in to Prepared with the files read
// back, or reports false when the intent was abandoned meanwhile.
func (n *Node) commitGrant(ctx context.Context, in reconcile.Intent, back state.GrantFiles) (bool, error) {
	uid, block := in.Body.ClaimUID, in.Body.Block
	err := n.commitBlockState(ctx, block, func(tx *ledgerTx, _ state.BlockRecord) (string, error) {
		open, err := tx.Intents()
		if err != nil {
			return "", err
		}
		if i := slices.IndexFunc(open, func(o reconcile.Intent) bool { return o.TxnID == in.TxnID }); i < 0 || open[i].Abandoned {
			return "", errAbandoned
		}
		if err := tx.tx.CommitGrantFiles(n.Record, in.TxnID, files.CDIID(uid), back); err != nil {
			return "", err
		}
		err = tx.tx.ChangeBlock(n.Record, block, func(b *state.BlockRecord) error {
			b.ClaimUID, b.PodUID = uid, in.Body.PodUID
			return nil
		})
		if err != nil {
			return "", err
		}
		e := state.ClaimEntry{Record: n.Record, Block: block, Time: n.Ledger.Now().UnixNano(), Source: state.SourcePrepare}
		if _, err := tx.tx.AddClaim(state.Granted, uid, e); err != nil {
			return "", err
		}
		return "Prepared", n.Reconcile.Commit(tx, in.TxnID)
	})
	if errors.Is(err, errAbandoned) {
		return false, nil
	}
	return err == nil, err
}
