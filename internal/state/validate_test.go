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
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// childEnv makes the test binary, run as `state verify`, end the way it
// names before or instead of verifying.
const childEnv = "STATE_TEST_CHILD"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "state" {
		os.Exit(testChild(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func testChild(args []string) int {
	switch os.Getenv(childEnv) {
	case "kill":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "hang":
		select {}
	case "oom":
		// A little more address space than the runtime holds now.
		_ = syscall.Setrlimit(syscall.RLIMIT_AS, &syscall.Rlimit{Cur: vmSize() + 64<<20, Max: vmSize() + 64<<20})
		b := make([]byte, 1<<30)
		return int(b[len(b)-1])
	case "two lines":
		fmt.Println(`{"verdict":0}`)
		fmt.Println(`{"verdict":0}`)
		return Verdict(0).ExitCode()
	case "wrong status":
		fmt.Println(`{"verdict":0}`)
		return 0
	case "no verdict":
		fmt.Println("killed")
		return Verdict(0).ExitCode()
	case "unknown verdict":
		fmt.Printf("{\"verdict\":%d}\n", Foreign+1)
		return (Foreign + 1).ExitCode()
	}
	return Command(args, os.Stdout, os.Stderr)
}

func vmSize() uint64 {
	b, _ := os.ReadFile("/proc/self/status")
	_, after, _ := bytes.Cut(b, []byte("VmSize:"))
	var kb uint64
	_, _ = fmt.Sscan(string(after), &kb)
	return kb << 10
}

// created makes a first database in a new directory and returns its path
// and bytes.
func created(t testing.TB) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	if err := CreateDB(dir, testMeta.ProductUUID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, DBName)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, b
}

// unchanged fails t unless path still holds want and its directory holds
// nothing else.
func unchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, want) {
		t.Errorf("%s changed: %v", path, err)
	}
	if es, err := os.ReadDir(filepath.Dir(path)); err != nil || len(es) != 1 {
		t.Errorf("%s holds %v: %v", filepath.Dir(path), es, err)
	}
}

func TestVerify(t *testing.T) {
	path, b := created(t)
	if r := Verify(context.Background(), path, testMeta.ProductUUID, 0); r.Verdict != 0 {
		t.Errorf("new database: %+v, want usable", r)
	}
	unchanged(t, path, b)

	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	k := make([]byte, 16)
	v := Seal(bs("boots"), k, Header{KindBoot, 1, Binary}, make([]byte, 24))
	mustUpdate(t, db, func(tx *bolt.Tx) error { return tx.Bucket([]byte("boots")).Put(k, v) })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	r := Verify(context.Background(), path, testMeta.ProductUUID, 0)
	if r.Verdict != Corrupt || string(bytes.Join(r.Path, []byte("/"))) != "meta/counts" {
		t.Errorf("a key meta/counts leaves out: %+v, want corrupt at meta/counts", r)
	}
	unchanged(t, path, b)
}

// A record's name in the report's path points into bbolt's map, which
// closes before the child writes the report.
func TestVerifyRecordPath(t *testing.T) {
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		if err := (&LocalTx{tx}).CreateRecord(testRecord, Gen{Incarnation: 1}); err != nil {
			return err
		}
		return tx.Bucket([]byte("rec")).Bucket([]byte(testRecord)).Delete([]byte("gen"))
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	r := Verify(context.Background(), path, testMeta.ProductUUID, 0)
	if r.Verdict != Corrupt || len(r.Path) < 2 || string(r.Path[1]) != testRecord {
		t.Errorf("a record without its gen: %+v, want corrupt at %s", r, testRecord)
	}
}

// A child that gives no verdict leaves the database as it was:
// Incomplete is never evidence against the bytes.
func TestVerifyIncomplete(t *testing.T) {
	for _, tc := range []struct {
		child, why string
		timeout    time.Duration
	}{
		{"kill", "signal: killed", time.Minute},
		// The race detector needs more address space than the runtime alone.
		{"oom", "out of memory|address space", time.Minute},
		{"hang", "deadline exceeded", 200 * time.Millisecond},
		{"two lines", "more than one line", time.Minute},
		{"wrong status", "exit status 0", time.Minute},
		{"no verdict", `no verdict in "killed`, time.Minute},
		{"unknown verdict", "no verdict in", time.Minute},
	} {
		t.Run(tc.child, func(t *testing.T) {
			path, b := created(t)
			t.Setenv(childEnv, tc.child)
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			if r := Verify(ctx, path, testMeta.ProductUUID, 0); r.Verdict != Incomplete || !slices.ContainsFunc(strings.Split(tc.why, "|"), func(w string) bool { return strings.Contains(r.Evidence, w) }) {
				t.Errorf("%+v, want incomplete for %q", r, tc.why)
			}
			unchanged(t, path, b)
		})
	}
}

// Read errors are Incomplete; files too short for a database and pages
// bbolt rejects are Corrupt.
func TestVerifyFile(t *testing.T) {
	path, b := created(t)
	junk := bytes.Clone(b)
	copy(junk[4*4096:5*4096], bytes.Repeat([]byte{0x5a}, 4096))
	for _, tc := range []struct {
		name  string
		bytes []byte
		want  Verdict
		why   string
	}{
		{"empty", nil, Corrupt, "0 bytes"},
		{"one page", b[:4096], Corrupt, "4096 bytes"},
		{"junk in a page", junk, Corrupt, "page 4 overflows"},
	} {
		if err := os.WriteFile(path, tc.bytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != tc.want || !strings.Contains(r.Evidence, tc.why) {
			t.Errorf("%s: %+v, want %v for %q", tc.name, r, tc.want, tc.why)
		}
	}

	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	readAt = func(f *os.File, p []byte, off int64) (int, error) { return 0, syscall.EIO }
	t.Cleanup(func() { readAt = (*os.File).ReadAt })
	if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != Incomplete || !strings.Contains(r.Evidence, "input/output error") {
		t.Errorf("EIO reading ahead: %+v, want incomplete", r)
	}
}

// A runtime error says something about the file only when bbolt raised
// it; one in the verifier's own code is no verdict, nor is a fault reading
// the file, also in bbolt.
func TestVerifyPanicSource(t *testing.T) {
	path, _ := created(t)
	for _, tc := range []struct {
		name  string
		check func(tx *bolt.Tx) error
		want  Verdict
	}{
		{"in bbolt", func(*bolt.Tx) error { return (*bolt.Bucket)(nil).Put(nil, nil) }, Corrupt},
		{"in the verifier", func(*bolt.Tx) error { i := len(rootBuckets); return errors.New(rootBuckets[i]) }, Incomplete},
		{"an assertion", func(*bolt.Tx) error { panic("page 3 already freed") }, Corrupt},
		{"a fault in the file", func(tx *bolt.Tx) error {
			return errors.Join(os.Truncate(path, 4096), tx.ForEach(func([]byte, *bolt.Bucket) error { return nil }))
		}, Incomplete}, // last, as it cuts the file
	} {
		r := readFile(path, 0, func(tx *bolt.Tx, _ *Report, _ *[][]byte) error { return tc.check(tx) })
		if r.Verdict != tc.want {
			t.Errorf("%s: %+v, want %v", tc.name, r, tc.want)
		}
	}
}
