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

import "fmt"

// RecordBudget is the room one record may take in state.db over three
// years (decision 20).
const RecordBudget = 300 << 20

// RecordBytes is the room record r takes in state.db: the pages bbolt
// allocated to its buckets, nested ones included. The node compares it
// with RecordBudget.
func (l *LocalTx) RecordBytes(r string) (int, error) {
	b := bucketAt(l.tx, bs("rec", r))
	if b == nil {
		return 0, fmt.Errorf("no record %s", r)
	}
	s := b.Stats()
	return s.BranchAlloc + s.LeafAlloc, nil
}
