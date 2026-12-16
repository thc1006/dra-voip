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
	"errors"
	"slices"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

// TargetSchema is the schema this binary creates and migrates to.
const TargetSchema = 3

// SupportedSchemas are the schemas this binary reads. It writes only
// TargetSchema, to which Migrate brings the others.
var SupportedSchemas = []uint32{1, 2, 3}

// MaxSupportedSchema is what this binary writes to meta/writerMaxSchema.
func MaxSupportedSchema() uint32 { return slices.Max(SupportedSchemas) }

// firstReleaseSchema is the first tagged release's schema, or the target.
var firstReleaseSchema uint32 = 3

// skipsTransition reports whether the migration of a database of schema,
// whose last writer read up to writerMax, skips a transitional release:
// every release that migrates to a schema follows one that reads it.
func skipsTransition(schema, writerMax uint32) bool {
	return schema < TargetSchema && writerMax < TargetSchema && TargetSchema > firstReleaseSchema
}

// versionAllowed reports whether the supported schemas allow payload
// version v: version 1 for every kind. Schema 2 only adds fields tagged
// added, and schema 3 the claimepochs bucket of a record with its count.
// The meta keys of all are those of metaKinds.
func versionAllowed(v uint16) bool { return v == payloadV1 }

// Migrate brings db to TargetSchema and sets meta/writerMaxSchema to
// what this binary reads, in one transaction, the first write of a start.
// A database that has both is not written.
func Migrate(db *bolt.DB, boottime int64) error {
	var m Meta
	err := db.View(func(tx *bolt.Tx) (err error) { m, err = readMeta(tx); return err })
	if err != nil || m.Schema >= TargetSchema && m.WriterMaxSchema == MaxSupportedSchema() {
		return err
	}
	err = Update(db, func(l *LocalTx) error {
		if m.Schema < 2 {
			if err := toSchema2(l.tx, boottime); err != nil {
				return err
			}
		}
		if m.Schema < 3 {
			if err := toSchema3(l.tx); err != nil {
				return err
			}
		}
		m, err := readMeta(l.tx)
		if err != nil {
			return err
		}
		m.Schema, m.WriterMaxSchema = max(m.Schema, TargetSchema), MaxSupportedSchema()
		return putMeta(l.tx, m)
	})
	// The caller reads the error after it closed db.
	var ve *ValueError
	if errors.As(err, &ve) && ve.Path != nil {
		ve.Path = detached(ve.Path)
	}
	return err
}

// toSchema2 is the step from schema 1. Every epoch gets protocol 1, and
// one whose block serves it is confirmed, since only ConfirmStart moved a
// block to Serving. Its confirm gets boottime, this start's
// CLOCK_BOOTTIME: the confirm was then or earlier, in this boot or one
// before, so a wait counted from it is never shorter. Every epoch and
// block is written whole.
func toSchema2(tx *bolt.Tx, boottime int64) error {
	return forEachRecord(tx, func(rec [][]byte) error {
		blocks := append(rec[:len(rec):len(rec)], []byte("blocks"))
		epochs := append(rec[:len(rec):len(rec)], []byte("epochs"))
		serving := map[ids.EpochID]bool{}
		err := rewrite(tx, blocks, KindBlock, func(_ []byte, b *BlockRecord) {
			if b.State == "Serving" {
				serving[b.Epoch] = true
			}
		})
		if err != nil {
			return err
		}
		return rewrite(tx, epochs, KindEpoch, func(k []byte, e *Epoch) {
			e.Proto, e.Confirmed = 1, serving[ids.EpochID(k)]
			if e.Confirmed {
				e.ConfirmedBoottime = boottime
			}
		})
	})
}

// toSchema3 is the step from schema 2. It writes the claimepochs key of
// every epoch, each decoded first, and every gen with their count, and
// fails on a record that then holds any other key.
func toSchema3(tx *bolt.Tx) error {
	return forEachRecord(tx, func(rec [][]byte) error {
		path := append(rec[:len(rec):len(rec)], []byte("epochs"))
		claims := map[ids.EpochID]string{}
		if b := bucketAt(tx, path); b != nil {
			err := b.ForEach(func(k, raw []byte) error {
				var e Epoch
				if err := openJSON(path, k, raw, KindEpoch, &e); err != nil {
					return err
				}
				claims[ids.EpochID(k)] = e.ClaimUID
				return nil
			})
			if err != nil {
				return err
			}
		}
		for id, uid := range claims {
			if err := indexEpoch(tx, rec, uid, id); err != nil {
				return err
			}
		}
		g, err := readGen(tx, rec)
		if err != nil {
			return err
		}
		g.Counts.ClaimEpochs = uint64(len(claims))
		if err := putJSON(tx, rec, genKey, KindGen, &g); err != nil {
			return err
		}
		return verifyClaimEpochs(tx, rec)
	})
}

// rewrite decodes every value of the bucket at path, then lets f change
// each and writes it back.
func rewrite[T any](tx *bolt.Tx, path [][]byte, kind Kind, f func(key []byte, v *T)) error {
	var keys [][]byte
	var vs []T
	if b := bucketAt(tx, path); b != nil {
		err := b.ForEach(func(k, raw []byte) error {
			var v T
			err := openJSON(path, k, raw, kind, &v)
			keys, vs = append(keys, bytes.Clone(k)), append(vs, v)
			return err
		})
		if err != nil {
			return err
		}
	}
	for i, k := range keys {
		f(k, &vs[i])
		if err := putJSON(tx, path, k, kind, &vs[i]); err != nil {
			return err
		}
	}
	return nil
}
