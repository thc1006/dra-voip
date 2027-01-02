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
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Gen is rec/<r>/gen: the record's incarnation and generations, the
// writeID sequence numbers its history spans, and its bucket counts.
type Gen struct {
	Incarnation uint64       `json:"incarnation"`
	LocalGen    uint64       `json:"localGen"`
	AckedGen    uint64       `json:"ackedGen"`
	FirstSeq    uint64       `json:"firstSeq"`
	NextSeq     uint64       `json:"nextSeq"`
	Counts      RecordCounts `json:"counts"`
}

func (g *Gen) checkFields() error {
	if g.Incarnation == 0 || g.AckedGen > g.LocalGen || g.FirstSeq > g.NextSeq {
		return fmt.Errorf("gen %+v", *g)
	}
	return nil
}

// RecordCounts are the direct keys of a record's buckets. wid has none:
// its chunks follow from the writeID sequence numbers. A gen written
// before schema 3 has no claimEpochs.
type RecordCounts struct {
	Blocks    uint64 `json:"blocks"`
	Intents   uint64 `json:"intents"`
	Attempts  uint64 `json:"attempts"`
	Abandoned uint64 `json:"abandoned"`
	Epochs    uint64 `json:"epochs"`
	Events    uint64 `json:"events"`
	Sync      uint64 `json:"sync"`
	Files     uint64 `json:"files"`
	// The keys of claimepochs, which finds a claim's epochs by its UID.
	ClaimEpochs uint64 `json:"claimEpochs" added:"true"`
}

func (c *RecordCounts) of(bucket string) *uint64 {
	return map[string]*uint64{
		"blocks": &c.Blocks, "intents": &c.Intents, "attempts": &c.Attempts, "abandoned": &c.Abandoned,
		"epochs": &c.Epochs, "events": &c.Events, "sync": &c.Sync, "files": &c.Files, "claimepochs": &c.ClaimEpochs,
	}[bucket]
}

var recordBuckets = []string{"blocks", "intents", "attempts", "abandoned", "epochs", "events", "sync", "files", "claimepochs"}

// BlockStates are the states of a block.
var BlockStates = []string{"Available", "Prepared", "Starting", "Serving", "Draining", "Cleaning", "Cooling", "Quarantined", "Retired"}

// BlockRecord is a block of a record, keyed by its device name: its
// canonical bytes one line each, its state and holder, and what the
// node needs to rebuild and check its files.
type BlockRecord struct {
	Def            []string    `json:"def" max:"80"`
	State          string      `json:"state" max:"16"`
	ClaimUID       string      `json:"claimUID" max:"36"`
	PodUID         string      `json:"podUID" max:"36"`
	RetiredFrom    string      `json:"retiredFrom" max:"16"`
	RetiredClean   bool        `json:"retiredClean"`
	Epoch          ids.EpochID `json:"epoch"`
	CDIID          string      `json:"cdiID" max:"128"`
	EndpointSHA256 string      `json:"endpointSHA256" max:"64"`
	CDISHA256      string      `json:"cdiSHA256" max:"64"`
	StateBootID    string      `json:"stateBootID" max:"36"`
	StateBoottime  int64       `json:"stateBoottime"` // CLOCK_BOOTTIME ns on entering State
	CoolingBase    uint64      `json:"coolingBase"`   // inbound media packets at the start of the quiet window or Cooling
	// The nftables handles of the table and counter CoolingBase was read
	// from, 0 for a base that was not read.
	CoolingTable   uint64 `json:"coolingTable" added:"true"`
	CoolingCounter uint64 `json:"coolingCounter" added:"true"`
	// The boot and CLOCK_BOOTTIME of the read that started the quiet window
	// of a Cleaning block, kept in CoolingBase, "" for no window; and the
	// CLOCK_MONOTONIC of that boot before which the window does not end.
	QuietBootID   string `json:"quietBootID" max:"36" added:"true"`
	QuietBoottime int64  `json:"quietBoottime" added:"true"`
	QuietFloor    int64  `json:"quietFloor" added:"true"`
	// Retired by the record while a row that isolates applied: the block
	// does not retire clean, is not granted again, and no new start is
	// authorized on it.
	Untrusted bool `json:"untrusted" added:"true"`
}

