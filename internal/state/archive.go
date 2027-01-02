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
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

var (
	relayEpochName      = regexp.MustCompile(`^re-[0-9a-f]{40}([0-9a-f]{24})?$`)
	blockQuarantineName = regexp.MustCompile(`^bq-[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Unregistered, as an epoch's RegisteredToken, says that the epoch's set was
// a candidate without a registration, so calls may exist that there is no
// evidence of. It is no token of Kamailio, whose tokens are upper case, so
// no evidence holds for it.
const Unregistered = "unregistered"

// Epoch is an authorized relay epoch, kept for good: the Claim UID and
// caller it was authorized for, the RelayEpoch created for it once there
// is one, what its relay did that the node recorded, and how it ended
// once it has. An epoch written before the added fields has none of them.
type Epoch struct {
	Block       string `json:"block" max:"27"`
	ClaimUID    string `json:"claimUID" max:"36"`
	CallerPID   uint32 `json:"callerPID"`
	CallerStart uint64 `json:"callerStart"` // start time in clock ticks after boot
	BootID      string `json:"bootID" max:"36"`
	RelayEpoch  string `json:"relayEpoch" max:"67"`
	End         string `json:"end" max:"32"`
	Proto       uint8  `json:"proto" added:"true"` // the relay protocol of AuthorizeStart
	Confirmed   bool   `json:"confirmed" added:"true"`
	// CLOCK_BOOTTIME ns, as every boottime here, in the epoch's boot; in
	// the boot that migrated it for a confirm Migrate set, even one of an
	// earlier boot.
	ConfirmedBoottime int64       `json:"confirmedBoottime" added:"true"`
	ReadyToRegister   bool        `json:"readyToRegister" added:"true"`
	RegisteredToken   string      `json:"registeredToken" max:"32" added:"true"` // Kamailio's at the first registration, or Unregistered
	Draining          Draining    `json:"draining" added:"true"`
	DrainReport       DrainReport `json:"drainReport" added:"true"`   // written once
	DrainConflict     DrainReport `json:"drainConflict" added:"true"` // the first report of other values
	JournalSeq        uint64      `json:"journalSeq" added:"true"`    // its journal's last sequence number at the end
	Recreated         bool        `json:"recreated" added:"true"`     // its RelayEpoch, once ready to register and before the end
}

// Draining is when the relay of an epoch closed admission, and the op that
// told the node: ReportDraining, or ReportDrainComplete when
// ReportDraining was lost.
type Draining struct {
	Boottime int64  `json:"boottime"`
	Source   string `json:"source" max:"32"`
}

// DrainReport is a relay's ReportDrainComplete: the sequence number and
// digest of its journal's archive record, the SHA-256 of RTPengine's
// answer, and when the node wrote it.
type DrainReport struct {
	Seq      uint64 `json:"seq"`
	Digest   string `json:"digest" max:"64"`
	Answer   string `json:"answer" max:"64"`
	Boottime int64  `json:"boottime"`
}

func (e *Epoch) checkFields() error {
	r, c := e.DrainReport, e.DrainConflict
	switch {
	case !endpoint.IsDeviceName(e.Block) || e.RelayEpoch != "" && !relayEpochName.MatchString(e.RelayEpoch):
		return fmt.Errorf("epoch of %q as %q", e.Block, e.RelayEpoch)
	case e.Proto > 2, !slices.Contains([]string{"", "ReportDraining", "ReportDrainComplete"}, e.Draining.Source):
		return fmt.Errorf("epoch of %q: protocol %d, draining from %q", e.Block, e.Proto, e.Draining.Source)
	case r.Digest != "" && !hex64(r.Digest), r.Answer != "" && !hex64(r.Answer), c.Digest != "" && !hex64(c.Digest), c.Answer != "" && !hex64(c.Answer):
		return fmt.Errorf("epoch of %q: drain report digests %q and %q, answers %q and %q", e.Block, r.Digest, c.Digest, r.Answer, c.Answer)
	}
	return errors.Join(lowerUUID("claimUID", e.ClaimUID), lowerUUID("bootID", e.BootID))
}

// Event is a quarantine event: the block, what its BlockQuarantine
// records, that object once created, and whether that is synced. An event
// written before the added fields has none of them.
type Event struct {
	Block           string      `json:"block" max:"27"`
	Reason          string      `json:"reason" max:"64" added:"true"`
	BlockState      string      `json:"blockState" max:"16" added:"true"` // before the move
	Epoch           ids.EpochID `json:"epoch" added:"true"`
	ObservedAt      int64       `json:"observedAt" added:"true"` // Unix ns
	BlockQuarantine string      `json:"blockQuarantine" max:"67"`
	Synced          bool        `json:"synced"`
}

// Old reports whether e was written before the added fields.
func (e *Event) Old() bool { return e.Reason == "" && e.BlockState == "" }

func (e *Event) checkFields() error {
	switch {
	case !endpoint.IsDeviceName(e.Block) || e.BlockQuarantine != "" && !blockQuarantineName.MatchString(e.BlockQuarantine):
		return fmt.Errorf("event of %q as %q", e.Block, e.BlockQuarantine)
	case e.Old():
		return nil
	case !slices.Contains(BlockStates, e.BlockState), e.Reason == "":
		return fmt.Errorf("event of %q from %q for %q", e.Block, e.BlockState, e.Reason)
	}
	return nil
}

func (c *Change) checkFields() error {
	switch {
	case !endpoint.IsDeviceName(c.Block), !slices.Contains(BlockStates, c.ToState), c.Reason == "":
		return fmt.Errorf("change of %q to %q for %q", c.Block, c.ToState, c.Reason)
	case c.ClaimUID != "":
		return lowerUUID("claimUID", c.ClaimUID)
	}
	return nil
}

// AddEpoch, AddEvent and AddSync store a new value; Epoch, Event and Sync
// read one; ChangeEpoch and ChangeEvent read, change and write one.
// AddEpoch also writes the epoch's key in claimepochs, which is of its
// claim: ChangeEpoch refuses another ClaimUID.
func (l *LocalTx) AddEpoch(r string, id ids.EpochID, e Epoch) error {
	if err := add(l.tx, bs("rec", r, "epochs"), id[:], KindEpoch, &e); err != nil {
		return err
	}
	return indexEpoch(l.tx, bs("rec", r), e.ClaimUID, id)
}

// indexEpoch writes the claimepochs key of epoch id of claim uid in the
// record at rec.
func indexEpoch(tx *bolt.Tx, rec [][]byte, uid string, id ids.EpochID) error {
	key, err := UIDKey(uid)
	if err != nil {
		return err
	}
	key = append(key, id[:]...)
	path := append(rec[:len(rec):len(rec)], []byte("claimepochs"))
	return put(tx, path, key, Seal(path, key, Header{KindClaimEpoch, payloadV1, Binary}, nil))
}

func (l *LocalTx) Epoch(r string, id ids.EpochID) (Epoch, bool, error) {
	var e Epoch
	ok, err := getJSON(l.tx, bs("rec", r, "epochs"), id[:], KindEpoch, &e)
	return e, ok, err
}

func (l *LocalTx) ChangeEpoch(r string, id ids.EpochID, f func(*Epoch) error) error {
	e, ok, err := l.Epoch(r, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no epoch %v in %s", id, r)
	}
	uid := e.ClaimUID
	if err := f(&e); err != nil {
		return err
	}
	if e.ClaimUID != uid {
		return fmt.Errorf("epoch %v of claim %s changed to claim %s", id, uid, e.ClaimUID)
	}
	return putJSON(l.tx, bs("rec", r, "epochs"), id[:], KindEpoch, &e)
}

// ClaimEpochs returns the IDs of the epochs of record r authorized for
// claim uid, in ID order, from its keys in claimepochs. It reads no
// epoch, and a UID that is never granted has none.
func (l *LocalTx) ClaimEpochs(r, uid string) ([]ids.EpochID, error) {
	path := bs("rec", r, "claimepochs")
	prefix, err := UIDKey(uid)
	b := bucketAt(l.tx, path)
	if err != nil || grantedKey(prefix) != nil || b == nil {
		return nil, nil
	}
	var out []ids.EpochID
	c := b.Cursor()
	for k, v := c.Seek(prefix); bytes.HasPrefix(k, prefix); k, v = c.Next() {
		if _, _, err := Open(path, k, v); err != nil {
			return nil, err
		}
		out = append(out, ids.EpochID(k[len(prefix):]))
	}
	return out, nil
}

func (l *LocalTx) AddEvent(r string, id ids.EventID, e Event) error {
	return add(l.tx, bs("rec", r, "events"), id[:], KindEvent, &e)
}

func (l *LocalTx) Event(r string, id ids.EventID) (Event, bool, error) {
	var e Event
	ok, err := getJSON(l.tx, bs("rec", r, "events"), id[:], KindEvent, &e)
	return e, ok, err
}

func (l *LocalTx) ChangeEvent(r string, id ids.EventID, f func(*Event) error) error {
	e, ok, err := l.Event(r, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no event %v in %s", id, r)
	}
	if err := f(&e); err != nil {
		return err
	}
	return putJSON(l.tx, bs("rec", r, "events"), id[:], KindEvent, &e)
}

// Events returns the IDs of the events of record r, in ID order. A value
// that does not open or decode fails the whole list.
func (l *LocalTx) Events(r string) ([]ids.EventID, error) {
	path := bs("rec", r, "events")
	b := bucketAt(l.tx, path)
	if b == nil {
		return nil, nil
	}
	var out []ids.EventID
	c := b.Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var e Event
		if err := openJSON(path, k, v, KindEvent, &e); err != nil {
			return nil, err
		}
		out = append(out, ids.EventID(k))
	}
	return out, nil
}

// AddSync stores a tightening to sync under its target generation.
func (l *LocalTx) AddSync(r string, gen uint64, c Change) error {
	return add(l.tx, bs("rec", r, "sync"), binary.BigEndian.AppendUint64(nil, gen), KindSync, &c)
}

func (l *LocalTx) Sync(r string, gen uint64) (Change, bool, error) {
	var c Change
	ok, err := getJSON(l.tx, bs("rec", r, "sync"), binary.BigEndian.AppendUint64(nil, gen), KindSync, &c)
	return c, ok, err
}

// Syncs returns the generations of record r's tightenings to sync, in
// order. A value that does not open or decode fails the whole list.
func (l *LocalTx) Syncs(r string) ([]uint64, error) {
	path := bs("rec", r, "sync")
	b := bucketAt(l.tx, path)
	if b == nil {
		return nil, nil
	}
	var out []uint64
	c := b.Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var ch Change
		if err := openJSON(path, k, v, KindSync, &ch); err != nil {
			return nil, err
		}
		out = append(out, binary.BigEndian.Uint64(k))
	}
	return out, nil
}

// DeleteSync removes a tightening.
func (l *LocalTx) DeleteSync(r string, gen uint64) error {
	return del(l.tx, bs("rec", r, "sync"), binary.BigEndian.AppendUint64(nil, gen))
}

// add writes v at key, which must be new.
func add(tx *bolt.Tx, path [][]byte, key []byte, kind Kind, v any) error {
	if getValue(tx, path, key) != nil {
		return fmt.Errorf("%q/%x exists", path, key)
	}
	return putJSON(tx, path, key, kind, v)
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

// Archived reports whether record r of incarnation inc or a later one is
// archived.
func (l *LocalTx) Archived(r string, inc uint64) bool {
	archive := l.tx.Bucket([]byte("archive"))
	c := archive.Cursor()
	for k, _ := c.Seek(binary.BigEndian.AppendUint64(nil, inc)); k != nil; k, _ = c.Next() {
		if archive.Bucket(k).Bucket([]byte(r)) != nil {
			return true
		}
	}
	return false
}

// ArchivedEpochs returns the last epoch of each block in r's archived
// records.
func (l *LocalTx) ArchivedEpochs(r string) (map[ids.EpochID]Epoch, error) {
	out := map[ids.EpochID]Epoch{}
	err := l.tx.Bucket([]byte("archive")).ForEachBucket(func(inc []byte) error {
		rec := [][]byte{[]byte("archive"), inc, []byte(r)}
		blocks, err := blocksAt(l.tx, rec)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			var e Epoch
			ok, err := getJSON(l.tx, append(rec[:3:3], []byte("epochs")), b.Epoch[:], KindEpoch, &e)
			if err != nil {
				return err
			}
			if ok {
				out[b.Epoch] = e
			}
		}
		return nil
	})
	return out, err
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
