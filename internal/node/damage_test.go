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
	"encoding/binary"
	"errors"
	"os"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/state"
)

// damage puts a value that does not open at key in bucket, one of
// testRecord's or of the claims.
func (tn *testNode) damage(t *testing.T, bucket string, key []byte) {
	t.Helper()
	err := tn.Ledger.DB.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucket))
		if b == nil {
			b = tx.Bucket([]byte("rec")).Bucket([]byte(testRecord)).Bucket([]byte(bucket))
		}
		return b.Put(key, []byte("damaged"))
	})
	if err != nil {
		t.Fatal(err)
	}
}

// answered is the error of reply r, nil for OK.
func answered(r authority.Reply) error {
	if r.Result == authority.OK {
		return nil
	}
	return errors.New(r.Result + " " + r.Detail)
}

// Each step of a block's life that reads a value of state.db that does not
// open fails and stops the ledger.
func TestStepsStopAtDamagedValue(t *testing.T) {
	const granted, revoked, retired = "claims.granted", "claims.revoked", "claims.retired"
	pid := os.Getpid()
	available := func(*testing.T, *testNode) ids.EpochID { return ids.EpochID{} }
	prepared := func(t *testing.T, tn *testNode) ids.EpochID { tn.mustPrepare(t); return ids.EpochID{} }
	starting := func(t *testing.T, tn *testNode) ids.EpochID { return tn.started(t, new(true)) }
	serving := func(t *testing.T, tn *testNode) ids.EpochID {
		epoch := tn.serving(t, new(true))
		if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
			t.Fatal(err)
		}
		return epoch
	}
	ended := func(t *testing.T, tn *testNode) ids.EpochID {
		epoch := tn.started(t, new(true))
		tn.Alive = func(proc.Identity) (bool, error) { return false, nil }
		return epoch
	}
	drained := func(t *testing.T, tn *testNode) ids.EpochID { return tn.drained(t, "") }
	cooled := func(t *testing.T, tn *testNode) ids.EpochID {
		tn.cooling(t, 5)
		tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
		return ids.EpochID{}
	}
	for _, c := range []struct {
		name    string
		setup   func(*testing.T, *testNode) ids.EpochID
		run     func(*testing.T, *testNode, ids.EpochID) error
		buckets []string
	}{
		{"Prepare", available, func(t *testing.T, tn *testNode, _ ids.EpochID) error { _, err := tn.prepare(t); return err },
			[]string{granted, revoked, retired, "blocks"}},
		{"Prepare again", prepared, func(t *testing.T, tn *testNode, _ ids.EpochID) error { _, err := tn.prepare(t); return err },
			[]string{revoked, "blocks"}},
		{"AuthorizeStart", prepared, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return answered(tn.authorize(t)) },
			[]string{granted, revoked, "blocks"}},
		{"ConfirmStart", starting, func(_ *testing.T, tn *testNode, e ids.EpochID) error { return answered(tn.confirm(pid, e)) },
			[]string{revoked, "blocks", "epochs"}},
		{"ReadyToRegister", serving, func(t *testing.T, tn *testNode, e ids.EpochID) error {
			return answered(tn.readyToRegister(t.Context(), pid, e))
		},
			[]string{revoked, "blocks", "epochs"}},
		{"ReportDraining", serving, func(_ *testing.T, tn *testNode, e ids.EpochID) error { return answered(tn.reportDraining(pid, e)) },
			[]string{"blocks", "epochs"}},
		{"ReportDrainComplete", serving, func(_ *testing.T, tn *testNode, e ids.EpochID) error {
			return answered(tn.reportDrainComplete(pid, e, testReport))
		}, []string{"blocks", "epochs"}},
		{"WatchEpochs", ended, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.WatchEpochs(t.Context()) },
			[]string{"blocks", "epochs"}},
		{"Unprepare", prepared, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.unprepare(t, testUID) },
			[]string{granted, "blocks"}},
		{"Unprepare of a relay", starting, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.unprepare(t, testUID) },
			[]string{granted, "blocks", "epochs"}},
		{"Clean", drained, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.Clean(t.Context()) }, []string{"blocks", "epochs"}},
		{"FinishCooling", cooled, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.FinishCooling(t.Context()) }, []string{"blocks"}},
		{"RetireBlocks", serving, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.RetireBlocks(t.Context()) }, []string{"blocks"}},
		{"AddBlocks", available, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.AddBlocks(t.Context()) }, []string{"blocks"}},
		{"ScanSockets", starting, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.ScanSockets(t.Context()) }, []string{"blocks"}},
		{"rebuild", prepared, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.rebuild(t.Context()) }, []string{revoked, "blocks"}},
		{"archiveOrphans", prepared, func(t *testing.T, tn *testNode, _ ids.EpochID) error {
			_, err := tn.archiveOrphans(t.Context(), t.TempDir())
			return err
		}, []string{"blocks"}},
		{"rewatch", starting, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.rewatch(t.Context()) }, []string{"blocks", "epochs"}},
		{"SyncEpochStatus", starting, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.SyncEpochStatus(t.Context()) },
			[]string{"blocks", "epochs"}},
		{"SyncRelayEpochs", starting, func(t *testing.T, tn *testNode, _ ids.EpochID) error { return tn.SyncRelayEpochs(t.Context()) },
			[]string{"blocks", "epochs"}},
		{"clearHolder", prepared, func(t *testing.T, tn *testNode, _ ids.EpochID) error {
			refusal, err := tn.clearHolder(t.Context(), testBlock, testUID)
			if refusal != "" {
				t.Errorf("clearHolder refused: %s", refusal)
			}
			return err
		}, []string{granted, "blocks"}},
	} {
		for _, bucket := range c.buckets {
			tn := newTestNode(t)
			epoch := c.setup(t, tn)
			stops := 0
			tn.Ledger.Stop = func(error) { stops++ }
			key, err := state.UIDKey(testUID)
			if err != nil {
				t.Fatal(err)
			}
			switch bucket {
			case "blocks":
				key = []byte(testBlock)
			case "epochs":
				key = epoch[:]
			}
			tn.damage(t, bucket, key)
			if err := c.run(t, tn, epoch); err == nil || stops != 1 {
				t.Errorf("%s with damage in %s: %v, %d stops; want an error and 1", c.name, bucket, err, stops)
			}
		}
	}
}

// A start that cannot read a block or an epoch of an archived record fails
// and stops the ledger.
func TestRewatchStopsAtDamagedArchive(t *testing.T) {
	for _, bucket := range []string{"blocks", "epochs"} {
		tn := newServedNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		tn.dumps = nil
		tn.transferHere()
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Fatal(err)
		}
		key := []byte(testBlock)
		if bucket == "epochs" {
			key = epoch[:]
		}
		err := tn.Ledger.DB.Update(func(tx *bolt.Tx) error {
			b := tx.Bucket([]byte("archive")).Bucket(binary.BigEndian.AppendUint64(nil, 1)).Bucket([]byte(testRecord))
			return b.Bucket([]byte(bucket)).Put(key, []byte("damaged"))
		})
		if err != nil {
			t.Fatal(err)
		}
		stops := 0
		tn.Ledger.Stop = func(error) { stops++ }
		if err := tn.rewatch(t.Context()); err == nil || stops != 1 {
			t.Errorf("damage in %s: %v, %d stops; want an error and 1", bucket, err, stops)
		}
	}
}
