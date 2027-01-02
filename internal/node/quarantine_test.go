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
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	bolt "go.etcd.io/bbolt"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// fakeBlockQuarantines keeps BlockQuarantines by name. Create fails with
// err while it is set; onCreate runs first and may put an object under
// the name.
type fakeBlockQuarantines struct {
	objs     map[string]*v1alpha1.BlockQuarantine
	onCreate func(*v1alpha1.BlockQuarantine)
	err      error
	fails    int // Create fails this many times first

	// mu guards objs against a running node's round and claim watch.
	mu sync.Mutex
}

func (f *fakeBlockQuarantines) Create(_ context.Context, bq *v1alpha1.BlockQuarantine) (*v1alpha1.BlockQuarantine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if f.fails > 0 {
		f.fails--
		return nil, errors.New("forbidden")
	}
	if f.objs == nil {
		f.objs = map[string]*v1alpha1.BlockQuarantine{}
	}
	if f.onCreate != nil {
		f.onCreate(bq)
	}
	if f.objs[bq.Name] != nil {
		return nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: "dra.voip", Resource: "blockquarantines"}, bq.Name)
	}
	f.objs[bq.Name] = bq.DeepCopy()
	return bq, nil
}

func (f *fakeBlockQuarantines) Get(_ context.Context, name string) (*v1alpha1.BlockQuarantine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if bq := f.objs[name]; bq != nil {
		return bq.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "blockquarantines"}, name)
}

