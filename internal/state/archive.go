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

package state

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"slices"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

var (
	relayEpochName      = regexp.MustCompile(`^re-[0-9a-f]{40}([0-9a-f]{24})?$`)
	blockQuarantineName = regexp.MustCompile(`^bq-[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Epoch is an authorized relay epoch, kept for good: the Claim UID and
// caller it was authorized for, the RelayEpoch created for it once there
// is one, and how it ended once it has.
type Epoch struct {
	Block       string `json:"block" max:"27"`
	ClaimUID    string `json:"claimUID" max:"36"`
	CallerPID   uint32 `json:"callerPID"`
	CallerStart uint64 `json:"callerStart"` // start time in clock ticks after boot
	BootID      string `json:"bootID" max:"36"`
	RelayEpoch  string `json:"relayEpoch" max:"67"`
	End         string `json:"end" max:"32"`
}

func (e *Epoch) checkFields() error {
	if !deviceName.MatchString(e.Block) || e.RelayEpoch != "" && !relayEpochName.MatchString(e.RelayEpoch) {
		return fmt.Errorf("epoch of %q as %q", e.Block, e.RelayEpoch)
	}
	return errors.Join(lowerUUID("claimUID", e.ClaimUID), lowerUUID("bootID", e.BootID))
}

// Event is a quarantine event: the block, its BlockQuarantine once
// created, and whether that is synced.
type Event struct {
	Block           string `json:"block" max:"27"`
	BlockQuarantine string `json:"blockQuarantine" max:"67"`
	Synced          bool   `json:"synced"`
}

func (e *Event) checkFields() error {
	if !deviceName.MatchString(e.Block) || e.BlockQuarantine != "" && !blockQuarantineName.MatchString(e.BlockQuarantine) {
		return fmt.Errorf("event of %q as %q", e.Block, e.BlockQuarantine)
	}
	return nil
}

func (c *Change) checkFields() error {
	switch {
	case !deviceName.MatchString(c.Block), !slices.Contains(BlockStates, c.ToState), c.Reason == "":
		return fmt.Errorf("change of %q to %q for %q", c.Block, c.ToState, c.Reason)
	case c.ClaimUID != "":
		return lowerUUID("claimUID", c.ClaimUID)
	}
	return nil
}

// AddEpoch, AddEvent and AddSync store a new value; Epoch, Event and Sync
// read one; ChangeEpoch and ChangeEvent read, change and write one.
func (l *LocalTx) AddEpoch(r string, id ids.EpochID, e Epoch) error {
	return add(l.tx, bs("rec", r, "epochs"), id[:], KindEpoch, &e)
}

func (l *LocalTx) Epoch(r string, id ids.EpochID) (Epoch, bool, error) {
	return read[Epoch](l.tx, bs("rec", r, "epochs"), id[:], KindEpoch)
}

func (l *LocalTx) ChangeEpoch(r string, id ids.EpochID, f func(*Epoch) error) error {
	return change(l.tx, bs("rec", r, "epochs"), id[:], KindEpoch, f)
}

func (l *LocalTx) AddEvent(r string, id ids.EventID, e Event) error {
	return add(l.tx, bs("rec", r, "events"), id[:], KindEvent, &e)
}

func (l *LocalTx) Event(r string, id ids.EventID) (Event, bool, error) {
	return read[Event](l.tx, bs("rec", r, "events"), id[:], KindEvent)
}

func (l *LocalTx) ChangeEvent(r string, id ids.EventID, f func(*Event) error) error {
	return change(l.tx, bs("rec", r, "events"), id[:], KindEvent, f)
}

// AddSync stores a tightening to sync under its target generation.
func (l *LocalTx) AddSync(r string, gen uint64, c Change) error {
	return add(l.tx, bs("rec", r, "sync"), binary.BigEndian.AppendUint64(nil, gen), KindSync, &c)
}

func (l *LocalTx) Sync(r string, gen uint64) (Change, bool, error) {
	return read[Change](l.tx, bs("rec", r, "sync"), binary.BigEndian.AppendUint64(nil, gen), KindSync)
}

// DeleteSync removes a tightening once it is synced.
func (l *LocalTx) DeleteSync(r string, gen uint64) error {
	return del(l.tx, bs("rec", r, "sync"), binary.BigEndian.AppendUint64(nil, gen))
}

func add(tx *bolt.Tx, path [][]byte, key []byte, kind Kind, v any) error {
	if getValue(tx, path, key) != nil {
		return fmt.Errorf("%q/%x exists", path, key)
	}
	value, err := sealChecked(path, key, kind, v)
	if err != nil {
		return err
	}
	return put(tx, path, key, value)
}

func read[T any](tx *bolt.Tx, path [][]byte, key []byte, kind Kind) (T, bool, error) {
	var v T
	value := getValue(tx, path, key)
	if value == nil {
		return v, false, nil
	}
	err := openJSON(path, key, value, kind, &v)
	return v, err == nil, err
}

func change[T any](tx *bolt.Tx, path [][]byte, key []byte, kind Kind, f func(*T) error) error {
	v, ok, err := read[T](tx, path, key, kind)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no %q/%x", path, key)
	}
	if err := f(&v); err != nil {
		return err
	}
	value, err := sealChecked(path, key, kind, &v)
	if err != nil {
		return err
	}
	return put(tx, path, key, value)
}

// ArchiveRecord moves record r whole to archive/<incarnation>/r in this
// transaction, as the transfer of reconcile row 7 does. Each value is
// checked at its old path and resealed for the new one with the same
// payload; bytes that fail their check are never resealed.
func (l *LocalTx) ArchiveRecord(r string) error {
	g, err := l.Gen(r)
	if err != nil {
		return err
	}
	inc := binary.BigEndian.AppendUint64(nil, g.Incarnation)
	to := [][]byte{[]byte("archive"), inc, []byte(r)}
	if bucketAt(l.tx, to) != nil {
		return fmt.Errorf("record %s of incarnation %d is archived already", r, g.Incarnation)
	}
	c, err := readCounts(l.tx)
	if err != nil {
		return err
	}
	if bucketAt(l.tx, to[:2]) == nil {
		if err := c.added("archive", inc, 1); err != nil {
			return err
		}
	}
	if err := c.added("archive", inc, 2); err != nil {
		return err
	}
	c.Rec--
	if err := moveResealed(l.tx, bs("rec", r), to); err != nil {
		return err
	}
	if err := l.tx.Bucket([]byte("rec")).DeleteBucket([]byte(r)); err != nil {
		return err
	}
	return putCounts(l.tx, c)
}

// moveResealed copies every value under from to the same keys under to.
func moveResealed(tx *bolt.Tx, from, to [][]byte) error {
	var dst *bolt.Bucket
	var err error
	for i, name := range to {
		if i == 0 {
			dst, err = tx.CreateBucketIfNotExists(name)
		} else {
			dst, err = dst.CreateBucketIfNotExists(name)
		}
		if err != nil {
			return err
		}
	}
	return bucketAt(tx, from).ForEach(func(k, v []byte) error {
		k = bytes.Clone(k)
		if v == nil {
			return moveResealed(tx, append(from[:len(from):len(from)], k), append(to[:len(to):len(to)], k))
		}
		h, payload, err := Open(from, k, v)
		if err != nil {
			return err
		}
		return dst.Put(k, Seal(to, k, h, payload))
	})
}
