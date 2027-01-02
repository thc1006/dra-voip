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
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The RelayEpoch of the block's earlier claim goes once the block is
// granted again; those of the new claim, of another node and of another
// block stay, also once that claim is released, and a second round lists
// nothing.
func TestCollectEpochsAfterNextGrant(t *testing.T) {
	tn := newTestNode(t)
	const earlier = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	tn.res.objs = map[string]*v1alpha1.RelayEpoch{}
	for name, s := range map[string]v1alpha1.RelayEpochSpec{
		"re-earlier":     {Node: "worker-a", Block: testBlock, ClaimUID: earlier},
		"re-new":         {Node: "worker-a", Block: testBlock, ClaimUID: testUID},
		"re-other-node":  {Node: "worker-b", Block: testBlock, ClaimUID: earlier},
		"re-other-block": {Node: "worker-a", Block: "ep-111111111111111111111111", ClaimUID: earlier},
	} {
		tn.res.objs[name] = &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: s}
	}
	if err := tn.CollectEpochs(context.Background()); err != nil || tn.res.lists != 0 || len(tn.res.objs) != 4 {
		t.Fatalf("before the grant: %v, %d lists, %d RelayEpochs, want none and 4", err, tn.res.lists, len(tn.res.objs))
	}
	tn.mustPrepare(t)
	for range 2 {
		if err := tn.CollectEpochs(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"re-new", "re-other-block", "re-other-node"}
	if got := slices.Sorted(maps.Keys(tn.res.objs)); !slices.Equal(got, want) || tn.res.lists != 1 {
		t.Errorf("after the grant: %v with %d lists, want %v with 1", got, tn.res.lists, want)
	}
	if err := tn.unprepare(t, testUID); err != nil || tn.block(t).ClaimUID != "" {
		t.Fatalf("Unprepare: %v, block held by %q", err, tn.block(t).ClaimUID)
	}
	if err := tn.CollectEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(tn.res.objs)); !slices.Equal(got, want) {
		t.Errorf("after the release: %v, want %v", got, want)
	}
}

// The journals of the block's earlier claims go once it is granted again,
// after a delete of a RelayEpoch that failed too. Those of the new claim, of
// a relay that has not ended, of another block or record and of a claim
// that state.db never granted stay.
func TestCollectJournalsAfterNextGrant(t *testing.T) {
	tn := newTestNode(t)
	const otherBlock = "ep-111111111111111111111111"
	uid := func(n string) string { return "9a8b7c6d-5e4f-4a3b-8c2d-00000000000" + n }
	ended, neverStarted, running, onOther, moved, unknown := uid("1"), uid("2"), uid("3"), uid("4"), uid("5"), uid("6")
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		var errs []error
		for id, e := range map[string]state.ClaimEntry{
			ended:        {Record: testRecord, Block: testBlock},
			neverStarted: {Record: testRecord, Block: testBlock},
			running:      {Record: testRecord, Block: testBlock},
			onOther:      {Record: testRecord, Block: otherBlock},
			moved:        {Record: "lab.10.77.0.99", Block: testBlock},
		} {
			e.Source = state.SourcePrepare
			_, err := tx.AddClaim(state.Granted, id, e)
			errs = append(errs, err)
		}
		return errors.Join(append(errs,
			tx.AddEpoch(testRecord, ids.EpochID{1}, state.Epoch{Block: testBlock, ClaimUID: ended, BootID: testUID, End: "exited", RegisteredToken: state.Unregistered}),
			tx.AddEpoch(testRecord, ids.EpochID{2}, state.Epoch{Block: testBlock, ClaimUID: running, BootID: testUID}))...)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ended, neverStarted, running, onOther, moved, unknown} {
		if _, err := files.MakeJournalDir(tn.Journal, id, os.Getuid()); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tn.Journal, ended, files.JournalName), []byte("records"), 0o600); err != nil {
		t.Fatal(err)
	}
	journals := func() (names []string) {
		dirs, err := os.ReadDir(tn.Journal)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range dirs {
			names = append(names, d.Name())
		}
		return names
	}
	if err := tn.CollectEpochs(t.Context()); err != nil || len(journals()) != 6 {
		t.Fatalf("before the grant: %v, journals %q, want all 6", err, journals())
	}
	tn.mustPrepare(t)
	tn.res.objs = map[string]*v1alpha1.RelayEpoch{"re-ended": {ObjectMeta: metav1.ObjectMeta{Name: "re-ended"},
		Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock, ClaimUID: ended}}}
	tn.res.deleteErr = errors.New("no answer")
	if err := tn.CollectEpochs(t.Context()); err == nil || len(journals()) != 7 {
		t.Errorf("with a failed delete: %v, journals %q, want an error and all 7", err, journals())
	}
	tn.res.deleteErr = nil
	if err := tn.CollectEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{running, onOther, moved, unknown, testUID}
	slices.Sort(want)
	if got := journals(); !slices.Equal(got, want) {
		t.Errorf("after the grant: journals %q, want %q", got, want)
	}
}

