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
	"cmp"
	"context"
	"crypto/rand"
	"encoding"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// checkStateDir is state.CheckStateDir; a seam for tests.
var checkStateDir = state.CheckStateDir

// verifyDB and verifyAgain are state.Verify and state.VerifyAgain; seams
// for tests.
var (
	verifyDB    = state.Verify
	verifyAgain = state.VerifyAgain
)

// verified is what a start's verification of state.db found besides its
// verdict.
type verified struct {
	// lostCommit is the note in the run directory of a last commit
	// this boot's state.db may have lost, "" for none.
	lostCommit string
	excluded   []string // the causes of the mismatches that did not stand
	suspect    bool     // the boot's excluded mismatches reached the threshold
}

// runFile is the file of path, such as state.CommitErrorPath, in the run
// directory runDir.
func runFile(runDir, path string) string { return filepath.Join(runDir, filepath.Base(path)) }

// openState takes the single-instance locks, the abstract socket and the
// flock of the lock file in dir, through acquire, and checks dir against
// its baseline, whose difference stops the start. Then it opens dir's
// state.db, made first if it is not there, once what a crash left is
// recovered. An existing state.db is verified first, after the commit the
// marker in runDir names is settled: a corrupt one is archived, and the
// new database in its place, which marks the archive, opened. Any other
// verdict but a usable database stops the start, and leaves the marker. A
// commit of unknown outcome gets its marker before the locks are released.
// v is verify's, also when the start stops, with the note of a lost
// commit that a start of this boot left: the next commit writes over the
// meta page that showed the loss.
func openState(ctx context.Context, dir, runDir string, acquire func(path string) (*state.Lock, error), productUUID, bootID string) (_ *state.Lock, _ *bolt.DB, v verified, _ error) {
	lock, err := acquire(filepath.Join(dir, filepath.Base(state.LockPath)))
	if err != nil {
		return nil, nil, v, err
	}
	path := filepath.Join(dir, state.DBName)
	err = checkStateDir(dir)
	if err == nil {
		v, err = verify(ctx, dir, runDir, productUUID, bootID)
	}
	note := runFile(runDir, state.LostCommitPath)
	switch {
	case err == nil && v.lostCommit != "":
		err = state.NoteLostCommit(note, bootID)
	case err == nil:
		var noted bool
		if noted, err = state.LostCommitNoted(note, bootID); noted {
			v.lostCommit = note
		}
	}
	var db *bolt.DB
	if err == nil {
		db, err = state.OpenDB(path)
	}
	if err != nil {
		noteCommit(runDir, bootID, err)
		return nil, nil, v, errors.Join(err, closeLock(lock))
	}
	if err := os.Remove(runFile(runDir, state.CommitErrorPath)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, v, errors.Join(err, db.Close(), lock.Close())
	}
	return lock, db, v, nil
}

// noteCommit writes the marker in runDir of the commit in err, if that may
// have happened, for the next start in the boot to settle (design L403).
func noteCommit(runDir, bootID string, err error) {
	ce, ok := errors.AsType[*state.CommitError](err)
	if !ok || !ce.Unknown {
		return
	}
	if err := state.NoteCommitError(runFile(runDir, state.CommitErrorPath), bootID, ce, time.Now()); err != nil {
		slog.Error("commit error marker not written", "err", err)
	}
}

// verify recovers dir after a crash, then verifies its state.db, or makes
// the first one. A corrupt one, or one whose mismatch the verification
// excluded, is verified again (VerifyAgain): it is archived when both
// find it corrupt, and used when the second finds it usable, which counts
// an excluded mismatch in runDir's host health.
func verify(ctx context.Context, dir, runDir, productUUID, bootID string) (v verified, err error) {
	marker := runFile(runDir, state.CommitErrorPath)
	done, r := state.Recover(ctx, dir, marker, bootID, time.Now())
	if r.Verdict != 0 {
		return v, &state.RefusalError{Path: filepath.Join(dir, state.NewDBName), Report: r}
	}
	if done != "" {
		slog.Warn("state directory recovered", "dir", dir, "done", done)
	}
	path := filepath.Join(dir, state.DBName)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return v, state.CreateDB(dir, productUUID)
	}
	unwritten, err := state.SettleCommit(path, marker, bootID)
	if err != nil {
		return v, &state.RefusalError{Path: path, Report: state.Report{Verdict: state.Incomplete, Evidence: "before the verification: " + err.Error()}}
	}
	r = verifyDB(ctx, path, productUUID, unwritten)
	if r.Verdict == state.Corrupt || r.Excluded != "" {
		// Before an archive, whatever the evidence (design L403).
		first := r
		r = verifyAgain(ctx, path, productUUID, unwritten)
		for _, cause := range []string{first.Excluded, r.Excluded} {
			if cause != "" {
				v.excluded = append(v.excluded, cause)
			}
		}
		switch {
		case r.Verdict == state.Corrupt && first.Verdict == state.Corrupt:
			// The marker's transaction is the archived file's.
			if err := os.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return v, err
			}
			_, err := state.ArchiveDB(dir, productUUID, bootID, first.Evidence, time.Now())
			return v, err
		case r.Verdict == state.Corrupt:
			r = state.Report{Verdict: state.Incomplete, Evidence: fmt.Sprintf("%s, after a mismatch excluded: %s", r.Evidence, first.Evidence)}
		case r.Verdict == 0:
			if first.Verdict == state.Corrupt {
				v.excluded = append(v.excluded, "second verification")
			}
			health := runFile(runDir, state.HostHealthPath)
			if v.suspect, err = state.NoteExclusion(health, bootID, time.Now()); err != nil {
				slog.Warn("host health not written", "path", health, "err", err)
			}
		}
	}
	if r.Verdict != 0 {
		return v, &state.RefusalError{Path: path, Report: r}
	}
	if r.LostCommit {
		v.lostCommit = runFile(runDir, state.LostCommitPath)
	}
	return v, nil
}

