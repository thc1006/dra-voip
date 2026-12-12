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
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestInspect(t *testing.T) {
	dir := t.TempDir()
	if err := newDB(dir, testMeta.ProductUUID, &testMarker); err != nil {
		t.Fatal(err)
	}
	marked := filepath.Join(dir, NewDBName)
	plain, b := created(t)
	used, _ := scenarioFile(t)
	newer := filepath.Join(t.TempDir(), DBName)
	edited(t, newer, b, func(tx *bolt.Tx) error {
		m, err := readMeta(tx)
		m.Schema = 3
		return errors.Join(err, putMeta(tx, m))
	})
	empty := filepath.Join(t.TempDir(), NewDBName)
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		verdict    Verdict
		fresh      bool
		marker     *Marker
	}{
		{"fresh with a marker", marked, 0, true, &testMarker},
		{"fresh", plain, 0, true, nil},
		{"in use", used, 0, false, nil},
		{"newer schema", newer, Unreadable, false, nil},
		{"empty", empty, Corrupt, false, nil},
	} {
		r := Inspect(context.Background(), tc.path)
		if r.Verdict != tc.verdict || r.Fresh != tc.fresh || (r.Marker == nil) != (tc.marker == nil) || r.Marker != nil && *r.Marker != *tc.marker {
			t.Errorf("%s: %+v, want verdict %v, fresh %t, marker %+v", tc.name, r, tc.verdict, tc.fresh, tc.marker)
		}
	}
}