// A journal that could not be removed is tried again in the next round.
func TestCollectJournalsRetries(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	dir := tn.Journal
	tn.Journal = filepath.Join(t.TempDir(), "none")
	if err := tn.CollectEpochs(t.Context()); err == nil {
		t.Error("no error without the journal directory")
	}
	tn.Journal = dir
	if err := tn.CollectEpochs(t.Context()); err != nil || tn.res.lists != 2 {
		t.Errorf("the next round: %v with %d lists, want 2", err, tn.res.lists)
	}
}

// A journal that could not be set aside stays, and the next round removes it.
func TestCollectJournalsRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write in any directory")
	}
	tn, dir := grantedAgain(t)
	for _, c := range []struct {
		mode os.FileMode
		want error
	}{{0o500, os.ErrPermission}, {0o700, nil}} {
		if err := os.Chmod(tn.Journal, c.mode); err != nil {
			t.Fatal(err)
		}
		if err := tn.CollectEpochs(t.Context()); !errors.Is(err, c.want) {
			t.Errorf("mode %v: %v, want %v", c.mode, err, c.want)
		}
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) != (c.want == nil) {
			t.Errorf("mode %v: journal: %v", c.mode, err)
		}
	}
}

// An entry of an earlier claim that is not a directory is removed as a
// journal is, and what a symlink names stays.
func TestCollectJournalsNotDirectory(t *testing.T) {
	kept := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(kept, []byte("records"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func(path string) error{
		"file":                 func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"symlink to directory": func(path string) error { return os.Symlink(filepath.Dir(kept), path) },
		"dangling symlink":     func(path string) error { return os.Symlink("none", path) },
	} {
		t.Run(name, func(t *testing.T) {
			tn, dir := grantedAgain(t)
			if err := errors.Join(os.Remove(dir), plant(dir)); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := tn.CollectEpochs(t.Context()); err != nil {
					t.Error(err)
				}
			}
			if tn.res.lists != 1 {
				t.Errorf("%d lists in two rounds, want 1", tn.res.lists)
			}
			if left, err := os.ReadDir(tn.Journal); err != nil || len(left) != 1 || left[0].Name() != testUID {
				t.Errorf("left %v, %v; want %s", left, err, testUID)
			}
			if _, err := os.Stat(kept); err != nil {
				t.Error(err)
			}
		})
	}
}

// The journals are emptied without the local lock.
func TestCollectJournalsOutsideLock(t *testing.T) {
	tn, dir := grantedAgain(t)
	started, release := make(chan struct{}), make(chan struct{})
	setVar(t, &removeJournalDirs, func(string, []string) error {
		close(started)
		<-release
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- tn.CollectEpochs(t.Context()) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("CollectEpochs: %v, and no journal emptied", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := tn.Ledger.update(ctx, func(*ledgerTx) error { return nil }); err != nil {
		t.Errorf("update while the journals are emptied: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%v, want the journal set aside by then", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// A directory set aside that an earlier round did not remove goes in a
// later one, also if no block is granted, but not after a refused write or
// while writes wait. That of a claim state.db does not have stays.
func TestCollectJournalsLeftAside(t *testing.T) {
	tn := newTestNode(t)
	const earlier, unknown = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d", "9a8b7c6d-5e4f-4a3b-8c2d-000000000001"
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		_, err := tx.AddClaim(state.Granted, earlier, state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourcePrepare})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{earlier, unknown} {
		dir, err := files.MakeJournalDir(tn.Journal, uid, os.Getuid())
		if err == nil {
			err = errors.Join(os.WriteFile(filepath.Join(dir, files.JournalName), nil, 0o600), files.SetAsideJournalDir(tn.Journal, uid))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		refused bool
		frozen  time.Time
		want    error
		left    []string
	}{
		{true, time.Time{}, reconcile.ErrRetry, []string{unknown, earlier}},
		{false, time.Now().Add(time.Hour), reconcile.ErrRetry, []string{unknown, earlier}},
		{false, time.Time{}, nil, []string{unknown}},
	} {
		tn.Ledger.refused.Store(c.refused)
		tn.Ledger.frozen = c.frozen
		if err := tn.CollectEpochs(t.Context()); !errors.Is(err, c.want) {
			t.Errorf("refused %t, frozen until %v: %v, want %v", c.refused, c.frozen, err, c.want)
		}
		if left, err := files.JournalsSetAside(tn.Journal); err != nil || !slices.Equal(left, c.left) {
			t.Errorf("refused %t, frozen until %v: left %q, %v; want %q", c.refused, c.frozen, left, err, c.left)
		}
	}
}

// A directory set aside that a round could not empty stays once its block
// is quarantined, also if that is not stored or the block retired from it.
func TestCollectJournalsQuarantinedAside(t *testing.T) {
	for name, quarantine := range map[string]func(*testNode) error{
		"stored": func(tn *testNode) error { return tn.quarantine(t.Context(), testBlock, "Prepared", "ForeignSocket") },
		"not stored": func(tn *testNode) error {
			tn.Ledger.frozen = time.Now().Add(time.Hour)
			err := tn.quarantine(t.Context(), testBlock, "Prepared", "ForeignSocket")
			tn.Ledger.frozen = time.Time{}
			tn.Ledger.refused.Store(false) // as a new round does
			if !errors.Is(err, reconcile.ErrRetry) {
				return fmt.Errorf("quarantine: %v, want ErrRetry", err)
			}
			return nil
		},
		"retired": func(tn *testNode) error {
			return state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
					b.State, b.RetiredFrom = "Retired", "Quarantined"
					return nil
				})
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			tn, dir := grantedAgain(t)
			busy := errors.New("busy")
			setVar(t, &removeJournalDirs, func(string, []string) error { return busy })
			if err := tn.CollectEpochs(t.Context()); !errors.Is(err, busy) {
				t.Fatalf("first round: %v, want %v", err, busy)
			}
			removeJournalDirs = files.RemoveJournalDirs
			if err := quarantine(tn); err != nil {
				t.Fatal(err)
			}
			if err := tn.CollectEpochs(t.Context()); err != nil {
				t.Errorf("next round: %v", err)
			}
			if left, err := files.JournalsSetAside(tn.Journal); err != nil || !slices.Equal(left, []string{filepath.Base(dir)}) {
				t.Errorf("left %q, %v; want %s", left, err, filepath.Base(dir))
			}
		})
	}
}

// A round that fails to delete a RelayEpoch still removes a directory that
// an earlier round set aside.
func TestCollectJournalsFailedRound(t *testing.T) {
	tn, dir := grantedAgain(t)
	if err := files.SetAsideJournalDir(tn.Journal, filepath.Base(dir)); err != nil {
		t.Fatal(err)
	}
	tn.res.deleteErr = errors.New("no answer")
	if err := tn.CollectEpochs(t.Context()); !errors.Is(err, tn.res.deleteErr) {
		t.Errorf("CollectEpochs: %v, want %v", err, tn.res.deleteErr)
	}
	if left, err := os.ReadDir(tn.Journal); err != nil || len(left) != 1 || left[0].Name() != testUID {
		t.Errorf("left %v, %v; want %s", left, err, testUID)
	}
}

// grantedAgain returns a node whose block is granted again, and the journal
// directory of the block's earlier claim, which has a RelayEpoch.
func grantedAgain(t *testing.T) (*testNode, string) {
	t.Helper()
	tn := newTestNode(t)
	const earlier = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		_, err := tx.AddClaim(state.Granted, earlier, state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourcePrepare})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := files.MakeJournalDir(tn.Journal, earlier, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	tn.mustPrepare(t)
	tn.res.objs = map[string]*v1alpha1.RelayEpoch{"re-earlier": {ObjectMeta: metav1.ObjectMeta{Name: "re-earlier"},
		Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock, ClaimUID: earlier}}}
	return tn, dir
}

// A link to the journal of the block's relay, under the name of an earlier
// claim, goes without that journal, and stays as a directory does once the
// block was quarantined. A round after a restart leaves both so.
func TestCollectJournalsLinkToHolder(t *testing.T) {
	for _, c := range []struct {
		name, state, from string
		aside             bool // the quarantine came after the link was set aside
		stays             bool
	}{
		{name: "granted", state: "Prepared"},
		{name: "quarantined", state: "Quarantined", stays: true},
		{name: "quarantined once set aside", state: "Quarantined", aside: true, stays: true},
		{name: "retired from Quarantined", state: "Retired", from: "Quarantined", stays: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn, link := grantedAgain(t)
			holder := filepath.Join(tn.Journal, testUID)
			records := filepath.Join(holder, "records")
			if err := errors.Join(os.WriteFile(records, []byte("current"), 0o600), os.Remove(link), os.Symlink(holder, link)); err != nil {
				t.Fatal(err)
			}
			if c.aside {
				if err := files.SetAsideJournalDir(tn.Journal, filepath.Base(link)); err != nil {
					t.Fatal(err)
				}
				link = filepath.Join(tn.Journal, ".removed-"+filepath.Base(link))
			}
			if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
					b.State, b.RetiredFrom = c.state, c.from
					return nil
				})
			}); err != nil {
				t.Fatal(err)
			}
			for round := range 2 {
				tn.swept = nil // as after a restart
				if err := tn.CollectEpochs(t.Context()); err != nil {
					t.Errorf("round %d: %v", round+1, err)
				}
				if to, err := os.Readlink(link); c.stays && to != holder || !c.stays && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("round %d: link to %q, %v; want it there %t", round+1, to, err, c.stays)
				}
				if b, err := os.ReadFile(records); err != nil || string(b) != "current" {
					t.Errorf("round %d: the relay's records are %q, %v", round+1, b, err)
				}
			}
		})
	}
}