// reportVerified sends the Events of a start's verification: each
// mismatch it excluded, the boot's host integrity once excluded
// mismatches reach the threshold, and a refusal of state.db, which it
// also logs.
func (n *Node) reportVerified(ctx context.Context, v verified, err error) {
	ctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	for i, cause := range v.excluded {
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "StateMismatchExcluded", fmt.Sprintf("%d %s", i+1, cause),
			fmt.Sprintf("a %s mismatch did not stand: excluded by %s", state.DBName, cause))
	}
	if v.suspect {
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "StateHostIntegritySuspect", "",
			fmt.Sprintf("%s mismatches were excluded twice or more in this boot: drain this node and check its hardware", state.DBName))
	}
	if re, ok := errors.AsType[*state.RefusalError](err); ok {
		slog.Error("state database refused", "err", err)
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "StateRefused", re.Path, err.Error())
	}
}

// dropLostCommit removes the note of a lost commit, once the record is
// isolated or its history is left behind.
func (n *Node) dropLostCommit() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.lostCommit == "" {
		return nil
	}
	if err := os.Remove(n.lostCommit); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	n.lostCommit = ""
	return nil
}

// newArchive returns the marker of a state.db the corruption path made,
// while record has acked no generation in it.
func newArchive(tx *state.LocalTx, record string) (state.Marker, bool, error) {
	mk, ok, err := tx.Marker()
	if err != nil || !ok {
		return mk, false, err
	}
	g, _ := tx.Gen(record)
	return mk, g.AckedGen == 0, nil
}

// reportOwner logs and sends, as a Warning Event, the machine UUID and
// incarnation of l: report gives the message, ReenrollReport on row 2
// (design L441), EnrollReport on row 1 for a record that is gone.
func (n *Node) reportOwner(ctx context.Context, l reconcile.Local, report func(record, machineUUID string, incarnation int64) string) {
	msg := report(n.Record, l.MachineUUID, l.Incarnation)
	slog.Warn(msg)
	n.kubeEvents.Send(ctx, corev1.EventTypeWarning, endpoint.ReenrollReason, n.Record, msg)
}

// refuseOlder is row 2 (design L417): it reports the owner to append to eo
// and adds a conflict, which freezes the record for its older owner too.
func (n *Node) refuseOlder(ctx context.Context, eo *v1alpha1.EndpointOwnership, l reconcile.Local) error {
	n.reportOwner(ctx, l, endpoint.ReenrollReport)
	return n.addConflict(ctx, eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation, endpoint.OlderOwner)
}

// viewGone is state.View in reportGone; a seam for tests.
var viewGone = state.View

// reportGone logs and sends, as a Warning Event, the EnrollReport of each
// record that db holds with an acked generation and that is not in all,
// the API server's records (row 1). A record whose gen does not read is
// left out, and a failed read of db is only logged.
func (n *Node) reportGone(ctx context.Context, db *bolt.DB, all []v1alpha1.EndpointOwnership, machineUUID string) {
	gone := map[string]int64{} // record to incarnation
	err := viewGone(db, func(tx *state.LocalTx) error {
		for _, r := range tx.Records() {
			g, err := tx.Gen(r)
			if err != nil || g.AckedGen == 0 || slices.ContainsFunc(all, func(eo v1alpha1.EndpointOwnership) bool { return eo.Name == r }) {
				continue
			}
			gone[r] = int64(g.Incarnation)
		}
		return nil
	})
	if err != nil {
		slog.Warn("state.db not read to report records gone", "err", err)
	}
	for _, r := range slices.Sorted(maps.Keys(gone)) {
		slog.Warn("record not on the API server", "record", r, "machineUUID", machineUUID, "incarnation", gone[r])
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, endpoint.ReenrollReason, r, endpoint.EnrollReport(r, machineUUID, gone[r]))
	}
}

// RowError is a row of the reconcile table for which the node does not
// serve the record.
type RowError struct {
	Record string
	Row    int
}

func (e *RowError) Error() string {
	return fmt.Sprintf("record %s: reconcile row %d: the record is not served", e.Record, e.Row)
}

