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
	"fmt"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
)

// The writeID history of a record is in chunks: each key is the sequence
// number its chunk starts at, each value up to WIDChunk random halves in
// order. A chunk starts at any number, as after a transfer the numbers go
// on, so a chunk is found by its start, never by dividing by N.

// AppendWriteID adds w, whose sequence number must be the record's next,
// to the history of record r. The last chunk is checked before it is
// extended and resealed; a full one starts a new chunk.
func (l *LocalTx) AppendWriteID(r string, w ids.WriteID) error {
	rec := bs("rec", r)
	g, err := readGen(l.tx, rec)
	if err != nil {
		return err
	}
	if w.Seq() != g.NextSeq {
		return fmt.Errorf("writeID %d of %s, want %d", w.Seq(), r, g.NextSeq)
	}
	path := append(rec, []byte("wid"))
	b, err := bucketAt(l.tx, rec).CreateBucketIfNotExists(path[2])
	if err != nil {
		return err
	}
	// Chunk keys only grow, so pages can be full.
	b.FillPercent = 1.0
	start, chunk := w.Seq(), []byte(nil)
	if k, v := b.Cursor().Last(); k != nil {
		_, payload, err := Open(path, k, v)
		if err != nil {
			return err
		}
		last := binary.BigEndian.Uint64(k)
		if end := last + uint64(len(payload)/8); end != w.Seq() {
			return &ValueError{Corrupt, append(path, bytes.Clone(k)), fmt.Sprintf("last chunk ends at %d, not %d", end, w.Seq())}
		}
		if len(payload) < 8*WIDChunk {
			start, chunk = last, bytes.Clone(payload)
		}
	}
	key := binary.BigEndian.AppendUint64(nil, start)
	if err := put(l.tx, path, key, Seal(path, key, Header{KindWID, payloadV1, Binary}, append(chunk, w[8:]...))); err != nil {
		return err
	}
	if err := fault.Point(fault.WIDAfterChunkReseal); err != nil {
		return err
	}
	g.NextSeq++
	return putJSON(l.tx, rec, genKey, KindGen, &g)
}

// InHistory reports whether w is in the writeID history of record r, or
// of its archived incarnations from the newest down: its sequence number
// is there with the same random half.
func (l *LocalTx) InHistory(r string, w ids.WriteID) (bool, error) {
	paths := [][][]byte{bs("rec", r, "wid")}
	if a := l.tx.Bucket([]byte("archive")); a != nil {
		c := a.Cursor()
		for inc, _ := c.Last(); inc != nil; inc, _ = c.Prev() {
			paths = append(paths, [][]byte{[]byte("archive"), bytes.Clone(inc), []byte(r), []byte("wid")})
		}
	}
	for _, p := range paths {
		random, found, err := lookup(l.tx, p, w.Seq())
		if err != nil || found {
			return found && bytes.Equal(random[:], w[8:]), err
		}
	}
	return false, nil
}

// lookup returns the random half of seq in the history at path. Seek
// gives the first chunk starting at or after seq, or nil past the last,
// so unless it starts at seq the chunk to search is the one before.
func lookup(tx *bolt.Tx, path [][]byte, seq uint64) ([8]byte, bool, error) {
	var random [8]byte
	b := bucketAt(tx, path)
	if b == nil {
		return random, false, nil
	}
	c := b.Cursor()
	want := binary.BigEndian.AppendUint64(nil, seq)
	k, v := c.Seek(want)
	switch {
	case k == nil:
		k, v = c.Last()
	case !bytes.Equal(k, want):
		k, v = c.Prev()
	}
	if k == nil {
		return random, false, nil
	}
	_, payload, err := Open(path, k, v)
	if err != nil {
		return random, false, err
	}
	i := seq - binary.BigEndian.Uint64(k)
	if i >= uint64(len(payload)/8) {
		return random, false, nil
	}
	copy(random[:], payload[8*i:])
	return random, true, nil
}

// verifyWID checks that the chunks of the record at rec follow each other
// from its gen's first sequence number to its next one.
func verifyWID(tx *bolt.Tx, rec [][]byte, g Gen) error {
	next := g.FirstSeq
	if b := bucketAt(tx, append(rec[:len(rec):len(rec)], []byte("wid"))); b != nil {
		if err := b.ForEach(func(k, v []byte) error {
			if len(k) != 8 || binary.BigEndian.Uint64(k) != next {
				return fmt.Errorf("chunk at %x, want %d", k, next)
			}
			next += uint64(len(v)-EnvelopeLen) / 8
			return nil
		}); err != nil {
			return &ValueError{Corrupt, append(rec, []byte("wid")), err.Error()}
		}
	}
	if next != g.NextSeq {
		return &ValueError{Corrupt, append(rec, []byte("wid")), fmt.Sprintf("chunks end at %d, gen at %d", next, g.NextSeq)}
	}
	return nil
}
