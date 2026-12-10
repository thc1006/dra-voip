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
	"os/exec"
	"syscall"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeBlockQuarantines keeps BlockQuarantines by name. onCreate runs
// first and may put an object under the name.
type fakeBlockQuarantines struct {
	objs     map[string]*v1alpha1.BlockQuarantine
	onCreate func(*v1alpha1.BlockQuarantine)
}

func (f *fakeBlockQuarantines) Create(_ context.Context, bq *v1alpha1.BlockQuarantine) (*v1alpha1.BlockQuarantine, error) {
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
		if e := tn.event(t, bq); e != (state.Event{Block: testBlock, BlockQuarantine: name, Synced: true}) {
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

// sleeper starts a child process with extra as its fds from 3 on. It
// stands in for a relay or its RTPengine.
func sleeper(t *testing.T, extra ...*os.File) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	cmd.ExtraFiles = extra
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// A move to Quarantined kills the block's relay through a pidfd.
func TestQuarantineKillsRelay(t *testing.T) {
	tn := newTestNode(t)
	relay := sleeper(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	tn.started(t, &alive)
	if err := tn.quarantine(context.Background(), testBlock, "Starting", "ForeignSocket"); err != nil {
		t.Fatal(err)
	}
	err := relay.Wait()
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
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
	tn.api.counts = []v1alpha1.WitnessCount{{SetID: 1, ClaimUID: testUID, Epoch: ids.EpochID{3}.String(), Dialogs: 1}}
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