// reconcileStart runs the reconcile table for n's record against eo at
// start (design L415): row 5 completes an intent of this boot or an
// initialization, rows 6 and 7 initialize the record, after a transfer
// with its blocks Quarantined, rows 3, 9, 10 and 13 isolate its blocks,
// 3, 9 and 10 with a conflict, as do 10 and 13 below row 4 without one,
// which is frozen otherwise and abandons a relaxation of row 5, and the
// intents an earlier boot left, instead of completing them, row 3 then
// refuses the record, row 11 goes on to row 12 or 14, and row 12 is the
// normal case, where the first start of a boot writes its bootNonce once
// the intents an earlier boot left are abandoned, as rows 8 and 14 write
// the record back. The record of a retired address stays frozen and goes on
// to rows 4, 5, 8, 12 and 14 as well; on row 3 it is refused, and on any
// other row left as it is; a row that isolates marks its blocks Untrusted.
// A round without a conclusion is retried.
func (n *Node) reconcileStart(ctx context.Context, eo *v1alpha1.EndpointOwnership) error {
	e, err := external(eo)
	if err != nil {
		return err
	}
	all, bad := n.toIsolate(eo)
	scan := n.scan(ctx, append(unparsed(eo), all...))
	var l reconcile.Local
	var d reconcile.Decision
	archived := false
	err = n.Ledger.update(ctx, func(tx *ledgerTx) error {
		if l, err = n.local(tx, scan, e.WriteID); err != nil {
			return err
		}
		d = reconcile.Evaluate(l, e)
		if o := eo.Spec.Owners[len(eo.Spec.Owners)-1]; o.NodeName != n.NodeName && o.MachineUUID != l.MachineUUID {
			// The last owner is another machine on another node, whatever
			// the incarnations. Row 3 isolates too, and leaves the note of
			// a lost commit to the node's own record.
			d = reconcile.Decision{Row: 3}
			return nil
		}
		// state.db went back within this boot, or may have lost its last
		// commit (design L405): row 13 before the table. A new database of
		// a corruption path is left to row 9 until its record acks a
		// generation (design L407), and one a transfer leaves behind to
		// row 7.
		if _, archived, err = newArchive(tx.tx, n.Record); err != nil {
			return err
		}
		if !archived && d.Row != 7 {
			n.mu.Lock()
			back := n.lostCommit != ""
			n.mu.Unlock()
			if n.Ledger.Mirror != "" && !back {
				g, _ := tx.tx.Gen(n.Record)
				back, err = state.MirrorAhead(n.Ledger.Mirror, n.Record, g)
			}
			if err != nil || back {
				d = reconcile.Decision{Row: 13}
				return err
			}
		}
		if bad != nil && isolation(d) == 0 {
			return bad
		}
		if d.Row == 1 && untrusted(d) {
			if d.Then != 3 {
				// So that an initialization later finds the blocks marked.
				if err := n.ensure(tx, eo); err != nil {
					return err
				}
			}
			// Row 3 ends the node, and the record may be another by the
			// next round.
			return n.markUntrusted(tx, eo)
		}
		if cmp.Or(d.Then, d.Row) != 12 && !slices.Contains(d.Under4, 11) {
			return nil
		}
		// The record is ahead of localGen when a CAS came after its intent
		// was abandoned (row 11): its relaxation is left out.
		return tx.SetGens(max(l.LocalGen, e.Generation), max(l.AckedGen, e.Generation))
	})
	if err == nil && (archived || d.Row == 7) {
		// The history whose last commit was lost is left behind.
		err = n.dropLostCommit()
	}
	if err == nil {
		n.frozen.Store(frozen(d))
		n.notMine.Store(d.Row == 3)
		if d.Row == 1 {
			slog.Warn("record frozen: its address is retired", "record", n.Record)
		}
	}
	row := cmp.Or(d.Then, d.Row)
	switch {
	case err != nil:
		return err
	case d.Row == reconcile.NoConclusion:
		return fmt.Errorf("%w: record %s: the socket scan is not complete", reconcile.ErrRetry, n.Record)
	case d.KeepInit, row == 5 && e.BootNonce == n.Reconcile.BootNonce:
		i := slices.IndexFunc(l.OpenIntents, func(in reconcile.Intent) bool { return in.TxnID == e.TxnID })
		if err := n.complete(ctx, l.OpenIntents[i]); err != nil {
			return err
		}
		return n.reconcileStart(ctx, eo)
	case (d.Row == 6 || d.Row == 7 && l.Incarnation == eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation) &&
		slices.ContainsFunc(l.OpenIntents, func(in reconcile.Intent) bool { return !in.Abandoned }):
		// An earlier initialization is open, and its CAS did not take
		// effect. The next round goes on from the record settling it left.
		if _, err := n.settleLeft(ctx, l.OpenIntents); err != nil {
			return err
		}
		return fmt.Errorf("%w: record %s: an initialization left open was settled", reconcile.ErrRetry, n.Record)
	case d.Row == 6:
		blocks, err := specBlocks(eo)
		if err != nil {
			return err
		}
		return n.initialize(ctx, eo, blocks)
	case d.Row == 7:
		return n.transfer(ctx, eo)
	case d.Row == 3:
		// Another machine's record is never served. Each step runs, so
		// that one failing does not keep the others out, and the
		// BlockQuarantines are synced here: a refused record gets no round.
		if l.HasRecord {
			err = errors.Join(n.isolate(ctx, eo, all, 3), n.SyncBlockQuarantines(ctx))
		} else {
			// Nothing of it is stored here.
			err = n.killHolders(ctx, eo, all)
		}
		err = errors.Join(err, n.addRefusal(ctx, eo, err == nil && bad == nil))
		if bad != nil {
			return errors.Join(bad, err) // without the row error, which may end Run
		}
		return errors.Join(err, &RowError{n.Record, d.Row})
	case isolation(d) != 0:
		return n.isolateRow(ctx, eo, d)
	case slices.Contains(d.Under4, 5):
		in := l.OpenIntents[slices.IndexFunc(l.OpenIntents, func(in reconcile.Intent) bool { return in.TxnID == e.TxnID })]
		if in.Kind == reconcile.AuthorizeStart && in.Body.CallerBootID != n.BootID {
			err = n.quarantineStart(ctx, in)
		} else {
			err = n.abandonLeft(ctx, in)
		}
		if err != nil {
			return err
		}
		// Row 11 for its CAS.
		return n.reconcileStart(ctx, eo)
	case row == 4:
		// Frozen: no relaxation passes its base check while a conflict is
		// unacked.
		slog.Warn("record frozen by unacked conflicts", "record", n.Record, "conflicts", e.UnackedConflicts)
		_, err := n.leaveBoot(ctx, e.BootNonce, l.OpenIntents)
		return err
	case d.Row == 2:
		return errors.Join(n.refuseOlder(ctx, eo, l), &RowError{n.Record, d.Row})
	case d.Row == 1 && !slices.Contains([]int{3, 5, 8, 12, 14}, row):
		// Neither initialized nor isolated.
		return nil
	case !slices.Contains([]int{5, 8, 12, 14}, row):
		return &RowError{n.Record, row}
	}
	left, err := n.leaveBoot(ctx, e.BootNonce, l.OpenIntents)
	switch {
	case err != nil:
		return err
	case left:
		// Row 11 for a CAS of an abandoned intent.
		return n.reconcileStart(ctx, eo)
	case row == 5:
		return &RowError{n.Record, row}
	}
	open, err := n.settleLeft(ctx, l.OpenIntents)
	if err != nil || open {
		return err
	}
	return n.writeBack(ctx)
}

