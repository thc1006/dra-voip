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
	"errors"
	"fmt"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

// OpenDB opens the state database, which must be a regular file of this
// user with mode 0600. bbolt holds a flock on the open file until Close;
// it guards that file only, not the node. A page size other than 4096 is
// Unreadable.
func OpenDB(path string) (*bolt.DB, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: OpenTimeout, OpenFile: openOwned})
	if errors.Is(err, bolterrors.ErrTimeout) {
		return nil, fmt.Errorf("did not get the flock on %s within %v: %w", path, OpenTimeout, err)
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if ps := db.Info().PageSize; ps != 4096 {
		return nil, errors.Join(&ValueError{Unreadable, nil, fmt.Sprintf("%s has page size %d, not 4096", path, ps)}, db.Close())
	}
	return db, nil
}
