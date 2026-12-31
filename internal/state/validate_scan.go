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
	"maps"
	"slices"

	bolt "go.etcd.io/bbolt"
)

// checkSchemaAndOwner is verification step 3. It stores the schemas in
// r, then sets r's verdict: Unreadable for a schema this binary does not
// support or would migrate past a transitional release, and Foreign for
// another machine's database. Nothing else is read before them.
func checkSchemaAndOwner(tx *bolt.Tx, machine string, r *Report) error {
	schema, err := metaValue(tx, "schema")
	if err != nil {
		return err
	}
	r.Schema = binary.BigEndian.Uint32(schema)
	// Other errors of a key the scan reads again leave the schema unknown.
	w, err := metaValue(tx, "writerMaxSchema")
	var ve *ValueError
	switch {
	case err == nil:
		r.WriterMaxSchema = binary.BigEndian.Uint32(w)
	case !errors.As(err, &ve) || errors.Is(err, errCRC):
		return err
	}
	if !slices.Contains(SupportedSchemas, r.Schema) {
		r.Verdict, r.Evidence = Unreadable, fmt.Sprintf("schema %d, this binary reads %v", r.Schema, SupportedSchemas)
		return nil
	}
	// The scan has yet to judge a writerMaxSchema that was not read.
	if err == nil && skipsTransition(r.Schema, r.WriterMaxSchema) {
		r.Verdict = Unreadable
		r.Evidence = fmt.Sprintf("schema %d, last written by a binary that reads up to %d: a migration to %d skips a transitional release", r.Schema, r.WriterMaxSchema, TargetSchema)
		return nil
	}
	if _, err := metaValue(tx, "productUUID"); err != nil {
		return err
	}
	var pu productUUID
	k := []byte("productUUID")
	if err := openJSON(metaPath, k, getValue(tx, metaPath, k), KindProductUUID, &pu); err != nil {
		return err
	}
	if pu.ProductUUID != machine {
		r.Verdict, r.Evidence = Foreign, fmt.Sprintf("product UUID %s, this machine's is %s", pu.ProductUUID, machine)
	}
	return nil
}

// metaValue opens meta/key and returns its payload. A crc32c mismatch is
// read and summed again, as in the scan.
func metaValue(tx *bolt.Tx, key string) ([]byte, error) {
	v := getValue(tx, metaPath, []byte(key))
	_, payload, err := Open(metaPath, []byte(key), v)
	if errors.Is(err, errCRC) {
		return nil, rechecked(tx, metaPath, []byte(key), v, err)
	}
	return payload, err
}

// scan is verification step 4: it opens every value, checks that each
// bucket is one the format has and that meta holds its keys, and then
// checks the counts and each record's epochs against its claimepochs.
// *at is the path it reads, for a panic.
func scan(tx *bolt.Tx, at *[][]byte) error {
	var walk func(b *bolt.Bucket, path [][]byte) error
	walk = func(b *bolt.Bucket, path [][]byte) error {
		return b.ForEach(func(k, v []byte) error {
			*at = append(path[:len(path):len(path)], bytes.Clone(k))
			if v != nil {
				return openScanned(tx, path, k, v)
			}
			if !bucketAllowed(*at) {
				return &ValueError{Corrupt, *at, "no bucket belongs here"}
			}
			return walk(b.Bucket(k), *at)
		})
	}
	var roots []string
	if err := tx.ForEach(func(name []byte, b *bolt.Bucket) error {
		roots = append(roots, string(name))
		*at = [][]byte{bytes.Clone(name)}
		if !bucketAllowed(*at) {
			return &ValueError{Corrupt, *at, "no bucket belongs here"}
		}
		return walk(b, *at)
	}); err != nil {
		return err
	}
	if !slices.Equal(roots, slices.Sorted(slices.Values(rootBuckets))) {
		return &ValueError{Corrupt, nil, fmt.Sprintf("root buckets %q", roots)}
	}
	if n := keys(tx.Bucket(metaPath[0])); n != uint64(len(metaKinds)) {
		return &ValueError{Corrupt, metaPath, fmt.Sprintf("%d keys, schema %d has %v", n, TargetSchema, slices.Sorted(maps.Keys(metaKinds)))}
	}
	if err := verifyCounts(tx); err != nil {
		return err
	}
	// Before schema 3 a record has no claimepochs.
	schema, err := metaValue(tx, "schema")
	if err != nil || binary.BigEndian.Uint32(schema) < 3 {
		return err
	}
	return forEachRecord(tx, func(rec [][]byte) error { return verifyClaimEpochs(tx, rec) })
}

// verifyClaimEpochs checks that each epoch of the record at rec has the
// claimepochs key of its claim, and that there is no other key. A record
// that fails contradicts itself: Corrupt.
func verifyClaimEpochs(tx *bolt.Tx, rec [][]byte) error {
	epochs := append(rec[:len(rec):len(rec)], []byte("epochs"))
	index := append(rec[:len(rec):len(rec)], []byte("claimepochs"))
	var n uint64
	if b := bucketAt(tx, epochs); b != nil {
		err := b.ForEach(func(k, raw []byte) error {
			var e Epoch
			if err := openJSON(epochs, k, raw, KindEpoch, &e); err != nil {
				return err
			}
			key, err := UIDKey(e.ClaimUID)
			if err != nil {
				return err
			}
			if getValue(tx, index, append(key, k...)) == nil {
				return &ValueError{Corrupt, append(epochs, k), "no claimepochs key of its claim " + e.ClaimUID}
			}
			n++
			return nil
		})
		if err != nil {
			return err
		}
	}
	if have := keys(bucketAt(tx, index)); have != n {
		return &ValueError{Corrupt, index, fmt.Sprintf("%d keys, the record's %d epochs have one each", have, n)}
	}
	return nil
}

// openScanned opens v at key in path, with rechecked.
func openScanned(tx *bolt.Tx, path [][]byte, key, v []byte) error {
	_, _, err := OpenAny(path, key, v)
	return rechecked(tx, path, key, v, err)
}

// rechecked is err, the error of opening v at key in path. A stored
// crc32c that does not match is read and summed again before it counts
// as Corrupt; when that cannot be done, the value was not checked and the
// error is no ValueError.
func rechecked(tx *bolt.Tx, path [][]byte, key, v []byte, err error) error {
	if !errors.Is(err, errCRC) {
		return err
	}
	cause, rerr := recheck(tx, path, key, v)
	switch {
	case rerr != nil:
		return fmt.Errorf("%v; reading or summing it again failed: %v", err, rerr)
	case cause == "":
		return err
	}
	return &excludedError{cause, err}
}

// excludedError is a crc32c mismatch that reading or summing again did
// not confirm: the host, not the bytes, is suspect.
type excludedError struct {
	cause string
	err   error
}

func (e *excludedError) Error() string { return fmt.Sprintf("%v; excluded, %s", e.err, e.cause) }

// bucketAllowed reports whether the format has a bucket at path.
// archive/<incarnation>/<record> holds what rec/<record> holds.
func bucketAllowed(path [][]byte) bool {
	if len(path) >= 3 && string(path[0]) == "archive" {
		path = append([][]byte{[]byte("rec")}, path[2:]...)
	}
	switch len(path) {
	case 1:
		return slices.Contains(rootBuckets, string(path[0]))
	case 2:
		return string(path[0]) == "rec" || string(path[0]) == "archive"
	case 3:
		return string(path[0]) == "rec" && (string(path[2]) == "wid" || slices.Contains(recordBuckets, string(path[2])))
	}
	return false
}