// local is the reconcile table's view of n's record in tx, with the
// socket scan's result and whether its history holds w, the record's
// writeID.
func (n *Node) local(tx *ledgerTx, scan reconcile.Scan, w ids.WriteID) (reconcile.Local, error) {
	l := reconcile.Local{MachineUUID: n.Reconcile.MachineUUID, Scan: scan}
	// A record that is not there is left to initialize.
	if g, ok, err := tx.gen(); err != nil {
		return l, err
	} else if ok {
		l.HasRecord = g.AckedGen > 0
		l.Incarnation, l.LocalGen, l.AckedGen = int64(g.Incarnation), g.LocalGen, g.AckedGen
		if l.OpenIntents, err = tx.Intents(); err != nil {
			return l, err
		}
	}
	seen, err := tx.WriteIDSeen(w)
	if err != nil {
		return l, fmt.Errorf("%w: record %s: writeID history: %w", reconcile.ErrRetry, n.Record, err)
	}
	l.WriteIDSeen = func(x ids.WriteID) bool { return x == w && seen }
	boots, err := tx.tx.Boots()
	l.NonceSeen = func(x ids.Nonce) bool {
		return slices.ContainsFunc(boots, func(b state.BootEntry) bool { return b.Nonce == x })
	}
	return l, err
}

// leaveBoot abandons the intents an earlier boot left open (design L378
// to L380): a grant with its files, a relaxation, and an AuthorizeStart,
// whose block goes to Quarantined. An AuthorizeStart names its caller's
// boot. A grant or relaxation is an earlier boot's while the record does
// not carry this boot's bootNonce: until it does, no relaxation of this
// boot is sent. It reports whether it abandoned any.
func (n *Node) leaveBoot(ctx context.Context, nonce ids.Nonce, intents []reconcile.Intent) (bool, error) {
	left := false
	for _, in := range intents {
		var err error
		switch {
		case in.Abandoned || in.Init:
			continue
		case in.Kind == reconcile.AuthorizeStart && in.Body.CallerBootID != n.BootID:
			err = n.quarantineStart(ctx, in)
		case in.Kind == reconcile.AuthorizeStart || nonce == n.Reconcile.BootNonce:
			continue
		default:
			err = n.abandonLeft(ctx, in)
		}
		if err != nil {
			return false, err
		}
		left = true
	}
	return left, nil
}

// quarantineStart moves the block of AuthorizeStart in to Quarantined
// under the intent's epoch, which calls may have used: a disk snapshot
// can fall between its CAS and its commit. The tightening abandons in.
func (n *Node) quarantineStart(ctx context.Context, in reconcile.Intent) error {
	b := in.Body
	var event ids.EventID
	err := n.commitBlockState(ctx, b.Block, func(tx *ledgerTx, r state.BlockRecord) (string, error) {
		if err := n.addEpoch(tx, b); err != nil {
			return "", err
		}
		var err error
		event, err = n.addQuarantine(tx, state.Event{Block: b.Block, Reason: "StartingAcrossBoot", BlockState: r.State, Epoch: b.Epoch}, r.ClaimUID)
		return "Quarantined", err
	})
	if err != nil {
		return err
	}
	// No relay of an earlier boot is left to kill. A failed Create does not
	// end the start: SyncBlockQuarantines tries it again.
	if err := n.blockQuarantine(ctx, event); err != nil {
		return fmt.Errorf("%w: %w", reconcile.ErrRetry, err)
	}
	return nil
}