func (b *BlockRecord) def() []byte { return []byte(strings.Join(b.Def, "\n") + "\n") }

func (b *BlockRecord) checkFields() error {
	switch {
	case len(b.Def) != 9 || b.Def[0] != endpoint.SchemaLine:
		return errors.New("def is not nine lines of " + endpoint.SchemaLine)
	case !slices.Contains(BlockStates, b.State):
		return fmt.Errorf("state %q", b.State)
	case b.State == "Retired" && !slices.Contains([]string{"Available", "Cooling", "Quarantined"}, b.RetiredFrom):
		return fmt.Errorf("retired from %q", b.RetiredFrom)
	case b.State != "Retired" && b.RetiredFrom != "":
		return fmt.Errorf("%s with retiredFrom %q", b.State, b.RetiredFrom)
	case b.EndpointSHA256 != "" && !hex64(b.EndpointSHA256), b.CDISHA256 != "" && !hex64(b.CDISHA256):
		return errors.New("a SHA-256 is not 64 lowercase hex digits")
	}
	for field, s := range map[string]string{"claimUID": b.ClaimUID, "podUID": b.PodUID, "quietBootID": b.QuietBootID} {
		if s != "" {
			if err := lowerUUID(field, s); err != nil {
				return err
			}
		}
	}
	return lowerUUID("stateBootID", b.StateBootID)
}

// LocalTx is one local transaction. A write goes only through a method
// that reads, changes and writes inside it, never from a value read in
// another transaction.
type LocalTx struct{ tx *bolt.Tx }

// View runs f in one read-only transaction of db, which writes nothing.
func View(db *bolt.DB, f func(*LocalTx) error) error {
	return db.View(func(tx *bolt.Tx) error {
		err := f(&LocalTx{tx})
		detach(err)
		return err
	})
}

var genKey = []byte("gen")

// CreateRecord stores a new record r, <realm>.<localIP>, with gen g.
func (l *LocalTx) CreateRecord(r string, g Gen) error {
	if !RecordName(r) {
		return fmt.Errorf("record name %q", r)
	}
	if getValue(l.tx, bs("rec", r), genKey) != nil {
		return fmt.Errorf("record %s exists", r)
	}
	g.Counts = RecordCounts{}
	return putJSON(l.tx, bs("rec", r), genKey, KindGen, &g)
}

// Gen reads the gen of record r.
func (l *LocalTx) Gen(r string) (Gen, error) { return readGen(l.tx, bs("rec", r)) }

// Records returns the names of the live records in name order.
func (l *LocalTx) Records() []string {
	var out []string
	_ = l.tx.Bucket([]byte("rec")).ForEach(func(k, _ []byte) error {
		out = append(out, string(k))
		return nil
	})
	return out
}

// ChangeGen reads the gen of record r, lets f change it, and writes it.
// The incarnation, the writeID numbers and the counts stay the store's own.
func (l *LocalTx) ChangeGen(r string, f func(*Gen) error) error {
	g, err := l.Gen(r)
	if err != nil {
		return err
	}
	kept := g
	if err := f(&g); err != nil {
		return err
	}
	g.Incarnation, g.FirstSeq, g.NextSeq, g.Counts = kept.Incarnation, kept.FirstSeq, kept.NextSeq, kept.Counts
	return putJSON(l.tx, bs("rec", r), genKey, KindGen, &g)
}