// quarantineLate moves testBlock from Cleaning to Quarantined past the
// Cleaning deadline.
func (tn *testNode) quarantineLate(t *testing.T) {
	t.Helper()
	tn.unprepared(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", 9)}
	tn.Boottime = func() int64 { return 42 + int64(CleaningDeadline) + 1 }
	if err := tn.Clean(context.Background()); err != nil || tn.block(t).State != "Quarantined" {
		t.Fatalf("Clean: %v, block %s", err, tn.block(t).State)
	}
}

// event returns the quarantine event of bq as state.db keeps it.
func (tn *testNode) event(t *testing.T, bq *v1alpha1.BlockQuarantine) state.Event {
	t.Helper()
	id, err := ids.ParseEventID(bq.Spec.EventID)
	if err != nil {
		t.Fatal(err)
	}
	var e state.Event
	err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
		e, _, err = tx.Event(testRecord, id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// A move to Quarantined creates one BlockQuarantine after the local
// commit, and state.db records its name with the event.
func TestBlockQuarantineEveryEntry(t *testing.T) {
	tn := newTestNode(t)
	tn.bqs.onCreate = func(*v1alpha1.BlockQuarantine) {
		if s := tn.block(t).State; s != "Quarantined" {
			t.Errorf("BlockQuarantine created with the block %s", s)
		}
	}
	tn.quarantineLate(t)
	if err := tn.Clean(context.Background()); err != nil || len(tn.bqs.objs) != 1 {
		t.Fatalf("Clean again: %v, %d BlockQuarantines, want 1", err, len(tn.bqs.objs))
	}
	for name, bq := range tn.bqs.objs {
		s := bq.Spec
		if s.Node != "worker-a" || s.Block != testBlock || s.Reason != "CleaningDeadline" || s.BlockState != "Cleaning" || len(s.Epochs) != 0 {
			t.Errorf("spec %+v, want worker-a's %s from Cleaning for CleaningDeadline", s, testBlock)
		}
		if _, err := time.Parse(time.RFC3339Nano, s.ObservedAt); err != nil {
			t.Errorf("observedAt: %v", err)
		}
		if want := v1alpha1.BlockQuarantineName("worker-a", testBlock, s.EventID, false); name != want {
			t.Errorf("name %s, want %s", name, want)
		}
		if e := tn.event(t, bq); e.Block != testBlock || e.BlockQuarantine != name || !e.Synced {
			t.Errorf("event %+v, want %s synced", e, name)
		}
	}
}

// A name taken for the same event is reused; for another event the long
// name is used.
func TestBlockQuarantineNameCollision(t *testing.T) {
	for _, c := range []struct {
		name  string
		event string // of the object there already
		long  bool
	}{{"same event", "", false}, {"other event", "0123456789abcdef0123456789abcdef", true}} {
		tn := newTestNode(t)
		tn.bqs.onCreate = func(bq *v1alpha1.BlockQuarantine) {
			if len(tn.bqs.objs) == 0 {
				there := bq.DeepCopy()
				if c.event != "" {
					there.Spec.EventID = c.event
				}
				tn.bqs.objs[bq.Name] = there
			}
		}
		tn.quarantineLate(t)
		for _, bq := range tn.bqs.objs {
			if bq.Spec.EventID == c.event {
				continue
			}
			want := v1alpha1.BlockQuarantineName("worker-a", testBlock, bq.Spec.EventID, c.long)
			if got := tn.event(t, bq).BlockQuarantine; got != want {
				t.Errorf("%s: recorded %q, want %s", c.name, got, want)
			}
		}
	}
}

// A BlockQuarantine whose Create failed is created by a later sync, as of
// the move to Quarantined; an event once synced is not tried again.
func TestBlockQuarantineAfterFailedCreate(t *testing.T) {
	tn := newTestNode(t)
	relay := sleeper(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	epoch := tn.started(t, &alive)
	refused := errors.New("refused")
	tn.bqs.err = refused
	before := time.Now()
	if err := tn.quarantine(t.Context(), testBlock, "Starting", "ForeignSocket"); !errors.Is(err, refused) || tn.block(t).State != "Quarantined" {
		t.Fatalf("quarantine = %v, block %s; want %v and Quarantined", err, tn.block(t).State, refused)
	}
	moved := time.Now()
	if err := tn.SyncBlockQuarantines(t.Context()); !errors.Is(err, refused) {
		t.Errorf("sync while Create fails = %v, want %v", err, refused)
	}
	tn.bqs.err = nil
	if err := tn.SyncBlockQuarantines(t.Context()); err != nil || len(tn.bqs.objs) != 1 {
		t.Fatalf("sync = %v, %d BlockQuarantines; want 1", err, len(tn.bqs.objs))
	}
	for name, bq := range tn.bqs.objs {
		s := bq.Spec
		if s.Reason != "ForeignSocket" || s.BlockState != "Starting" || !slices.Equal(s.Epochs, []string{epoch.String()}) {
			t.Errorf("spec %+v, want from Starting with epoch %v for ForeignSocket", s, epoch)
		}
		if at, err := time.Parse(time.RFC3339Nano, s.ObservedAt); err != nil || at.Before(before) || at.After(moved) {
			t.Errorf("observedAt %s, want between %v and %v", s.ObservedAt, before, moved)
		}
		if e := tn.event(t, bq); e.BlockQuarantine != name || !e.Synced {
			t.Errorf("event %+v, want %s synced", e, name)
		}
	}
	tn.bqs.err = refused
	if err := tn.SyncBlockQuarantines(t.Context()); err != nil {
		t.Errorf("sync after the event is synced = %v, want no Create", err)
	}
}

// An event stored before the spec's fields, as origin/main wrote it after
// a failed Create, gets no BlockQuarantine and is reported once; a later
// event of the record gets its own.
func TestBlockQuarantineOldEvent(t *testing.T) {
	tn := newTestNode(t)
	old := ids.EventID{1}
	if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.AddEvent(testRecord, old, state.Event{Block: testBlock})
	}); err != nil {
		t.Fatal(err)
	}
	tn.quarantineLate(t)
	for range 2 {
		if err := tn.SyncBlockQuarantines(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(tn.bqs.objs) != 1 {
		t.Errorf("%d BlockQuarantines, want the later event's alone", len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if bq.Spec.Reason != "CleaningDeadline" {
			t.Errorf("BlockQuarantine for %q, want CleaningDeadline", bq.Spec.Reason)
		}
	}
	if e := tn.event(t, &v1alpha1.BlockQuarantine{Spec: v1alpha1.BlockQuarantineSpec{EventID: old.String()}}); e.Synced {
		t.Error("the old event is synced")
	}
	if c := strings.Count(tn.log.String(), `"kind":"blockquarantine-unknown"`); c != 1 {
		t.Errorf("old event reported %d times, want once", c)
	}
}

// A recorded BlockQuarantine that went away is created again under its
// name and spec while its block is Quarantined, also under the long name.
// An object with another spec under that name stays and is reported, and
// a retired block's is not created again.
func TestBlockQuarantineLost(t *testing.T) {
	const other = "0123456789abcdef0123456789abcdef"
	logged := captureLog(t)
	for _, c := range []struct {
		name    string
		long    bool   // the short name is another event's
		there   string // the reason of an object under the recorded name
		retired bool
		want    bool // the object is created again
	}{
		{"short name", false, "", false, true},
		{"long name", true, "", false, true},
		{"other spec there", false, "WitnessDialog", false, false},
		{"retired block", false, "", true, false},
	} {
		tn := newTestNode(t)
		if c.long {
			tn.bqs.onCreate = func(bq *v1alpha1.BlockQuarantine) {
				if len(tn.bqs.objs) == 0 {
					there := bq.DeepCopy()
					there.Spec.EventID = other
					tn.bqs.objs[bq.Name] = there
				}
			}
		}
		tn.quarantineLate(t)
		tn.bqs.onCreate = nil
		var created *v1alpha1.BlockQuarantine
		for _, bq := range tn.bqs.objs {
			if bq.Spec.EventID != other {
				created = bq
			}
		}
		name := created.Name
		if want := v1alpha1.BlockQuarantineName("worker-a", testBlock, created.Spec.EventID, c.long); name != want {
			t.Fatalf("%s: created %s, want %s", c.name, name, want)
		}
		delete(tn.bqs.objs, name)
		if c.there != "" {
			there := created.DeepCopy()
			there.Spec.Reason = c.there
			tn.bqs.objs[name] = there
		}
		if c.retired {
			err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
					b.State, b.RetiredFrom = "Retired", "Quarantined"
					return nil
				})
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		logged.Reset()
		if err := tn.SyncBlockQuarantines(t.Context()); err != nil {
			t.Fatalf("%s: sync: %v", c.name, err)
		}
		got := tn.bqs.objs[name]
		if reported := strings.Contains(logged.String(), "holds another spec"); reported != (c.there != "") {
			t.Errorf("%s: reported another spec %v, want %v", c.name, reported, c.there != "")
		}
		switch {
		case c.want && !reflect.DeepEqual(got, created):
			t.Errorf("%s: %s is %+v, want spec %+v", c.name, name, got, created.Spec)
		case c.there != "" && (got == nil || got.Spec.Reason != c.there):
			t.Errorf("%s: %s is %+v, want the object for %s", c.name, name, got, c.there)
		case !c.want && c.there == "" && got != nil:
			t.Errorf("%s: %s created again", c.name, name)
		}
	}
}

// A BlockQuarantine names the calls that the relay's journal leaves open,
// at most 256 of them, also when it is created again and when the journal was
// set aside. An object with other open calls holds no other spec.
func TestBlockQuarantineOpenCalls(t *testing.T) {
	logged := captureLog(t)
	for _, c := range []struct{ calls, want int }{{0, 0}, {3, 3}, {257, 256}} {
		tn := newTestNode(t)
		alive := true
		tn.serving(t, &alive)
		dir := filepath.Join(tn.Journal, testUID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		j, err := journal.Create(filepath.Join(dir, files.JournalName), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = j.Close() }()
		if err := j.Reserve(c.calls); err != nil {
			t.Fatal(err)
		}
		var want []string
		for i := range c.calls {
			call := fmt.Sprintf("call-%d", i)
			if err := j.Append(journal.Record{Kind: journal.Request, Result: "offer", CallID: call}); err != nil {
				t.Fatal(err)
			}
			if i < c.want {
				want = append(want, call)
			}
		}
		alive = false
		if err := tn.WatchEpochs(t.Context()); err != nil || len(tn.bqs.objs) != 1 {
			t.Fatalf("%d calls: %v, %d BlockQuarantines, want 1", c.calls, err, len(tn.bqs.objs))
		}
		name := slices.Collect(maps.Keys(tn.bqs.objs))[0]
		check := func(when string, want []string) {
			t.Helper()
			if bq := tn.bqs.objs[name]; bq == nil || !slices.Equal(bq.Spec.OpenCallIDs, want) {
				t.Errorf("%d calls, %s: %+v, want open calls %q", c.calls, when, bq, want)
			}
		}
		check("created", want)
		tn.bqs.objs[name].Spec.OpenCallIDs = []string{"other"}
		logged.Reset()
		if err := tn.SyncBlockQuarantines(t.Context()); err != nil || strings.Contains(logged.String(), "holds another spec") {
			t.Errorf("%d calls: %v, log %s; want no other spec", c.calls, err, logged)
		}
		check("other calls", []string{"other"})
		delete(tn.bqs.objs, name)
		if err := tn.SyncBlockQuarantines(t.Context()); err != nil {
			t.Error(err)
		}
		check("created again", want)
		delete(tn.bqs.objs, name)
		if err := errors.Join(files.SetAsideJournalDir(tn.Journal, testUID), tn.SyncBlockQuarantines(t.Context())); err != nil {
			t.Error(err)
		}
		check("journal set aside", want)
	}
}

// sleeper starts a child process with extra as its fds from 3 on. It
// stands in for a relay or its RTPengine.
func sleeper(t *testing.T, extra ...*os.File) *exec.Cmd {
	t.Helper()
	// Longer than two waits of publishWait.
	cmd := exec.Command("sleep", "180")
	cmd.ExtraFiles = extra
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// waitKilled waits for a relay that must have been killed. The SIGTERM
// ends one that was not, which then shows no SIGKILL.
func waitKilled(relay *exec.Cmd) error {
	_ = relay.Process.Signal(syscall.SIGTERM)
	return relay.Wait()
}

// startedRelay returns a node with a relay on testBlock, which is Starting.
func startedRelay(t *testing.T) (*testNode, *exec.Cmd) {
	t.Helper()
	tn := newTestNode(t)
	relay := sleeper(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	tn.started(t, &alive)
	return tn, relay
}

// A move to Quarantined kills the block's relay through a pidfd.
func TestQuarantineKillsRelay(t *testing.T) {
	tn, relay := startedRelay(t)
	if err := tn.quarantine(context.Background(), testBlock, "Starting", "ForeignSocket"); err != nil {
		t.Fatal(err)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}

// A round kills the relay of a Quarantined block that an earlier process
// did not get to kill.
func TestRoundKillsRelayOfQuarantined(t *testing.T) {
	tn, relay := startedRelay(t)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.State = "Quarantined"; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.relays = nil // as in a new process
	if err := errors.Join(tn.rewatch(t.Context()), tn.WatchEpochs(t.Context())); err != nil {
		t.Errorf("start: %v", err)
	}
	checkKilled(t, relay)
}

// A quarantine kills the relay whatever its commit returns, unless the
// block is in another state by then.
func TestQuarantineKillsWhateverCommit(t *testing.T) {
	for _, c := range []struct {
		state string // of the block
		want  syscall.Signal
	}{
		{"Starting", syscall.SIGKILL},
		{"Quarantined", syscall.SIGKILL},
		{"Serving", syscall.SIGTERM},
	} {
		tn, relay := startedRelay(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.State = c.state; return nil })
		})
		if err != nil {
			t.Fatal(err)
		}
		tn.Ledger.frozen = time.Now().Add(time.Hour)
		if err := tn.quarantine(t.Context(), testBlock, "Starting", "ForeignSocket"); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("block %s: %v, want ErrRetry", c.state, err)
		}
		err = waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != c.want {
			t.Errorf("block %s: relay ended with %v, want %v", c.state, err, c.want)
		}
	}
}

// When a quarantine is not stored, the end of the relay it kills stores it
// for the first reason, whatever the drain report says.
func TestRelayEndStoresQuarantine(t *testing.T) {
	for _, c := range []struct {
		state  string
		report bool
		reason string
		end    string
	}{
		{"Starting", false, "ForeignSocket", "RelayEnded"},
		{"Serving", false, "ForeignSocket", "UnplannedEnd"},
		{"Draining", false, "ForcedStop", "ForcedStop"},
		{"Draining", true, "ForeignSocket", "PlannedEnd"},
		{"Draining", true, "ForcedStop", "ForcedStop"},
	} {
		t.Run(fmt.Sprintf("%s report=%t %s", c.state, c.report, c.reason), func(t *testing.T) {
			tn := newTestNode(t)
			relay := sleeper(t)
			pid := relay.Process.Pid
			tn.Caller = func(int, int, string) (proc.Identity, error) {
				return proc.Identity{PID: pid, StartTicks: 7, BootID: testUID}, nil
			}
			alive := true
			epoch := tn.started(t, &alive)
			tn.setProto(t, epoch, 2)
			if c.state != "Starting" && tn.confirm(pid, epoch).Result != authority.OK {
				t.Fatal("confirm refused")
			}
			if c.report && tn.reportDrainComplete(pid, epoch, tn.sealed(t, testUID, epoch)).Result != authority.OK {
				t.Fatal("drain report refused")
			}
			if c.state == "Draining" && !c.report && tn.reportDraining(pid, epoch).Result != authority.OK {
				t.Fatal("ReportDraining refused")
			}
			tn.Ledger.frozen = time.Now().Add(time.Hour)
			for _, reason := range []string{c.reason, "SharedClaim"} {
				if err := tn.quarantine(t.Context(), testBlock, c.state, reason); !errors.Is(err, reconcile.ErrRetry) {
					t.Fatalf("quarantine for %s: %v, want ErrRetry", reason, err)
				}
			}
			checkKilled(t, relay)
			alive = false
			if err := tn.WatchEpochs(t.Context()); !errors.Is(err, reconcile.ErrRetry) || tn.block(t).State != c.state {
				t.Errorf("end while commits fail: %v, block %s; want ErrRetry, %s", err, tn.block(t).State, c.state)
			}
			tn.Ledger.frozen = time.Time{}
			if err := tn.WatchEpochs(t.Context()); err != nil {
				t.Fatal(err)
			}
			if b, end := tn.block(t), tn.ended(t, epoch); b.State != "Quarantined" || end != c.end || len(tn.bqs.objs) != 1 || len(tn.unstored) != 0 {
				t.Errorf("block %s, end %q, %d BlockQuarantines, %d reasons kept; want Quarantined, %s, 1 and 0",
					b.State, end, len(tn.bqs.objs), len(tn.unstored), c.end)
			}
			for _, bq := range tn.bqs.objs {
				if s := bq.Spec; s.Reason != c.reason || s.BlockState != c.state {
					t.Errorf("BlockQuarantine for %s from %s, want %s from %s", s.Reason, s.BlockState, c.reason, c.state)
				}
			}
		})
	}
}

// A block Quarantined before keeps its reason and its epoch's end when a
// forced stop is not stored, or is of another epoch.
func TestRelayEndKeepsStoredQuarantine(t *testing.T) {
	tn, relay := startedRelay(t)
	if err := tn.quarantine(t.Context(), testBlock, "Starting", "WitnessMismatch"); err != nil {
		t.Fatal(err)
	}
	epoch := tn.block(t).Epoch
	err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error {
		return tx.tx.AddEvent(testRecord, ids.EventID{1}, state.Event{Block: testBlock, Reason: "ForcedStop", BlockState: "Serving", Epoch: ids.EpochID{9}, ObservedAt: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.Ledger.frozen = time.Now().Add(time.Hour)
	if err := tn.quarantine(t.Context(), testBlock, "Starting", "ForcedStop"); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("second quarantine: %v, want ErrRetry", err)
	}
	tn.Ledger.frozen = time.Time{}
	checkKilled(t, relay)
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) != "RelayEnded" || tn.reason(t) != "WitnessMismatch" {
		t.Errorf("%v, end %q, reason %s; want RelayEnded, WitnessMismatch", err, tn.ended(t, epoch), tn.reason(t))
	}
}

// A quarantine stored after one that was not, while the relay has not
// ended, is for the first reason.
func TestLaterQuarantineKeepsFirstReason(t *testing.T) {
	for _, first := range []string{"ForcedStop", "DrainReportConflict"} {
		tn, relay, epoch, report := drainReported(t)
		tn.Ledger.frozen = time.Now().Add(time.Hour)
		if first == "ForcedStop" {
			if err := tn.quarantine(t.Context(), testBlock, "Draining", first); !errors.Is(err, reconcile.ErrRetry) {
				t.Fatalf("%s: %v, want ErrRetry", first, err)
			}
		} else {
			report.Seq++
			if r := tn.reportDrainComplete(relay.Process.Pid, epoch, report); r.Result != authority.Unavailable {
				t.Fatalf("%s: second report: %+v, want %s", first, r, authority.Unavailable)
			}
		}
		checkKilled(t, relay)
		tn.Ledger.frozen = time.Time{}
		if err := tn.quarantine(t.Context(), testBlock, "Draining", "SharedClaim"); err != nil {
			t.Fatal(err)
		}
		tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
		if err := tn.WatchEpochs(t.Context()); err != nil || tn.reason(t) != first || tn.ended(t, epoch) != first {
			t.Errorf("%v, reason %s, end %s; want both %s", err, tn.reason(t), tn.ended(t, epoch), first)
		}
		if len(tn.bqs.objs) != 1 {
			t.Errorf("%s: %d BlockQuarantines, want 1", first, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if bq.Spec.Reason != first {
				t.Errorf("BlockQuarantine for %s, want %s", bq.Spec.Reason, first)
			}
		}
	}
}

// A relay's end recorded again, after its block went on to Cleaning, stores
// the quarantine that was not stored.
func TestRelayEndAgainStoresQuarantine(t *testing.T) {
	tn, _ := startedRelay(t)
	epoch := tn.block(t).Epoch
	if err := tn.relayEnded(t.Context(), epoch); err != nil || tn.block(t).State != "Cleaning" {
		t.Fatalf("end: %v, block %s; want Cleaning", err, tn.block(t).State)
	}
	tn.unstored = map[string]string{testBlock: "ForeignSocket"}
	if err := tn.relayEnded(t.Context(), epoch); err != nil || tn.block(t).State != "Quarantined" || tn.reason(t) != "ForeignSocket" {
		t.Errorf("end again: %v, block %s for %s; want Quarantined for ForeignSocket", err, tn.block(t).State, tn.reason(t))
	}
}

// The end of an earlier epoch's relay leaves the reason kept for the block.
func TestOldRelayEndLeavesReason(t *testing.T) {
	tn, _ := startedRelay(t)
	epoch := tn.block(t).Epoch
	if err := tn.relayEnded(t.Context(), epoch); err != nil {
		t.Fatal(err)
	}
	err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error {
		return tn.Node.addEpoch(tx, reconcile.Body{Block: testBlock, ClaimUID: otherUID, Epoch: ids.EpochID{9}, CallerBootID: testUID})
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.unstored = map[string]string{testBlock: "ForeignSocket"}
	if err := tn.relayEnded(t.Context(), epoch); err != nil || tn.unstored[testBlock] != "ForeignSocket" {
		t.Errorf("old end: %v, reason kept %q; want ForeignSocket", err, tn.unstored[testBlock])
	}
}

// noted returns the quarantines noted for the next start.
func (tn *testNode) noted(t *testing.T) map[string]string {
	t.Helper()
	reasons, err := state.Unstored(runFile(tn.Ledger.Mirror, state.UnstoredPath), tn.BootID)
	if err != nil {
		t.Fatal(err)
	}
	return reasons
}

// A second drain report that was not stored before a restart still makes
// the relay's end a conflict, which also drops it from the note. So does an
// isolation before the restart.
func TestDrainConflictNotedAcrossRestart(t *testing.T) {
	for _, isolation := range []bool{false, true} {
		t.Run(fmt.Sprintf("isolation=%t", isolation), func(t *testing.T) { conflictAcrossRestart(t, isolation) })
	}
}

// conflictAcrossRestart is a case of TestDrainConflictNotedAcrossRestart.
func conflictAcrossRestart(t *testing.T, isolation bool) {
	tn, relay, epoch, report := drainReported(t)
	tn.Ledger.Mirror = t.TempDir()
	tn.Ledger.frozen = time.Now().Add(time.Hour)
	report.Seq++
	if r := tn.reportDrainComplete(relay.Process.Pid, epoch, report); r.Result != authority.Unavailable {
		t.Fatalf("second report: %+v, want %s", r, authority.Unavailable)
	}
	checkKilled(t, relay)
	tn.Ledger.frozen = time.Time{}
	if isolation {
		blocks, err := allBlocks(&tn.api.eo)
		if err == nil {
			err = tn.isolate(t.Context(), &tn.api.eo, blocks, 10)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	tn.unstored, tn.conflicts = tn.noted(t), nil
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.block(t).State != "Quarantined" || tn.ended(t, epoch) != "DrainReportConflict" {
		t.Errorf("%v, block %s, end %s; want Quarantined, DrainReportConflict", err, tn.block(t).State, tn.ended(t, epoch))
	}
	if left := tn.noted(t); len(left) != 0 {
		t.Errorf("note after the end: %v, want none", left)
	}
}

// A quarantine that was not stored is stored later, once, for its first
// reason, whatever state without a relay the block is in. The reason is no
// longer kept or noted then, and the block can retire.
func TestRetryQuarantines(t *testing.T) {
	for _, st := range []string{"Available", "Prepared", "Cleaning", "Cooling"} {
		tn := newTestNode(t)
		tn.Ledger.Mirror = t.TempDir()
		tn.setBlock(t, st, false)
		tn.Ledger.frozen = time.Now().Add(time.Hour)
		for _, reason := range []string{"ForeignSocket", "SharedClaim"} {
			if err := tn.quarantine(t.Context(), testBlock, st, reason); !errors.Is(err, reconcile.ErrRetry) {
				t.Fatalf("%s: quarantine for %s: %v, want ErrRetry", st, reason, err)
			}
		}
		if err := tn.RetryQuarantines(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("%s: retry while commits fail: %v, want ErrRetry", st, err)
		}
		tn.Ledger.frozen = time.Time{}
		for range 2 {
			if err := tn.RetryQuarantines(t.Context()); err != nil || len(tn.unstored) != 0 || len(tn.noted(t)) != 0 {
				t.Errorf("%s: %v, reasons kept %v, noted %v; want none", st, err, tn.unstored, tn.noted(t))
			}
		}
		if got := tn.block(t).State; got != "Quarantined" || len(tn.bqs.objs) != 1 {
			t.Errorf("%s: block %s, %d BlockQuarantines; want Quarantined, 1", st, got, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != "ForeignSocket" || s.BlockState != st {
				t.Errorf("BlockQuarantine for %s from %s, want ForeignSocket from %s", s.Reason, s.BlockState, st)
			}
		}
		if err := tn.Node.retire(t.Context(), testBlock, "Quarantined", false); err != nil || tn.block(t).State != "Retired" {
			t.Errorf("%s: retire: %v, block %s; want Retired", st, err, tn.block(t).State)
		}
		if err := tn.RetryQuarantines(t.Context()); err != nil || tn.block(t).State != "Retired" {
			t.Errorf("%s: retry once retired: %v, block %s; want Retired", st, err, tn.block(t).State)
		}
	}
}

// A reason still kept after a restart for a block that is Quarantined or
// Retired already is forgotten, and a later transfer quarantines the block
// for TransferInit only.
func TestRetryQuarantinesStoredBefore(t *testing.T) {
	for _, st := range []string{"Quarantined", "Retired"} {
		tn := newServedNode(t)
		tn.Ledger.Mirror = t.TempDir()
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State = st
				if st == "Retired" {
					b.RetiredFrom = "Quarantined"
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		tn.keepUnstored(testBlock, "ForeignSocket")
		if err := tn.RetryQuarantines(t.Context()); err != nil || len(tn.unstored) != 0 || len(tn.noted(t)) != 0 {
			t.Errorf("%s: %v, reasons kept %v, noted %v; want none", st, err, tn.unstored, tn.noted(t))
		}
		tn.transferHere()
		if err := tn.reconcileRound(t.Context()); err != nil || len(tn.bqs.objs) != 1 {
			t.Errorf("%s: transfer: %v, %d BlockQuarantines, want 1", st, err, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if bq.Spec.Reason != "TransferInit" {
				t.Errorf("%s: BlockQuarantine for %s, want TransferInit", st, bq.Spec.Reason)
			}
		}
	}
}

// A block with a quarantine that was not stored stays in its state until
// the quarantine is stored.
func TestUnstoredQuarantineHoldsBlock(t *testing.T) {
	cooled := newTestNode(t)
	cooled.cooling(t, 5)
	cooled.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	starting, relay := startedRelay(t)
	for _, c := range []struct {
		state string
		tn    *testNode
		move  func(*testNode) error // moves the block on
	}{
		{"Cooling", cooled, func(tn *testNode) error { return tn.FinishCooling(t.Context()) }},
		{"Starting", starting, func(tn *testNode) error {
			if r := tn.confirm(relay.Process.Pid, tn.block(t).Epoch); r.Result != authority.OK {
				return errors.New(r.Detail)
			}
			return nil
		}},
	} {
		c.tn.unstored = map[string]string{testBlock: "ForeignSocket"}
		if err := c.move(c.tn); err == nil || c.tn.block(t).State != c.state {
			t.Errorf("%v, block %s; want an error and %s", err, c.tn.block(t).State, c.state)
		}
		if err := c.tn.RetryQuarantines(t.Context()); err != nil || c.tn.block(t).State != "Quarantined" {
			t.Errorf("from %s: %v, block %s; want Quarantined", c.state, err, c.tn.block(t).State)
		}
	}
}

// A quarantine that fails while the end of the block's relay is recorded
// is stored with that end.
func TestQuarantineFailsDuringRelayEnd(t *testing.T) {
	tn, relay := startedRelay(t)
	epoch := tn.block(t).Epoch
	synctest.Test(t, func(t *testing.T) {
		tn.uids = nil // the bubble needs a lock of its own
		_, release, err := locks.Acquire(t.Context(), locks.PerUID, tn.uidLock(testUID), 0)
		if err != nil {
			t.Fatal(err)
		}
		end := make(chan error)
		go func() { end <- tn.relayEnded(t.Context(), epoch) }()
		synctest.Wait() // it waits for the claim's lock
		tn.Ledger.frozen = time.Now().Add(time.Hour)
		if err := tn.quarantine(t.Context(), testBlock, "Starting", "ForeignSocket"); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("quarantine: %v, want ErrRetry", err)
		}
		tn.Ledger.frozen = time.Time{}
		release()
		if err := <-end; !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("end: %v, want ErrRetry", err)
		}
		tn.uids = nil
	})
	checkKilled(t, relay)
	if err := tn.relayEnded(t.Context(), epoch); err != nil {
		t.Fatal(err)
	}
	if got := tn.block(t).State; got != "Quarantined" || tn.reason(t) != "ForeignSocket" || tn.ended(t, epoch) != "RelayEnded" {
		t.Errorf("block %s for %s, end %s; want Quarantined, ForeignSocket, RelayEnded", got, tn.reason(t), tn.ended(t, epoch))
	}
}

// spoil changes the last byte, of the checksum, of the value at key in
// bucket of testRecord, or in the record itself.
func (tn *testNode) spoil(t *testing.T, bucket string, key []byte) {
	t.Helper()
	err := tn.Ledger.DB.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte("rec")).Bucket([]byte(testRecord))
		if bucket != "" {
			b = b.Bucket([]byte(bucket))
		}
		v := slices.Clone(b.Get(key))
		v[len(v)-1] ^= 0xff
		return b.Put(key, v)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A quarantine that meets a corrupt tightening kills the relay and stops
// the ledger, so that the next start isolates the block.
func TestQuarantineStopsAtDamagedEntry(t *testing.T) {
	tn, relay := startedRelay(t)
	stops := 0
	tn.Ledger.Stop = func(error) { stops++ }
	next := tn.localGen(t) + 1
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.AddSync(testRecord, next, state.Change{Block: testBlock, ToState: "Retired", Reason: "Retire"})
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.spoil(t, "sync", binary.BigEndian.AppendUint64(nil, next))
	if err := tn.quarantine(t.Context(), testBlock, "Starting", "ForeignSocket"); err == nil || stops != 1 {
		t.Errorf("quarantine = %v, %d stops; want an error and 1", err, stops)
	}
	checkKilled(t, relay)
}

// A block whose record does not read has its last relay killed, unless
// another epoch is asked for. The relay of another block gets no signal.
func TestKillsRelayOfUnreadBlock(t *testing.T) {
	_, other := grownEO(t, 20256)
	name := endpoint.DeviceName(other)
	for _, c := range []struct {
		name string
		kill func(tn *testNode) error
		want syscall.Signal
	}{
		{"quarantine", func(tn *testNode) error { return tn.quarantine(t.Context(), testBlock, "Starting", "ForeignSocket") }, syscall.SIGKILL},
		{"another block", func(tn *testNode) error { return tn.quarantine(t.Context(), name, "Starting", "ForeignSocket") }, syscall.SIGTERM},
		{"its epoch", func(tn *testNode) error {
			return tn.killConflicting(tn.rtp[testBlock].epoch, testBlock, state.DrainReport{Seq: 1})
		}, syscall.SIGKILL},
		{"another epoch", func(tn *testNode) error {
			return tn.killConflicting(ids.EpochID{1}, testBlock, state.DrainReport{Seq: 1})
		}, syscall.SIGTERM},
	} {
		tn, relay := startedRelay(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBlock(testRecord, tn.available(other)) })
		if err != nil {
			t.Fatal(err)
		}
		tn.spoil(t, "blocks", []byte(testBlock))
		tn.spoil(t, "blocks", []byte(name))
		if err := c.kill(tn); err == nil {
			t.Errorf("%s: no error", c.name)
		}
		err = waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != c.want {
			t.Errorf("%s: relay ended with %v, want %v", c.name, err, c.want)
		}
	}
}

// The relay of another epoch than the one asked for gets no signal.
func TestKillBlockRelaySparesOtherEpoch(t *testing.T) {
	tn, relay := startedRelay(t)
	if err := tn.killBlockRelay(testBlock, "Starting", "ForeignSocket", &ids.EpochID{1}); err != nil {
		t.Fatal(err)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGTERM {
		t.Errorf("relay ended with %v, want SIGTERM", err)
	}
}

// A relay whose identity no longer matches, as when its PID was taken by
// another process, gets no signal.
func TestQuarantineSparesOtherProcess(t *testing.T) {
	tn := newTestNode(t)
	relay := sleeper(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	tn.started(t, &alive)
	alive = false
	if err := tn.quarantine(context.Background(), testBlock, "Starting", "ForeignSocket"); err != nil {
		t.Fatal(err)
	}
	// A process killed already shows SIGKILL, not this SIGTERM.
	if err := relay.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := relay.Wait()
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGTERM {
		t.Errorf("process ended with %v, want SIGTERM", err)
	}
}

// A Prepare whose witness shows a call on the block's set quarantines the
// block instead (design L484).
func TestWitnessCallQuarantinesBlock(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo.Spec.Blocks = []v1alpha1.BlockEntry{{Name: testBlock, KamailioSetID: 1}}
	tn.api.counts = []v1alpha1.WitnessCount{{SetID: 1, ClaimUID: testUID, Epoch: ids.EpochID{3}.String(), Dialogs: 1, Established: 1}}
	if _, err := tn.prepare(t); err == nil {
		t.Fatal("Prepare granted a block the witness shows a call on")
	}
	if s := tn.block(t).State; s != "Quarantined" || len(tn.bqs.objs) != 1 {
		t.Fatalf("block %s with %d BlockQuarantines, want Quarantined with 1", s, len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if s := bq.Spec; s.Reason != "WitnessDialog" || s.BlockState != "Available" {
			t.Errorf("reason %s from %s, want WitnessDialog from Available", s.Reason, s.BlockState)
		}
	}
}

// A forced drain moves a Serving or Draining block to Quarantined, then
// kills its relay, whose end is ForcedStop even after a drain report
// (decision 13). A Starting one waits; one quarantined before keeps its
// reason and end.
func TestForcedStop(t *testing.T) {
	for _, c := range []struct{ from, state, reason, end string }{
		{"Starting", "Starting", "", ""},
		{"Serving", "Serving", "ForcedStop", "ForcedStop"},
		{"Draining", "Draining", "ForcedStop", "ForcedStop"},
		{"Quarantined", "Serving", "WitnessMismatch", "UnplannedEnd"},
	} {
		tn := newTestNode(t)
		relay := sleeper(t)
		pid := relay.Process.Pid
		tn.Caller = func(int, int, string) (proc.Identity, error) {
			return proc.Identity{PID: pid, StartTicks: 7, BootID: testUID}, nil
		}
		alive := true
		epoch := tn.started(t, &alive)
		tn.setProto(t, epoch, 2)
		if c.from != "Starting" && tn.confirm(pid, epoch).Result != authority.OK {
			t.Fatalf("%s: confirm refused", c.from)
		}
		if c.from == "Draining" && tn.reportDrainComplete(pid, epoch, testReport).Result != authority.OK {
			t.Fatalf("%s: drain report refused", c.from)
		}
		if c.from == "Quarantined" {
			if err := tn.quarantine(t.Context(), testBlock, "Serving", c.reason); err != nil {
				t.Fatal(err)
			}
		}
		for _, d := range []v1alpha1.Drain{{Requested: true}, {Requested: true, Force: true}} {
			tn.askDrain(t, epoch, d)
			if err := tn.SyncEpochStatus(t.Context()); err != nil {
				t.Fatal(err)
			}
			if b := tn.block(t); (!d.Force || c.reason == "") && b.State != c.from {
				t.Fatalf("%s: block %s with drain %+v", c.from, b.State, d)
			}
		}
		if c.reason == "" {
			continue
		}
		if b := tn.block(t); b.State != "Quarantined" || len(tn.bqs.objs) != 1 {
			t.Fatalf("%s: block %s, %d BlockQuarantines; want Quarantined, 1", c.from, b.State, len(tn.bqs.objs))
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != c.reason || s.BlockState != c.state {
				t.Errorf("%s: reason %s from %s, want %s from %s", c.from, s.Reason, s.BlockState, c.reason, c.state)
			}
		}
		err := waitKilled(relay)
		if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
			t.Errorf("%s: relay ended with %v, want SIGKILL", c.from, err)
		}
		alive = false
		if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) != c.end {
			t.Errorf("%s: end %q, %v; want %s", c.from, tn.ended(t, epoch), err, c.end)
		}
	}
}

// A forced drain of an epoch leaves a block that serves another one.
func TestForcedStopSparesOtherEpoch(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	relay := sleeper(t)
	tn.setEpoch(t, "Serving", ids.EpochID{1})
	tn.relays[ids.EpochID{1}] = proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID}
	if err := tn.forceStop(t.Context(), epoch, v1alpha1.Drain{Requested: true, Force: true}); err != nil || tn.block(t).State != "Serving" {
		t.Errorf("%v, block %s, want Serving", err, tn.block(t).State)
	}
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGTERM {
		t.Errorf("relay ended with %v, want SIGTERM", err)
	}
}

// A relay registered in Kamailio whose drain is forced at once, with no
// executor to answer for its calls: its block is Quarantined before the
// SIGKILL, and cleaning and cooling leave it so after the relay's end.
func TestForcedStopKeepsBlock(t *testing.T) {
	tn := newTestNode(t)
	relay := sleeper(t)
	pid := relay.Process.Pid
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: pid, StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	if r := tn.confirm(pid, epoch); r.Result != authority.OK {
		t.Fatalf("confirm: %+v", r)
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.RegisteredToken = "t1"; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	// killRelay looks whether the relay runs right before the SIGKILL.
	var killed []string
	tn.Alive = func(proc.Identity) (bool, error) {
		killed = append(killed, tn.block(t).State)
		return true, nil
	}
	tn.askDrain(t, epoch, v1alpha1.Drain{Requested: true, Force: true})
	if err := tn.SyncEpochStatus(t.Context()); err != nil || !slices.Equal(killed, []string{"Quarantined"}) {
		t.Fatalf("%v, block at the kill %q; want Quarantined once", err, killed)
	}
	_ = waitKilled(relay)
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	tn.dumps, tn.Media = nil, media(5)
	boot := int64(42)
	tn.Boottime = func() int64 { return boot }
	tn.Monotonic = tn.Boottime
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) != "ForcedStop" {
		t.Fatalf("end %q, %v; want ForcedStop", tn.ended(t, epoch), err)
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		boot += int64(CleaningDeadline)
		if err := errors.Join(tn.SyncEpochStatus(t.Context()), tn.Clean(t.Context()), tn.FinishCooling(t.Context())); err != nil {
			t.Fatal(err)
		}
		if b := tn.block(t); b.State != "Quarantined" {
			t.Fatalf("block %s after the forced stop, want Quarantined", b.State)
		}
	}
}

// Each call for a BlockQuarantine, new or recorded, lasts TAPI, not longer,
// while the API server does not answer it.
func TestBlockQuarantineUnanswered(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.bqs.err = errors.New("refused")
	if err := tn.quarantine(t.Context(), testBlock, "Prepared", "ForeignSocket"); !errors.Is(err, tn.bqs.err) {
		t.Fatalf("quarantine = %v, want %v", err, tn.bqs.err)
	}
	restore := func(ctx context.Context) error {
		return tn.restoreBlockQuarantine(ctx, "bq-1", v1alpha1.BlockQuarantineSpec{}, "")
	}
	for _, c := range []struct {
		name    string
		answers map[string]runtime.Object
		call    func(context.Context) error
	}{
		{"create", nil, tn.SyncBlockQuarantines},
		{"read of a taken name", map[string]runtime.Object{"POST": &metav1.Status{Code: 409, Reason: metav1.StatusReasonAlreadyExists}}, tn.SyncBlockQuarantines},
		{"read of a recorded one", nil, restore},
		{"create of a recorded one", map[string]runtime.Object{"GET": &metav1.Status{Code: 404}}, restore},
	} {
		t.Run(c.name, func(t *testing.T) {
			var err error
			if tn.BlockQuarantines, err = kube.NewBlockQuarantines(unanswered(t, c.answers)); err != nil {
				t.Fatal(err)
			}
			lastsTAPI(t, func(ctx context.Context) { _ = c.call(ctx) })
		})
	}
}