// abandonLeft abandons in once a grant's files are gone, under its
// claim's per-UID lock, so that a crash between leaves it to the next
// start.
func (n *Node) abandonLeft(ctx context.Context, in reconcile.Intent) error {
	abandon := func(ctx context.Context) error {
		return n.Ledger.update(ctx, func(tx *ledgerTx) error { return tx.Abandon(in.TxnID) })
	}
	if in.Kind != reconcile.Grant {
		return abandon(ctx)
	}
	uid := in.Body.ClaimUID
	ctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(uid), locks.PerUIDWait)
	if err != nil {
		return fmt.Errorf("%w: per-UID lock of %s: %w", reconcile.ErrRetry, uid, err)
	}
	defer release()
	if err := errors.Join(files.RemoveFile(n.CDI, files.CDIFileName(uid)), files.RemoveConfigDir(n.Claims, uid)); err != nil {
		return err
	}
	return abandon(ctx)
}

// settleLeft settles the intents an earlier process left open (decision
// 8): one never sent is abandoned and a sent one goes through RetryCAS,
// and one that took effect is completed as row 5. A sent grant stays open
// for the claim's next Prepare, which settles and commits it in one call;
// a sent AuthorizeStart whose caller has ended is abandoned instead.
func (n *Node) settleLeft(ctx context.Context, intents []reconcile.Intent) (open bool, err error) {
	for _, in := range intents {
		switch {
		case in.Abandoned:
			continue
		case in.Kind == reconcile.Grant && in.State != reconcile.Written:
			open = true
			continue
		case in.State == reconcile.Written:
			err = n.Ledger.update(ctx, func(tx *ledgerTx) error { return tx.Abandon(in.TxnID) })
		case in.Kind == reconcile.AuthorizeStart && in.State == reconcile.Sent:
			var ended bool
			if ended, err = n.abandonEnded(ctx, in); err == nil && !ended {
				in, err = n.Reconcile.RetryCAS(ctx, in.TxnID)
			}
		case in.State == reconcile.Sent:
			in, err = n.Reconcile.RetryCAS(ctx, in.TxnID)
		}
		if err != nil {
			return false, err
		}
		if in.State == reconcile.Confirmed {
			if err := n.complete(ctx, in); err != nil {
				return false, err
			}
		}
	}
	return open, nil
}

// errNotShown marks a record that does not show the CAS of an intent.
var errNotShown = errors.New("the record does not show the intent's CAS")

// resume readies intent in, whose CAS went out earlier, for its commit.
// RetryCAS settles a Sent one. A Confirmed relaxation is abandoned, and a
// grant's files removed, if the record fails CheckOwner (design L431) or
// does not show its CAS.
func (n *Node) resume(ctx context.Context, in reconcile.Intent) (reconcile.Intent, error) {
	in, err := n.resumeIntent(ctx, in)
	// The reconcile table must settle the record first.
	if errors.Is(err, reconcile.ErrTable) {
		n.freeze()
	}
	return in, err
}

// resumeIntent is resume without the freeze.
func (n *Node) resumeIntent(ctx context.Context, in reconcile.Intent) (reconcile.Intent, error) {
	switch {
	case in.State == reconcile.Sent:
		return n.Reconcile.RetryCAS(ctx, in.TxnID)
	case in.Init:
		return in, nil
	}
	eo, err := n.readRecord(ctx)
	if err != nil {
		return in, err
	}
	err = n.Reconcile.CheckOwner(eo)
	if err == nil && !reconcile.Shows(eo, in) {
		err = errNotShown
	}
	if err != nil {
		return in, errors.Join(fmt.Errorf("%w: %w", reconcile.ErrRetry, err), n.abandonLeft(ctx, in))
	}
	return in, nil
}