// The journals of a block's earlier claims stay once it is quarantined, here
// while their RelayEpoch is deleted, and after a restart once it is Retired.
func TestCollectJournalsQuarantined(t *testing.T) {
	tn, dir := grantedAgain(t)
	tn.res.onDelete = func() { tn.setBlock(t, "Quarantined", false) }
	if err := tn.CollectEpochs(t.Context()); err != nil || len(tn.res.objs) != 0 {
		t.Errorf("Quarantined: %v, %d RelayEpochs, want none", err, len(tn.res.objs))
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("Quarantined: %v, want the journal kept", err)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.RetiredFrom = "Retired", "Quarantined"
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.swept = nil
	if err := tn.CollectEpochs(t.Context()); err != nil {
		t.Errorf("Retired: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("Retired: %v, want the journal kept", err)
	}
}

// The journals stay while a quarantine of the block is not stored, also once
// commits work again.
func TestCollectJournalsUnstoredQuarantine(t *testing.T) {
	tn, dir := grantedAgain(t)
	tn.Ledger.frozen = time.Now().Add(time.Hour)
	if err := tn.quarantine(t.Context(), testBlock, "Prepared", "ForeignSocket"); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("quarantine: %v, want ErrRetry", err)
	}
	tn.Ledger.frozen = time.Time{}
	tn.Ledger.refused.Store(false) // as a new round does
	if err := tn.CollectEpochs(t.Context()); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("%v, want the journal kept", err)
	}
}

