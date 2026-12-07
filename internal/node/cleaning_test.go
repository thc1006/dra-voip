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
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
)

// started authorizes testUID's relay, which runs while *alive is true.
func (tn *testNode) started(t *testing.T, alive *bool) ids.EpochID {
	t.Helper()
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	r := tn.authorize(t)
	epoch, err := ids.ParseEpochID(r.Epoch)
	if r.Result != authority.OK || err != nil {
		t.Fatalf("reply %+v, %v", r, err)
	}
	tn.Alive = func(proc.Identity) (bool, error) { return *alive, nil }
	return epoch
}

// ended returns how the epoch ended, "" while it has not.
func (tn *testNode) ended(t *testing.T, epoch ids.EpochID) string {
	t.Helper()
	var e state.Epoch
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
		e, _, err = tx.Epoch(testRecord, epoch)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return e.End
}

func (tn *testNode) configDir() error {
	_, err := os.Lstat(filepath.Join(tn.Claims, testUID))
	return err
}

// The relay ends before Unprepare: its epoch retires and the block goes
// to Cleaning, and the config directory waits for Unprepare.
func TestRelayEndBeforeUnprepare(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	if err := tn.WatchEpochs(context.Background()); err != nil || tn.ended(t, epoch) != "" || tn.block(t).State != "Starting" {
		t.Fatalf("relay alive: %v, end %q, block %s", err, tn.ended(t, epoch), tn.block(t).State)
	}
	alive = false
	if err := tn.WatchEpochs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); tn.ended(t, epoch) != "exited" || b.State != "Cleaning" || b.ClaimUID != testUID {
		t.Errorf("end %q, block %s held by %q; want exited, Cleaning, held", tn.ended(t, epoch), b.State, b.ClaimUID)
	}
	if err := tn.configDir(); err != nil {
		t.Errorf("config directory: %v", err)
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if err := tn.configDir(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("config directory after Unprepare: %v", err)
	}
}

// The relay ends after Unprepare, which kept its config directory: the
// directory and the socket go when the epoch retires.
func TestRelayEndAfterUnprepare(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	if err := tn.unprepare(t, testUID); err != nil || tn.configDir() != nil {
		t.Fatalf("Unprepare: %v, config directory %v", err, tn.configDir())
	}
	alive = false
	if err := tn.WatchEpochs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := tn.configDir(); !errors.Is(err, os.ErrNotExist) || len(tn.servers) != 0 {
		t.Errorf("config directory %v, servers %v; want both gone", err, tn.servers)
	}
	if b := tn.block(t); tn.ended(t, epoch) != "exited" || b.State != "Cleaning" {
		t.Errorf("end %q, block %s; want exited, Cleaning", tn.ended(t, epoch), b.State)
	}
	if len(tn.relays) != 0 {
		t.Errorf("relays %v still watched", tn.relays)
	}
}