// complete is row 5 (design L420) for intent in, whose CAS took effect:
// an initialization is committed, a grant once its files are written, an
// AuthorizeStart of this boot while its caller runs, a relaxation of a
// block cooling in this boot makes it Available, or Quarantined if it is
// Unregistered or its media counter moved, and one of a block state.db does
// not hold adds it. An AuthorizeStart whose caller has ended or whose block
// is Untrusted is abandoned, and so is an offer whose media counter or
// RelayEpoch cannot be read, or whose RelayEpoch does not exist. An intent
// of a block whose quarantine is still to be stored is abandoned, with that
// quarantine if state.db holds the block.
// Any other intent, one of an earlier boot, stops the start.
func (n *Node) complete(ctx context.Context, in reconcile.Intent) error {
	ctx = context.WithoutCancel(ctx)
	n.mu.Lock()
	unstored := n.unstored[in.Body.Block]
	n.mu.Unlock()
	if unstored != "" {
		// Other blocks' wait until rewatch, to kill their relays.
		if err := n.retryQuarantine(ctx, in.Body.Block, unstored); err != nil {
			return fmt.Errorf("%w: %w", reconcile.ErrRetry, err)
		}
		// AddBlocks quarantines a block that state.db does not hold.
		return n.Ledger.update(ctx, func(tx *ledgerTx) error { return tx.Abandon(in.TxnID) })
	}
	in, err := n.resume(ctx, in)
	if err != nil {
		return err
	}
	switch {
	case in.Init:
		return n.commitInit(ctx, in.TxnID)
	case in.Kind == reconcile.Grant:
		if err := fault.Point(fault.ReconcileRow5Files); err != nil {
			return err
		}
		done, err := n.fillGrant(ctx, in)
		if err == nil && !done {
			err = fmt.Errorf("%w: grant %v was abandoned", reconcile.ErrRetry, in.TxnID)
		}
		return err
	case in.Kind == reconcile.AuthorizeStart && in.Body.CallerBootID == n.BootID:
		ended, err := n.abandonEnded(ctx, in)
		if err != nil || ended {
			return err
		}
		err = n.commitAuthorize(ctx, in)
		if errors.As(err, new(refusal)) {
			return nil
		}
		return err
	case in.Body.ToState == "Available":
		var b state.BlockRecord
		var ok bool
		if err := n.Ledger.update(ctx, func(tx *ledgerTx) (err error) { b, ok, err = tx.tx.Block(n.Record, in.Body.Block); return err }); err != nil {
			return err
		}
		switch {
		case !ok:
			return n.completeAdd(ctx, in)
		case b.State == "Cooling" && b.StateBootID == n.BootID:
			done, err := n.quarantineUnregistered(ctx, in.Body.Block, b)
			unread := "RelayEpochUnread"
			if err == nil && !done {
				// The read before the CAS was an earlier round's.
				var reason string
				reason, err = n.moved(ctx, state.NamedBlock{Name: in.Body.Block, BlockRecord: b})
				unread = "MediaCounterUnread"
				if reason != "" {
					done, err = true, n.quarantine(ctx, in.Body.Block, "Cooling", reason)
				}
			}
			if err != nil && !done {
				// An open intent keeps every other block from an offer.
				slog.Warn("offer withdrawn", "block", in.Body.Block, "err", err)
				return n.Ledger.update(ctx, func(tx *ledgerTx) error {
					return n.Reconcile.Tighten(tx, reconcile.Change{Block: in.Body.Block, ToState: "Cooling", Reason: unread})
				})
			}
			if done {
				return err
			}
			return n.commitOffer(ctx, in)
		}
	}
	return &RowError{n.Record, 5}
}

// writeBack writes what this node holds over a record that shows less, as
// a restore of etcd leaves it. This boot's bootNonce goes over an earlier
// boot's on row 12 (design L394), and rows 8 and 14 also get localGen and
// the node's incarnation (design L423, L429). Until then no relaxation or
// sync passes its base check. It adds the Retired blocks that
// status.retiredBlocks lacks. On any other row, or with an intent open, it
// writes nothing. The record of a retired address is written too, as each
// of its blocks is listed like any other Retired one, and stays frozen.
func (n *Node) writeBack(ctx context.Context) error {
	gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	eo, _, err := n.Reconcile.External.Get(gctx, n.Record)
	cancel()
	if err != nil {
		return fmt.Errorf("%w: read record %s: %w", reconcile.ErrRetry, n.Record, err)
	}
	e, err := external(eo)
	if err != nil {
		return err
	}
	out := eo.DeepCopy()
	st := &out.Status
	behind := false
	err = n.Ledger.view(func(tx *ledgerTx) error {
		l, d, err := n.evaluate(tx, e)
		if err != nil || slices.ContainsFunc(l.OpenIntents, func(in reconcile.Intent) bool { return !in.Abandoned }) {
			return err
		}
		switch cmp.Or(d.Then, d.Row) {
		case 8, 14:
			behind = true
			st.Generation, st.WriterIncarnation = int64(l.LocalGen), l.Incarnation
		case 12:
		default:
			return nil
		}
		st.BootNonce = n.Reconcile.BootNonce.String()
		// A tightening left to sync lists its block itself.
		if st.Generation != int64(l.LocalGen) {
			return nil
		}
		held, err := tx.Holdings()
		st.RetiredBlocks = reconcile.AppendRetired(eo, held)
		return err
	})
	if err != nil || equality.Semantic.DeepEqual(out.Status, eo.Status) {
		return err
	}
	var w ids.WriteID
	if err := n.Ledger.update(ctx, func(tx *ledgerTx) (err error) { w, err = tx.NextWriteID(); return err }); err != nil {
		return err
	}
	st.WriteID = w.String()
	wctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	if _, err := n.Reconcile.External.UpdateStatus(wctx, out, eo.ResourceVersion); err != nil {
		return fmt.Errorf("%w: write back record %s: %w", reconcile.ErrRetry, n.Record, err)
	}
	if behind {
		msg := fmt.Sprintf("record %s was older than this node's state: generation %d written over %d", n.Record, st.Generation, eo.Status.Generation)
		slog.Warn(msg)
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "RecordWrittenBack", n.Record, msg)
	}
	return nil
}