// SetIncarnation sets the incarnation of record r, which acked no
// generation and has no open intent, to inc.
func (l *LocalTx) SetIncarnation(r string, inc uint64) error {
	g, err := l.Gen(r)
	if err != nil {
		return err
	}
	if g.AckedGen > 0 {
		return fmt.Errorf("record %s acked generation %d as incarnation %d", r, g.AckedGen, g.Incarnation)
	}
	intents, err := l.Intents(r)
	if err != nil {
		return err
	}
	for _, in := range intents {
		if abandoned, err := l.Abandoned(r, in.TxnID); err != nil || !abandoned {
			return cmp.Or(err, fmt.Errorf("record %s has intent %v open", r, in.TxnID))
		}
	}
	g.Incarnation = inc
	return putJSON(l.tx, bs("rec", r), genKey, KindGen, &g)
}

// AddBlock stores a new block of record r under the name its def gives.
func (l *LocalTx) AddBlock(r string, b BlockRecord) error {
	path, key := bs("rec", r, "blocks"), []byte(endpoint.NameOf(b.def()))
	if getValue(l.tx, path, key) != nil {
		return fmt.Errorf("block %s exists", key)
	}
	return putJSON(l.tx, path, key, KindBlock, &b)
}

// Block reads block name of record r.
func (l *LocalTx) Block(r, name string) (BlockRecord, bool, error) {
	var b BlockRecord
	ok, err := getJSON(l.tx, bs("rec", r, "blocks"), []byte(name), KindBlock, &b)
	return b, ok, err
}

// NamedBlock is a block with its device name.
type NamedBlock struct {
	Name string
	BlockRecord
}

// Blocks returns every block of record r in name order. A value that does
// not open or decode fails the whole list.
func (l *LocalTx) Blocks(r string) ([]NamedBlock, error) { return blocksAt(l.tx, bs("rec", r)) }

// blocksAt is Blocks for the record at rec, which may be archived.
func blocksAt(tx *bolt.Tx, rec [][]byte) ([]NamedBlock, error) {
	path := append(rec[:len(rec):len(rec)], []byte("blocks"))
	b := bucketAt(tx, path)
	if b == nil {
		return nil, nil
	}
	var out []NamedBlock
	c := b.Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var blk BlockRecord
		if err := openJSON(path, k, v, KindBlock, &blk); err != nil {
			return nil, err
		}
		out = append(out, NamedBlock{string(k), blk})
	}
	return out, nil
}

// ChangeBlock reads block name of record r, lets f change it, and writes
// it. Its def cannot change: the name would no longer match.
func (l *LocalTx) ChangeBlock(r, name string, f func(*BlockRecord) error) error {
	b, ok, err := l.Block(r, name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no block %s in %s", name, r)
	}
	if err := f(&b); err != nil {
		return err
	}
	return putJSON(l.tx, bs("rec", r, "blocks"), []byte(name), KindBlock, &b)
}

func readGen(tx *bolt.Tx, rec [][]byte) (Gen, error) {
	var g Gen
	ok, err := getJSON(tx, rec, genKey, KindGen, &g)
	if err == nil && !ok {
		err = fmt.Errorf("no record at %q", rec)
	}
	return g, err
}

// counted adds delta to the gen count of a record's bucket at path.
func counted(tx *bolt.Tx, path [][]byte, delta int) error {
	rec, bucket := path[:len(path)-1], string(path[len(path)-1])
	g, err := readGen(tx, rec)
	if err != nil {
		return err
	}
	*g.Counts.of(bucket) += uint64(delta)
	return putJSON(tx, rec, genKey, KindGen, &g)
}

// verifyRecord compares the gen counts of the record at rec with its
// buckets.
func verifyRecord(tx *bolt.Tx, rec [][]byte) error {
	g, err := readGen(tx, rec)
	if _, ok := errors.AsType[*ValueError](err); ok {
		return err
	}
	if err != nil {
		return &ValueError{Corrupt, append(rec, genKey), err.Error()}
	}
	b := bucketAt(tx, rec)
	for _, name := range recordBuckets {
		if n := keys(b.Bucket([]byte(name))); n != *g.Counts.of(name) {
			return &ValueError{Corrupt, append(rec, []byte(name)), fmt.Sprintf("%d keys, gen counts %d", n, *g.Counts.of(name))}
		}
	}
	return verifyWID(tx, rec, g)
}
