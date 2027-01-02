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
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/proc"
)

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