// initialize is row 6: the record and its blocks, Available, unless an
// earlier start stored them, then the initialization's relaxation.
func (n *Node) initialize(ctx context.Context, eo *v1alpha1.EndpointOwnership, blocks []endpoint.Block) error {
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		_, ok, err := tx.gen()
		if err = errors.Join(err, n.ensure(tx, eo)); err != nil {
			return err
		}
		if ok {
			// Initializations that failed before their CAS took
			// generations that were never written.
			return tx.dropUnsynced()
		}
		for _, b := range blocks {
			if err := tx.tx.AddBlock(n.Record, n.available(b)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	in, err := n.Reconcile.Relax(ctx, reconcile.Init6, reconcile.Body{}, nil)
	if err != nil {
		return err
	}
	return n.commitInit(ctx, in.TxnID)
}

// commitInit commits initialization txn, whose CAS took effect. The CAS
// does not list the blocks Retired before it, so each is tightened again.
func (n *Node) commitInit(ctx context.Context, txn ids.TxnID) error {
	return n.Ledger.update(context.WithoutCancel(ctx), func(tx *ledgerTx) error {
		if err := n.Reconcile.Commit(tx, txn); err != nil {
			return err
		}
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			if b.State != "Retired" {
				continue
			}
			if err := n.Reconcile.Tighten(tx, reconcile.Change{Block: b.Name, ToState: "Retired", Reason: "Retire"}); err != nil {
				return err
			}
		}
		return nil
	})
}

// available is b as a new block record, Available from now.
func (n *Node) available(b endpoint.Block) state.BlockRecord {
	def := strings.Split(strings.TrimSuffix(string(endpoint.CanonicalBytes(b)), "\n"), "\n")
	return state.BlockRecord{Def: def, State: "Available", StateBootID: n.BootID, StateBoottime: n.Boottime()}
}

// unparsed returns each entry of eo that does not parse as a block of only
// its address and ports, which the CRD checks, for the socket scan.
func unparsed(eo *v1alpha1.EndpointOwnership) []endpoint.Block {
	var out []endpoint.Block
	ip, _ := netip.ParseAddr(eo.Spec.LocalIP)
	for _, e := range eo.Spec.Blocks {
		if b, _ := endpoint.ParseBlockEntry(eo.Spec, e); b != (endpoint.Block{}) {
			continue
		}
		out = append(out, endpoint.Block{LocalIP: ip, MediaFirst: uint16(e.MediaFirst), MediaLast: uint16(e.MediaLast),
			GateIngress:  endpoint.Listener{BindIP: ip, Port: uint16(e.GateIngress.Port)},
			RelayBackend: endpoint.Listener{BindIP: netip.AddrFrom4([4]byte{127, 0, 0, 1}), Port: uint16(e.RelayBackend.Port)}})
	}
	return out
}

// scan is what the socket scan finds on the ports of blocks.
func (n *Node) scan(ctx context.Context, blocks []endpoint.Block) reconcile.Scan {
	for _, b := range blocks {
		err := n.noSockets(ctx, b)
		switch {
		case errors.Is(err, reconcile.ErrRetry):
			return reconcile.ScanUnknown
		case err != nil:
			return reconcile.ScanFound
		}
	}
	return reconcile.ScanEmpty
}

// specBlocks parses the blocks of eo that are not retired; each must
// carry its device name.
func specBlocks(eo *v1alpha1.EndpointOwnership) ([]endpoint.Block, error) {
	var out []endpoint.Block
	for _, e := range eo.Spec.Blocks {
		if e.Retired {
			continue
		}
		b, err := endpoint.ParseBlockEntry(eo.Spec, e)
		if err != nil {
			return nil, fmt.Errorf("record %s block %s: %w", eo.Name, e.Name, err)
		}
		out = append(out, b)
	}
	return out, nil
}

// allBlocks returns the blocks of eo, retired or not, for isolation and the
// socket scan: a relay may still run on one. An entry that only has the
// wrong name counts as the block its fields give. The error names each
// entry that does not parse and is not retired; a retired one is logged.
func allBlocks(eo *v1alpha1.EndpointOwnership) ([]endpoint.Block, error) {
	var out []endpoint.Block
	var bad error
	for _, e := range eo.Spec.Blocks {
		b, err := endpoint.ParseBlockEntry(eo.Spec, e)
		if b != (endpoint.Block{}) {
			out = append(out, b)
		}
		switch {
		case err != nil && e.Retired:
			slog.Warn("retired block does not parse", "record", eo.Name, "block", e.Name, "err", err)
		case err != nil:
			bad = errors.Join(bad, fmt.Errorf("record %s block %s: %w", eo.Name, e.Name, err))
		}
	}
	return out, bad
}

// toIsolate is allBlocks with the blocks that state.db holds: the record
// may not list one, or an entry that does not parse may stand for it. The
// blocks it returns with an error are to be isolated all the same, and the
// error is noted as a refused write, for which CollectEpochs waits.
func (n *Node) toIsolate(eo *v1alpha1.EndpointOwnership) ([]endpoint.Block, error) {
	out, bad := allBlocks(eo)
	err := n.Ledger.view(func(tx *ledgerTx) error {
		stored, err := tx.tx.Blocks(n.Record)
		for _, s := range stored {
			b, berr := n.blockOf(tx.tx, s.Name)
			if berr == nil && !slices.Contains(out, b) {
				out = append(out, b)
			}
			err = errors.Join(err, berr)
		}
		return err
	})
	if err = errors.Join(bad, err); err != nil {
		n.Ledger.refused.Store(true)
	}
	return out, err
}

// external is the reconcile table's view of eo.
func external(eo *v1alpha1.EndpointOwnership) (reconcile.External, error) {
	st := eo.Status
	e := reconcile.External{Exists: true, RetiredIP: eo.Spec.Retired, Generation: uint64(max(st.Generation, 0)),
		WriterIncarnation: st.WriterIncarnation, UnackedConflicts: max(len(st.Conflicts)-int(eo.Spec.ConflictAck), 0)}
	for _, o := range eo.Spec.Owners {
		e.Owners = append(e.Owners, reconcile.Owner{MachineUUID: o.MachineUUID, Incarnation: o.Incarnation})
	}
	// A field never written stays the zero ID.
	for _, f := range []struct {
		s  string
		id encoding.TextUnmarshaler
	}{{st.TxnID, &e.TxnID}, {st.WriteID, &e.WriteID}, {st.BootNonce, &e.BootNonce}} {
		if f.s == "" {
			continue
		}
		if err := f.id.UnmarshalText([]byte(f.s)); err != nil {
			return e, fmt.Errorf("record %s: %w", eo.Name, err)
		}
	}
	return e, nil
}

// rebuild writes the files of each claim that holds a block of n's record
// and is not revoked again, from the bytes state.db stored, and serves its
// socket, before the node registers with the kubelet.
func (n *Node) rebuild(ctx context.Context) error {
	var holders []state.NamedBlock
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		for _, b := range blocks {
			if b.ClaimUID == "" || !slices.Contains(held, b.State) {
				continue
			}
			_, revoked, err := tx.tx.Claim(state.Revoked, b.ClaimUID)
			if err != nil {
				return err
			}
			if !revoked {
				holders = append(holders, b)
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, b := range holders {
		done, err := n.replay(ctx, b.ClaimUID, b.Name)
		if err == nil && !done {
			err = errors.New("no longer held")
		}
		if err == nil {
			err = n.serve(b.ClaimUID)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("claim %s of block %s: %w", b.ClaimUID, b.Name, err))
		}
	}
	return errors.Join(errs...)
}

// rewatch watches again each relay of this boot that an earlier process
// authorized and that has not ended (design L286): the epoch of its block
// names the relay's PID, start time and boot, and withPIDNamespace adds
// the relay's PID namespace for the socket scan, and the relay's socket
// is served again. A relay of an earlier boot has ended. The relays of
// archived records come first, as a block's last one is of the new record.
func (n *Node) rewatch(ctx context.Context) error {
	relays, blockOf := map[ids.EpochID]proc.Identity{}, map[ids.EpochID]string{}
	var claims []string
	var ended []ids.EpochID
	archErr := n.watchArchived()
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			if b.Epoch == (ids.EpochID{}) {
				continue
			}
			e, ok, err := tx.tx.Epoch(n.Record, b.Epoch)
			if err != nil {
				return err
			}
			switch {
			case !ok || e.End != "":
			case e.BootID != n.BootID:
				ended = append(ended, b.Epoch)
			default:
				relays[b.Epoch] = proc.Identity{PID: int(e.CallerPID), StartTicks: e.CallerStart, BootID: e.BootID}
				blockOf[b.Epoch] = b.Name
				claims = append(claims, e.ClaimUID)
			}
		}
		return nil
	})
	err = errors.Join(archErr, err)
	for epoch, id := range relays {
		id, nserr := n.withPIDNamespace(id)
		err = errors.Join(err, nserr)
		n.watch(blockOf[epoch], epoch, id)
	}
	// Unprepare keeps the socket of a relay that runs, which may still
	// report; rebuild serves only the held claims'.
	for _, uid := range claims {
		err = errors.Join(err, n.serve(uid))
	}
	for _, epoch := range ended {
		err = errors.Join(err, n.relayEnded(ctx, epoch))
	}
	return err
}