// The journals stay while commits fail, as that of an isolation did, and
// once the isolation is stored.
func TestCollectJournalsFailedIsolation(t *testing.T) {
	tn, dir := grantedAgain(t)
	blocks, err := allBlocks(&tn.api.eo)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		frozen time.Time
		want   error
	}{{time.Now().Add(time.Hour), reconcile.ErrRetry}, {time.Time{}, nil}} {
		tn.Ledger.frozen = c.frozen
		if err := tn.isolate(t.Context(), &tn.api.eo, blocks, 10); !errors.Is(err, c.want) {
			t.Fatalf("isolate: %v, want %v", err, c.want)
		}
		tn.Ledger.refused.Store(false) // as a new round does
		if err := tn.CollectEpochs(t.Context()); !errors.Is(err, c.want) {
			t.Errorf("CollectEpochs: %v, want %v", err, c.want)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("isolate returned %v: %v, want the journal kept", c.want, err)
		}
	}
}

// The journals stay when an isolation is refused while the RelayEpochs are
// deleted, also once commits work again. A round without one removes them.
func TestCollectJournalsRefusedLater(t *testing.T) {
	tn, dir := grantedAgain(t)
	blocks, err := allBlocks(&tn.api.eo)
	if err != nil {
		t.Fatal(err)
	}
	tn.res.onDelete = func() {
		tn.Ledger.frozen = time.Now().Add(time.Hour)
		if err := tn.isolate(t.Context(), &tn.api.eo, blocks, 10); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("isolate: %v, want ErrRetry", err)
		}
		tn.Ledger.frozen = time.Time{}
	}
	if err := tn.CollectEpochs(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("CollectEpochs: %v, want ErrRetry", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("%v, want the journal kept", err)
	}
	if err := errors.Join(tn.reconcileRound(t.Context()), tn.CollectEpochs(t.Context())); err != nil {
		t.Errorf("next round: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("next round: %v, want no journal", err)
	}
}

// A round whose isolation was refused deletes nothing, also once commits
// work again, nor does one that then cannot read the record. The next one
// does, here with nothing left to isolate for.
func TestCollectEpochsAfterRefusedWrite(t *testing.T) {
	tn, dir := grantedAgain(t)
	good := tn.api.eo.Status
	stale := good
	stale.WriteID = ids.WriteID{7: 99}.String()
	tn.api.put(stale)
	tn.Ledger.frozen = time.Now().Add(time.Hour)
	if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("reconcileRound: %v, want ErrRetry", err)
	}
	tn.Ledger.frozen = time.Time{}
	for _, round := range []string{"refused", "record not read"} {
		if err := tn.CollectEpochs(t.Context()); err != nil || len(tn.res.objs) != 1 {
			t.Errorf("%s: %v, %d RelayEpochs, want 1", round, err, len(tn.res.objs))
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s: %v, want the journal kept", round, err)
		}
		tn.api.getErrs = 1
		if err := tn.reconcileRound(t.Context()); err == nil {
			t.Fatal("reconcileRound read the record")
		}
	}
	tn.api.put(good)
	if err := errors.Join(tn.reconcileRound(t.Context()), tn.CollectEpochs(t.Context())); err != nil || len(tn.res.objs) != 0 {
		t.Errorf("next round: %v, %d RelayEpochs, want none", err, len(tn.res.objs))
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("next round: %v, want no journal", err)
	}
}

