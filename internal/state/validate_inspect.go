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
	"encoding/binary"
	"fmt"
	"slices"

	bolt "go.etcd.io/bbolt"
)

// inspectFile is the check of the file at path before a recovery. A
// page size, bbolt version or schema this binary does not read is
// Unreadable; any other failure means the file cannot be read. A file
// that reads is Fresh when it holds only the empty layout, meta and at
// most one marker, and every value checks.
func inspectFile(path string) Report {
	return readFile(path, 0, func(tx *bolt.Tx, r *Report, at *[][]byte) error {
		schema, err := metaValue(tx, "schema")
		if err != nil {
			return err
		}
		if r.Schema = binary.BigEndian.Uint32(schema); !slices.Contains(SupportedSchemas, r.Schema) {
			r.Verdict, r.Evidence = Unreadable, fmt.Sprintf("schema %d, this binary reads %v", r.Schema, SupportedSchemas)
			return nil
		}
		for _, name := range rootBuckets {
			n := keys(tx.Bucket([]byte(name)))
			if name != "meta" && n > 0 && (name != "markers" || n > 1) {
				return nil
			}
		}
		if err := scan(tx, at); err != nil {
			return err
		}
		r.Fresh = true
		if k, v := tx.Bucket([]byte("markers")).Cursor().First(); k != nil {
			r.Marker = new(Marker)
			return openJSON(bs("markers"), k, v, KindMarker, r.Marker)
		}
		return nil
	})
}