// withPIDNamespace returns id with its process's PID namespace, which
// state.db does not keep. A process keeps its PID namespace for life, and
// Alive checks the one read against the start time, so it is the one the
// relay was authorized in (design L772). A relay that has ended gets none.
func (n *Node) withPIDNamespace(id proc.Identity) (proc.Identity, error) {
	ns, err := proc.PIDNamespace(id.PID)
	if errors.Is(err, fs.ErrNotExist) {
		return id, nil
	}
	if err != nil {
		return id, err
	}
	with := id
	with.PIDNamespace = ns
	if alive, err := n.Alive(with); err != nil || !alive {
		return id, err
	}
	return with, nil
}

// bootNonce returns this boot's bootNonce from state.db, made and stored
// first on the boot's first start, so that every start of one boot uses
// the same (design L393).
func bootNonce(db *bolt.DB, bootID string) (ids.Nonce, error) {
	var b state.Boot
	err := state.Update(db, func(tx *state.LocalTx) error {
		var ok bool
		var err error
		if b, ok, err = tx.Boot(bootID); err != nil || ok {
			return err
		}
		rand.Read(b.Nonce[:])
		b.FirstSeen = time.Now().UnixNano()
		return tx.AddBoot(bootID, b)
	})
	return b.Nonce, err
}