// A round whose isolation or transfer failed inside its transaction deletes
// nothing either.
func TestCollectEpochsAfterFailedIsolation(t *testing.T) {
	for _, row := range []int{7, 10} {
		tn, dir := grantedAgain(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			if row == 7 {
				// A claim UID that state.db does not take.
				tn.api.eo.Spec.Owners[0].RetiredClaimUIDs = []string{""}
				return nil
			}
			// The epoch of an earlier boot's start is stored already.
			in := state.IntentBody{Block: testBlock, ToState: "Starting", ClaimUID: testUID, Epoch: ids.EpochID{3}, CallerBootID: otherUID}
			return errors.Join(tx.AddEpoch(testRecord, in.Epoch, state.Epoch{Block: testBlock, ClaimUID: testUID, BootID: otherUID}),
				tx.WriteIntent(testRecord, ids.TxnID{3}, state.Intent{Kind: state.IntentAuthorize, State: state.IntentWritten, Body: in}))
		})
		if err != nil {
			t.Fatal(err)
		}
		if row == 7 {
			tn.transferHere()
		} else {
			st := tn.record().Status
			st.WriteID = ids.WriteID{7: 99}.String()
			tn.api.put(st)
		}
		if err := tn.reconcileRound(t.Context()); err == nil || tn.block(t).State != "Prepared" {
			t.Fatalf("row %d: %v, block %s; want the isolation failed", row, err, tn.block(t).State)
		}
		if err := tn.CollectEpochs(t.Context()); err != nil || len(tn.res.objs) != 1 {
			t.Errorf("row %d: %v, %d RelayEpochs, want 1", row, err, len(tn.res.objs))
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("row %d: %v, want the journal kept", row, err)
		}
	}
}

