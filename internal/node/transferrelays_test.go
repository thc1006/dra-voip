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
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// failingRelayEpochs is a RelayEpochs whose Get fails with err. The first
// Get checks that the relay running, if any, was killed before.
type failingRelayEpochs struct {
	RelayEpochs
	t       *testing.T
	err     error
	running *exec.Cmd
	gets    int
}

func (f *failingRelayEpochs) Get(context.Context, string) (*v1alpha1.RelayEpoch, error) {
	if f.running != nil {
		checkKilled(f.t, f.running)
		f.running = nil
	}
	f.gets++
	return nil, f.err
}

// While the API server does not answer, WatchEpochs waits for it once,
// however many archived relays have ended, and kills one that runs before.
func TestArchivedRelaysUnanswered(t *testing.T) {
	// The relays come in random order.
	for range 10 {
		tn, _, relays := twoServing(t)
		running := relays[1].Process.Pid
		tn.Alive = func(id proc.Identity) (bool, error) { return id.PID == running, nil }
		tn.transferHere()
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Fatal(err)
		}
		api := &failingRelayEpochs{RelayEpochs: tn.RelayEpochs, t: t, err: context.DeadlineExceeded, running: relays[1]}
		tn.RelayEpochs = api
		for range 2 {
			api.gets = 0
			if err := tn.WatchEpochs(t.Context()); !errors.Is(err, api.err) || api.gets != 1 || len(tn.relays) != 2 {
				t.Errorf("no answer: %v after %d reads, %d relays watched; want the timeout after 1 and 2 relays", err, api.gets, len(tn.relays))
			}
			running = 0
		}
		tn.RelayEpochs = api.RelayEpochs
		if err := tn.WatchEpochs(t.Context()); err != nil || len(tn.relays) != 0 {
			t.Errorf("answered: %v, %d relays still watched", err, len(tn.relays))
		}
	}
}

// An error other than a timeout costs no wait, so WatchEpochs goes on with
// the next archived relay.
func TestArchivedRelaysRefused(t *testing.T) {
	tn, _, _ := twoServing(t)
	tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
	tn.transferHere()
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := &failingRelayEpochs{RelayEpochs: tn.RelayEpochs, err: errors.New("connection refused")}
	tn.RelayEpochs = api
	if err := tn.WatchEpochs(t.Context()); !errors.Is(err, api.err) || api.gets != 2 || len(tn.relays) != 2 {
		t.Errorf("refused: %v after %d reads, %d relays watched; want the error after 2 and 2 relays", err, api.gets, len(tn.relays))
	}
}

// A transfer watches every relay of the record it archives, as the process
// that the epoch names. Each is killed, and once it has ended its
// RelayEpoch is Ended and its config directory is gone.
func TestTransferEndsEachRelay(t *testing.T) {
	tn, _, relays := twoServing(t)
	alive := true
	tn.Alive = func(proc.Identity) (bool, error) { return alive, nil }
	var names []string
	for _, epoch := range twoEpochs {
		names = append(names, tn.recorded(t, epoch))
	}
	tn.transferHere()
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	ns, err := proc.PIDNamespace(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for i, epoch := range twoEpochs {
		want := proc.Identity{PID: relays[i].Process.Pid, StartTicks: 7, BootID: tn.BootID, PIDNamespace: ns}
		if got := tn.relays[epoch]; got != want {
			t.Errorf("epoch %v: watched %+v, want %+v", epoch, got, want)
		}
	}
	if err := tn.WatchEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, relay := range relays {
		checkKilled(t, relay)
	}
	alive = false
	if err := tn.WatchEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, uid := range []string{testUID, otherUID} {
		re, err := tn.res.Get(t.Context(), names[i])
		if err != nil {
			t.Fatal(err)
		}
		if s := re.Status.Node; s.Phase != "Ended" || s.EndReason != "TransferInit" {
			t.Errorf("claim %s: RelayEpoch %s for %q, want Ended for TransferInit", uid, s.Phase, s.EndReason)
		}
		if _, err := os.Lstat(filepath.Join(tn.Claims, uid)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("claim %s: config directory: %v, want none", uid, err)
		}
	}
}
