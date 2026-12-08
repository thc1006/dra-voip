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
	"maps"
	"slices"

	bolt "go.etcd.io/bbolt"
)

// checkSchemaAndOwner is verification step 3. It stores the schemas in
// r, then sets r's verdict: Unreadable for a schema this binary does not
// support, and Foreign for another machine's database. Nothing else is
// read before them.
func checkSchemaAndOwner(tx *bolt.Tx, machine string, r *Report) error {
	schema, err := readMetaBinary(tx, "schema")
	if err != nil {
		return err
	}
	r.Schema = binary.BigEndian.Uint32(schema)
	if w, err := readMetaBinary(tx, "writerMaxSchema"); err == nil {
		r.WriterMaxSchema = binary.BigEndian.Uint32(w)
	}
	if !slices.Contains(SupportedSchemas, r.Schema) {
		r.Verdict, r.Evidence = Unreadable, fmt.Sprintf("schema %d, this binary reads %v", r.Schema, SupportedSchemas)
		return nil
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

// scan is verification step 4: it opens every value, checks that each
// bucket is one the format has and that meta holds its keys, and then
// checks the counts. *at is the path it reads, for a panic.
func scan(tx *bolt.Tx, at *[][]byte) error {
	var walk func(b *bolt.Bucket, path [][]byte) error
	walk = func(b *bolt.Bucket, path [][]byte) error {
		return b.ForEach(func(k, v []byte) error {
			*at = append(path[:len(path):len(path)], bytes.Clone(k))
			if v != nil {
				_, _, err := OpenAny(path, k, v)
				return err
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
	return verifyCounts(tx)
}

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