// refusedRead has a write refused after the next read of tn's record.
type refusedRead struct {
	*fakeAPI
	tn *testNode
}

func (r refusedRead) Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, time.Time, error) {
	r.tn.Reconcile.External = r.fakeAPI
	defer r.tn.Ledger.refused.Store(true)
	return r.fakeAPI.Get(ctx, name)
}

// A round keeps the note of a write refused since it read the record, as an
// isolation for a newer version of it may be.
func TestReconcileRoundKeepsLaterRefusal(t *testing.T) {
	tn := newTestNode(t)
	tn.Reconcile.External = refusedRead{&tn.api, tn}
	if err := tn.reconcileRound(t.Context()); err != nil || !tn.Ledger.refused.Load() {
		t.Errorf("%v, noted as refused: %t; want true", err, tn.Ledger.refused.Load())
	}
}

// The journals of a block's current and earlier claims stay when its
// quarantine or isolation is refused and then its RelayEpochs or its entry
// in state.db cannot be read, also once they can be again.
func TestCollectJournalsUnreadAfterRefusal(t *testing.T) {
	for write, refuse := range map[string]func(tn *testNode) error{
		"quarantine": func(tn *testNode) error { return tn.quarantine(t.Context(), testBlock, "Prepared", "ForeignSocket") },
		"isolation": func(tn *testNode) error {
			stale := tn.api.eo.Status
			stale.WriteID = ids.WriteID{7: 99}.String()
			tn.api.put(stale)
			return tn.reconcileRound(t.Context())
		},
	} {
		for read, fail := range map[string]func(tn *testNode, err error){
			"RelayEpochs": func(tn *testNode, err error) { tn.res.listErr = err },
			"block":       func(tn *testNode, _ error) { tn.spoil(t, "blocks", []byte(testBlock)) }, // the second time mends it
		} {
			t.Run(write+", "+read, func(t *testing.T) {
				tn, earlier := grantedAgain(t)
				current, err := files.MakeJournalDir(tn.Journal, testUID, os.Getuid())
				if err != nil {
					t.Fatal(err)
				}
				tn.Ledger.frozen = time.Now().Add(time.Hour)
				if err := refuse(tn); !errors.Is(err, reconcile.ErrRetry) {
					t.Fatalf("%v, want ErrRetry", err)
				}
				tn.Ledger.frozen = time.Time{}
				fail(tn, errors.New("no answer"))
				if err := errors.Join(tn.reconcileRound(t.Context()), tn.CollectEpochs(t.Context())); err == nil {
					t.Error("no error from a round with a failed read")
				}
				fail(tn, nil)
				_ = errors.Join(tn.reconcileRound(t.Context()), tn.CollectEpochs(t.Context()))
				for _, dir := range []string{earlier, current} {
					if _, err := os.Stat(dir); err != nil {
						t.Errorf("%v, want the journal kept", err)
					}
				}
			})
		}
	}
}

// The list and each delete of a RelayEpoch last TAPI, not longer, while the
// API server does not answer them.
func TestCollectEpochsUnanswered(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.mustPrepare(t)
	earlier := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-earlier"}, Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock}}
	for name, answers := range map[string]map[string]runtime.Object{
		"list":   nil,
		"delete": {"GET": &v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{earlier}}},
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			if tn.RelayEpochs, err = kube.NewRelayEpochs(unanswered(t, answers)); err != nil {
				t.Fatal(err)
			}
			lastsTAPI(t, func(ctx context.Context) { _ = tn.CollectEpochs(ctx) })
		})
	}
}
