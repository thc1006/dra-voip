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
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// files maps each name in dir to its bytes.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range es {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out[e.Name()] = string(b)
	}
	return out
}

func TestRefusal(t *testing.T) {
	path, b := scenarioFile(t)
	newer := edited(t, path, b, func(tx *bolt.Tx) error {
		k := []byte("schema")
		return tx.Bucket(metaPath[0]).Put(k, Seal(metaPath, k, Header{KindSchema, 1, Binary}, binary.BigEndian.AppendUint32(nil, 4)))
	})
	big := bytes16K(t)
	for _, tc := range []struct {
		name  string
		bytes []byte
		uuid  string
		eio   bool
		want  []string
	}{
		{"newer schema", newer, testMeta.ProductUUID, false, []string{"unreadable", "stored schema 4, writer max schema 3", "reads schemas [1 2 3]", "upgrade to a release that reads schema 4"}},
		{"16 KiB pages", big, testMeta.ProductUUID, false, []string{"unreadable", "page size 16384", "go back to the release"}},
		{"foreign", b, "00000000-0000-4000-8000-000000000001", false, []string{"foreign", "stored schema 3", "archive-unreadable"}},
		{"incomplete", b, testMeta.ProductUUID, true, []string{"incomplete", "input/output error", "archive-unreadable"}},
	} {
		if err := os.WriteFile(path, tc.bytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if tc.eio {
			readAt = func(*os.File, []byte, int64) (int, error) { return 0, syscall.EIO }
		}
		msg := verifyFile(path, tc.uuid, 0).Refusal()
		readAt = (*os.File).ReadAt
		for _, w := range tc.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: %q lacks %q", tc.name, msg, w)
			}
		}
	}

	// A refusing verification writes nothing in the state directory.
	dir := filepath.Dir(path)
	if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := files(t, dir)
	for _, uuid := range []string{testMeta.ProductUUID, "00000000-0000-4000-8000-000000000001"} {
		Verify(context.Background(), filepath.Join(dir, DBName), uuid, 0)
	}
	if after := files(t, dir); !reflect.DeepEqual(before, after) {
		t.Error("verifying changed the state directory")
	}

	// A fault in the scan, after step 3, keeps the stored schemas.
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := checksum
	t.Cleanup(func() { checksum = sum })
	checksum = func(path [][]byte, key, body []byte) uint32 {
		if string(path[0]) == "markers" {
			panic(fakeFault{})
		}
		return sum(path, key, body)
	}
	if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != Incomplete || r.Schema != 3 || r.WriterMaxSchema != 3 {
		t.Errorf("a fault in the scan: %+v, want incomplete with schemas 3", r)
	}
}

// TestRefusalWay checks the way out that a refusal names for an unreadable
// database: a newer release's, one past a transitional release, one of a
// newer file format, one of a schema this binary reads, and a corrupt one.
func TestRefusalWay(t *testing.T) {
	defer func(f uint32) { firstReleaseSchema = f }(firstReleaseSchema)
	firstReleaseSchema = 2
	for _, tc := range []struct {
		name string
		r    Report
		want string
	}{
		{"newer schema", Report{Verdict: Unreadable, Schema: 4, WriterMaxSchema: 4}, "upgrade to a release that reads schema 4"},
		{"skips a transitional release", Report{Verdict: Unreadable, Schema: 2, WriterMaxSchema: 2}, "helm rollback first, then install the transitional release"},
		{"newer file format", Report{Verdict: Unreadable}, "go back to the release that wrote the file"},
		{"unreadable at a schema it reads", Report{Verdict: Unreadable, Schema: 3, WriterMaxSchema: 3}, "; run `dra-voip-node state archive-unreadable`"},
		{"corrupt at a newer schema", Report{Verdict: Corrupt, Schema: 4, WriterMaxSchema: 4}, "; run `dra-voip-node state archive-unreadable`"},
	} {
		if got := tc.r.Refusal(); !strings.Contains(got, tc.want) {
			t.Errorf("%s: Refusal() = %q, want it to contain %q", tc.name, got, tc.want)
		}
	}
}

// fakeFault is a recovered memory fault, as SetPanicOnFault makes one.
type fakeFault struct{}

func (fakeFault) Error() string { return "fake fault" }
func (fakeFault) Addr() uintptr { return 0x1000 }
func (fakeFault) RuntimeError() {}
