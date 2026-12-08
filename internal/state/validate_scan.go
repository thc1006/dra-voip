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

// checkSchemaAndOwner is verification step 3: a schema this binary does
// not support is Unreadable, and another machine's database Foreign.
// Nothing else is read before them.
func checkSchemaAndOwner(tx *bolt.Tx, machine string) (Report, error) {
	schema, err := readMetaBinary(tx, "schema")
	if err != nil {
		return Report{}, err
	}
	if s := binary.BigEndian.Uint32(schema); !slices.Contains(SupportedSchemas, s) {
		return Report{Verdict: Unreadable, Evidence: fmt.Sprintf("schema %d, this binary reads %v", s, SupportedSchemas)}, nil
	}
	var pu productUUID
	k := []byte("productUUID")
	if err := openJSON(metaPath, k, getValue(tx, metaPath, k), KindProductUUID, &pu); err != nil {
		return Report{}, err
	}
	if pu.ProductUUID != machine {
		return Report{Verdict: Foreign, Evidence: fmt.Sprintf("product UUID %s, this machine's is %s", pu.ProductUUID, machine)}, nil
	}
	return Report{}, nil
}
