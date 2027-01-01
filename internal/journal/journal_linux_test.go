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

package journal

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	j, err := Create(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	if fi, err := os.Stat(path); err != nil || fi.Size() != 4096 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v, %v; want 4096 bytes, mode 0600", fi, err)
	}
	want := []Record{{Kind: Request, ID: "r1", CallID: "c1"}, {Kind: Unknown, ID: "r1"}, {Kind: Reply, ID: "r1", Result: "ok"}}
	if err := j.Reserve(len(want)); err != nil {
		t.Fatal(err)
	}
	for i := range want {
		if err := j.Append(want[i]); err != nil {
			t.Fatal(err)
		}
		want[i].Seq = uint64(i + 1)
	}
	if err := j.Sync(); err != nil {
		t.Fatal(err)
	}
	if got, err := Records(path); err != nil || !slices.Equal(got, want) {
		t.Errorf("journal holds %+v, %v; want %+v", got, err, want)
	}
	if err := j.Append(want[0]); err == nil {
		t.Error("append without a reservation")
	}
	if _, err := Create(path, 4096); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second Create: %v", err)
	}
}

// Create syncs the file, its magic written, and then its directory, and
// returns the error of either sync.
func TestCreateSyncs(t *testing.T) {
	old := fsync
	t.Cleanup(func() { fsync = old })
	path := filepath.Join(t.TempDir(), "j")
	want := []string{path, filepath.Dir(path)}
	for i := range want {
		var synced []string
		fsync = func(f *os.File) error {
			if b, _ := os.ReadFile(path); !bytes.HasPrefix(b, []byte(magic)) {
				t.Errorf("synced %s before the magic was written", f.Name())
			}
			synced = append(synced, f.Name())
			if len(synced) == i+1 {
				return unix.EIO
			}
			return nil
		}
		if _, err := Create(path, 4096); !errors.Is(err, unix.EIO) {
			t.Errorf("Create with sync %d failing = %v, want its error", i, err)
		}
		if !slices.Equal(synced, want[:i+1]) {
			t.Errorf("synced %q, want %q", synced, want[:i+1])
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// A signal that interrupts fallocate or fdatasync is no failure.
func TestInterrupted(t *testing.T) {
	allocates, syncs := 0, 0
	fallocate = func(fd int, mode uint32, off, size int64) error {
		if allocates++; allocates == 1 {
			return unix.EINTR
		}
		return unix.Fallocate(fd, mode, off, size)
	}
	fdatasync = func(fd int) error {
		if syncs++; syncs == 1 {
			return unix.EINTR
		}
		return unix.Fdatasync(fd)
	}
	t.Cleanup(func() { fallocate, fdatasync = unix.Fallocate, unix.Fdatasync })
	j, err := Create(filepath.Join(t.TempDir(), "j"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(j.Sync(), j.Close()); err != nil {
		t.Error(err)
	}
	if allocates != 2 || syncs != 2 {
		t.Errorf("%d fallocate and %d fdatasync calls, want 2 of each", allocates, syncs)
	}
}

// Stats count the Unknown records and the writes and syncs that succeeded.
func TestStats(t *testing.T) {
	j, err := Create(filepath.Join(t.TempDir(), "j"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	if err := j.Reserve(53); err != nil {
		t.Fatal(err)
	}
	for _, k := range []Kind{Request, Unknown, Reply} {
		if err := j.Append(Record{Kind: k, ID: "r1"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Sync(); err != nil {
		t.Fatal(err)
	}
	s := j.Stats()
	if s.Unknown != 1 || s.Writes != 3 || s.Syncs != 1 || s.WriteTime <= 0 || s.SyncTime <= 0 {
		t.Errorf("Stats() = %+v, want 1 Unknown, 3 writes, 1 sync, both times above 0", s)
	}
	// The times add up: with 50 more of each, the last alone is not above
	// all the ones before.
	for range 50 {
		last := j.Stats()
		if err := errors.Join(j.Append(Record{Kind: NotSent, ID: "r1"}), j.Sync()); err != nil {
			t.Fatal(err)
		}
		if s := j.Stats(); s.WriteTime <= last.WriteTime || s.SyncTime <= last.SyncTime {
			t.Fatalf("Stats() = %+v after %+v, want both times higher", s, last)
		}
	}
}

// A write or sync that fails counts as none and takes no time.
func TestStatsFailed(t *testing.T) {
	for name, do := range map[string]func(*Journal) error{
		"write": func(j *Journal) error { return j.Append(Record{Kind: Unknown, ID: "r1"}) },
		"sync":  (*Journal).Sync,
	} {
		j, err := Create(filepath.Join(t.TempDir(), "j"), 4096)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Reserve(1); err != nil {
			t.Fatal(err)
		}
		_ = j.f.Close()
		if err := do(j); err == nil || j.Stats() != (Stats{}) {
			t.Errorf("failed %s: %v, Stats() = %+v; want an error and none", name, err, j.Stats())
		}
	}
}

func TestOpenCalls(t *testing.T) {
	request := func(command, call string) Record { return Record{Kind: Request, Result: command, CallID: call} }
	reply := func(result, call string) Record { return Record{Kind: Reply, Result: result, CallID: call} }
	offer := []Record{request("offer", "c2"), reply("ok", "c2"), request("offer", "c1"), reply("ok", "c1")}
	warned := reply("ok", "c2")
	warned.Warning = true
	for _, c := range []struct {
		name string
		then []Record
		want []string
	}{
		{"offers", nil, []string{"c2", "c1"}},
		{"later offer", []Record{request("offer", "c2"), reply("ok", "c2")}, []string{"c2", "c1"}},
		{"offer refused", []Record{request("offer", "c3"), reply("error", "c3")}, []string{"c2", "c1", "c3"}},
		{"offer without a reply", []Record{request("offer", "c3"), {Kind: Unknown, CallID: "c3"}}, []string{"c2", "c1", "c3"}},
		{"delete accepted", []Record{request("delete", "c2"), reply("ok", "c2")}, []string{"c1"}},
		{"delete accepted late", []Record{request("delete", "c2"), {Kind: Unknown, CallID: "c2"}, reply("ok", "c2")}, []string{"c1"}},
		{"delete without a reply", []Record{request("delete", "c2"), {Kind: Unknown, CallID: "c2"}}, []string{"c2", "c1"}},
		{"delete with a warning", []Record{request("delete", "c2"), warned}, []string{"c2", "c1"}},
		{"delete refused", []Record{request("delete", "c2"), reply("error", "c2")}, []string{"c2", "c1"}},
		{"branch delete", []Record{request("branch delete", "c2"), reply("ok", "c2")}, []string{"c2", "c1"}},
		{"gone and dropped", []Record{{Kind: Gone, CallID: "c2"}, {Kind: Dropped, CallID: "c1"}}, nil},
		{"requests without a command", []Record{request("", "c3"), reply("ok", "c3")}, []string{"c2", "c1"}},
	} {
		path := filepath.Join(t.TempDir(), "j")
		j, err := Create(path, 1<<16)
		if err != nil {
			t.Fatal(err)
		}
		rs := slices.Concat(offer, c.then)
		if err := j.Reserve(len(rs)); err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if err := j.Append(r); err != nil {
				t.Fatal(err)
			}
		}
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
		if got, err := OpenCalls(path); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

// Calls reserve room for their records, but never the room kept for the
// epoch's termination and seal records.
func TestJournalReservations(t *testing.T) {
	dir := t.TempDir()
	if _, err := Create(filepath.Join(dir, "small"), int64(len(magic))+epochRoom-1); err == nil {
		t.Error("a journal without room for the epoch's records")
	}
	j, err := Create(filepath.Join(dir, "j"), int64(len(magic))+epochRoom+2*MaxRecord)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	for i, c := range []struct {
		reserve, release int
		want             error
	}{{2, 0, nil}, {1, 0, ErrFull}, {0, 1, nil}, {1, 0, nil}, {1, 0, ErrFull}} {
		j.Release(c.release)
		if err := j.Reserve(c.reserve); !errors.Is(err, c.want) {
			t.Errorf("step %d: reserve %d: %v, want %v", i, c.reserve, err, c.want)
		}
	}
	// Room used by a record of MaxRecord bytes stays used.
	if err := j.Append(Record{Kind: Request, ID: strings.Repeat("x", maxField), CallID: strings.Repeat("c", maxField),
		FromTag: strings.Repeat("f", maxField), ToTag: strings.Repeat("t", maxField), Result: strings.Repeat("r", maxField)}); err != nil {
		t.Fatal(err)
	}
	j.Release(1)
	if err := j.Reserve(2); !errors.Is(err, ErrFull) {
		t.Errorf("reserve 2 after a record: %v, want %v", err, ErrFull)
	}
	if err := j.Reserve(1); err != nil {
		t.Errorf("reserve 1 after a record: %v", err)
	}
}

// A journal full of the longest records still takes the epoch's last one,
// and its file does not grow.
func TestFullJournalEnds(t *testing.T) {
	long := strings.Repeat("x", maxField)
	size := int64(len(magic)) + 4*MaxRecord
	for name, end := range map[string]func(*Journal) error{
		"Seal":      func(j *Journal) error { _, err := j.Seal(long); return err },
		"Terminate": func(j *Journal) error { _, err := j.Terminate(long, long); return err },
	} {
		path := filepath.Join(t.TempDir(), "j")
		j, err := Create(path, size)
		if err != nil {
			t.Fatal(err)
		}
		records := 0
		for ; j.Reserve(1) == nil; records++ {
			if err := j.Append(Record{Kind: Request, ID: long, CallID: long, FromTag: long, ToTag: long, Result: long}); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(end(j), j.Close()); err != nil || records == 0 {
			t.Errorf("%s after %d records: %v", name, records, err)
		}
		if fi, err := os.Stat(path); err != nil || fi.Size() != size {
			t.Errorf("%s: file %v, %v; want %d bytes", name, fi, err, size)
		}
	}
}

// A torn last record is told apart from damage before the end: a record
// zeroed or numbered out of turn.
func TestRecordsDamage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	j, err := Create(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	r := Record{Kind: Request, ID: "r1", CallID: "c1", Digest: sha256.Sum256([]byte("d"))}
	if err := j.Reserve(3); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := j.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n := len(appendRecord(nil, r))
	second := good[len(magic)+n : len(magic)+2*n]
	for _, c := range []struct {
		name string
		edit func(b []byte)
		want int // records read
		torn bool
	}{
		{"whole", func([]byte) {}, 3, false},
		{"last torn", func(b []byte) { clear(b[len(magic)+2*n+n/2 : len(magic)+3*n]) }, 2, true},
		{"middle zeroed", func(b []byte) { clear(b[len(magic)+n : len(magic)+2*n]) }, 1, false},
		{"middle repeated", func(b []byte) { copy(b[len(magic)+2*n:], second) }, 2, false},
		{"format v1", func(b []byte) { copy(b, "dra-voip NGJ v1\n") }, 0, false},
	} {
		b := bytes.Clone(good)
		c.edit(b)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		rs, err := Records(path)
		damaged := c.want < 3
		if len(rs) != c.want || errors.Is(err, ErrTorn) != c.torn || (err != nil) != damaged {
			t.Errorf("%s: read %d records, %v; want %d, torn %v", c.name, len(rs), err, c.want, c.torn)
		}
		if seq, err := LastSeq(path); seq != uint64(c.want) || errors.Is(err, ErrTorn) != c.torn || (err != nil) != damaged {
			t.Errorf("%s: last sequence number %d, %v; want %d, torn %v", c.name, seq, err, c.want, c.torn)
		}
	}
}

// A damaged record is a torn last one only when no whole record follows,
// however long it is and also when the next one ends in zeros.
func TestDamageBeforeLast(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	for n := range maxField + 1 {
		long := strings.Repeat("x", n)
		b := appendRecord([]byte(magic), Record{Seq: 1, Kind: Request, ID: long, CallID: long, FromTag: long, ToTag: long, Result: long})
		second := len(b)
		b = append(appendRecord(b, Record{Seq: 2, Kind: TombstoneSet, CallID: "c1"}), make([]byte, 4096)...)
		for _, c := range []struct {
			start int
			torn  bool
		}{{len(magic), false}, {second, true}} {
			d := bytes.Clone(b)
			d[c.start+header] ^= 1
			if err := os.WriteFile(path, d, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Records(path); err == nil || errors.Is(err, ErrTorn) != c.torn {
				t.Errorf("fields of %d bytes, damage in the record at %d: %v, want torn %t", n, c.start, err, c.torn)
			}
		}
	}
}

// Damage in both of the last two records is no torn end when the first one
// has the largest size.
func TestDamageInLastTwo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	long := strings.Repeat("x", maxField)
	b := []byte(magic)
	for seq := range uint64(2) {
		start := len(b)
		b = appendRecord(b, Record{Seq: seq + 1, Kind: Request, ID: long, CallID: long, FromTag: long, ToTag: long, Result: long})
		b[start+header] ^= 1
	}
	if err := os.WriteFile(path, append(b, make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Records(path); err == nil || errors.Is(err, ErrTorn) {
		t.Errorf("Records: %v, want damage and no torn end", err)
	}
}

// A record is read only whole; a journal cut where a record's padding
// starts, or inside it, is torn.
func TestRecordCut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	long := strings.Repeat("x", maxField)
	for _, c := range []struct {
		r Record
		n int // bytes without padding
	}{
		{Record{Seq: 1, Kind: Request, ID: "r1", CallID: "c1"}, 59},
		{Record{Seq: 1, Kind: Request, ID: "x"}, 56},
		{Record{Seq: 1, Kind: Request, ID: "xy"}, 57},
		{Record{Seq: 1, Kind: Request, ID: long, CallID: long, FromTag: long, ToTag: long, Result: long}, 690},
	} {
		b := appendRecord(nil, c.r)
		if n := int(binary.BigEndian.Uint32(b)); n != c.n {
			t.Fatalf("%+v: %d bytes, want %d", c.r, n, c.n)
		}
		for cut := 1; cut <= len(b); cut++ {
			whole := cut == len(b)
			if _, _, err := readRecord(b[:cut]); (err != nil) == whole {
				t.Errorf("%d-byte record cut at %d of %d: readRecord error %v, want error %t", c.n, cut, len(b), err, !whole)
			}
			if cut < c.n {
				continue
			}
			if err := os.WriteFile(path, append([]byte(magic), b[:cut]...), 0o600); err != nil {
				t.Fatal(err)
			}
			want := ErrTorn
			if whole {
				want = nil
			}
			if _, err := Records(path); !errors.Is(err, want) {
				t.Errorf("%d-byte record cut at %d of %d: Records error %v, want %v", c.n, cut, len(b), err, want)
			}
		}
	}
}

// The seal takes the room kept for it, even when calls reserved the rest,
// and digests every record before it.
func TestSeal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	j, err := Create(path, int64(len(magic))+epochRoom+2*MaxRecord)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	rs := []Record{{Seq: 1, Kind: Request, ID: "r1", CallID: "c1"}, {Seq: 2, Kind: Reply, ID: "r1", Result: "ok"}}
	if err := j.Reserve(len(rs)); err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if err := j.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	want := Record{Seq: 3, Kind: Seal, ID: "e1", Digest: sha256.Sum256(appendRecord(appendRecord(nil, rs[0]), rs[1]))}
	if got, err := j.Seal("e1"); err != nil || got != want {
		t.Fatalf("Seal: %+v, %v; want %+v", got, err, want)
	}
	if got, err := Sealed(path); err != nil || got != want {
		t.Errorf("Sealed: %+v, %v; want %+v", got, err, want)
	}
	if err := j.Append(rs[0]); !errors.Is(err, errSealed) {
		t.Errorf("Append after the seal: %v", err)
	}
	if _, err := j.Seal("e1"); !errors.Is(err, errSealed) {
		t.Errorf("second Seal: %v", err)
	}
}

// Seal and Terminate return the error of their write and of their sync.
func TestEndFails(t *testing.T) {
	t.Cleanup(func() { fdatasync = unix.Fdatasync })
	for name, end := range map[string]func(*Journal) error{
		"Seal":      func(j *Journal) error { _, err := j.Seal("e1"); return err },
		"Terminate": func(j *Journal) error { _, err := j.Terminate("e1", "killed"); return err },
	} {
		for _, want := range []error{os.ErrClosed, unix.EIO} {
			j, err := Create(filepath.Join(t.TempDir(), "j"), 4096)
			if err != nil {
				t.Fatal(err)
			}
			if want == os.ErrClosed {
				_ = j.f.Close() // the write fails
			}
			fdatasync = func(int) error { return unix.EIO }
			if err := end(j); !errors.Is(err, want) {
				t.Errorf("%s = %v, want %v", name, err, want)
			}
			_ = j.Close()
		}
	}
}

func TestSealedRefuses(t *testing.T) {
	r := Record{Seq: 1, Kind: Request, ID: "r1", CallID: "c1"}
	sealed := appendRecord(appendRecord(nil, r), Record{Seq: 2, Kind: Seal, ID: "e1", Digest: sha256.Sum256(appendRecord(nil, r))})
	edited := bytes.Clone(sealed)
	edited[20] ^= 1 // in the request's ID
	fixCRC(edited)
	for _, c := range []struct {
		name, want string
		records    []byte
	}{
		{"empty", "not sealed", nil},
		{"not sealed", "not sealed", appendRecord(nil, r)},
		{"record edited", "seal digest differs", edited},
		{"second seal", "records after the seal", appendRecord(bytes.Clone(sealed), Record{Seq: 3, Kind: Seal, ID: "e1"})},
		{"record after the seal", "records after the seal", appendRecord(bytes.Clone(sealed), Record{Seq: 3, Kind: Request, ID: "r2"})},
		{"termination before the seal", "terminated", appendRecord(appendRecord(nil, Record{Seq: 1, Kind: Terminated, ID: "e1"}),
			Record{Seq: 2, Kind: Seal, ID: "e1", Digest: sha256.Sum256(appendRecord(nil, Record{Seq: 1, Kind: Terminated, ID: "e1"}))})},
	} {
		path := filepath.Join(t.TempDir(), "j")
		if err := os.WriteFile(path, append([]byte(magic), c.records...), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := Sealed(path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %+v, %v; want an error with %q", c.name, got, err, c.want)
		}
	}
	path := filepath.Join(t.TempDir(), "j")
	if err := os.WriteFile(path, append([]byte(magic), sealed...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Sealed(path); err != nil {
		t.Errorf("the unedited journal: %v", err)
	}
}

// Sealed holds neither a journal of the full size nor its records in
// memory.
func TestSealedMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	j, err := Create(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	for j.Reserve(1) == nil {
		if err := j.Append(Record{Kind: Request}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.Seal("e1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, Size); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := Sealed(path); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Errorf("Sealed allocated %d bytes for %d records in a journal of %d bytes", n, j.seq, Size)
	}
}

// The termination takes the room kept for it, as the seal does, and ends
// the journal; none follows a seal.
func TestTerminate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j")
	j, err := Create(path, int64(len(magic))+epochRoom+MaxRecord)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Close() }()
	r := Record{Seq: 1, Kind: Request, ID: "r1", CallID: "c1"}
	if err := j.Reserve(1); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(r); err != nil {
		t.Fatal(err)
	}
	// A cause over 127 bytes is kept as its hash.
	cause := "rtpengine exited: " + strings.Repeat("x", 123)
	want := Record{Seq: 2, Kind: Terminated, ID: "e1", Result: field(cause)}
	if got, err := j.Terminate("e1", cause); err != nil || got != want {
		t.Fatalf("Terminate: %+v, %v; want %+v", got, err, want)
	}
	if got, err := Records(path); err != nil || len(got) != 2 || got[1] != want {
		t.Errorf("journal %+v, %v; want the termination last", got, err)
	}
	if err := j.Append(r); !errors.Is(err, errTerminated) {
		t.Errorf("Append after the termination: %v", err)
	}
	if _, err := j.Seal("e1"); !errors.Is(err, errTerminated) {
		t.Errorf("Seal after the termination: %v", err)
	}
	if _, err := j.Terminate("e1", "again"); !errors.Is(err, errTerminated) {
		t.Errorf("second Terminate: %v", err)
	}
	if _, err := Sealed(path); !errors.Is(err, errTerminated) {
		t.Errorf("Sealed of a terminated journal: %v", err)
	}

	sealed, err := Create(filepath.Join(t.TempDir(), "j"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sealed.Close() }()
	if _, err := sealed.Seal("e1"); err != nil {
		t.Fatal(err)
	}
	if _, err := sealed.Terminate("e1", "gate: NG backend: EOF"); !errors.Is(err, errSealed) {
		t.Errorf("Terminate after the seal: %v", err)
	}
}

// FuzzSealed checks that a journal Sealed accepts gives the same seal again
// when its records are written anew. One seed ends where the padding of
// its first record starts.
func FuzzSealed(f *testing.F) {
	rs := []Record{{Seq: 1, Kind: Request, ID: "r1", CallID: "c1"}, {Seq: 2, Kind: Reply, ID: "r1", Result: "ok"}}
	b := appendRecord(appendRecord([]byte(magic), rs[0]), rs[1])
	seal := Record{Seq: 3, Kind: Seal, ID: "e1", Digest: sha256.Sum256(b[len(magic):])}
	f.Add(b)
	f.Add(b[:len(magic)+int(binary.BigEndian.Uint32(b[len(magic):]))])
	f.Add(appendRecord(slices.Clone(b), seal))
	f.Add(append(appendRecord(slices.Clone(b), seal), make([]byte, 64)...))
	path := filepath.Join(f.TempDir(), "j")
	f.Fuzz(func(t *testing.T, b []byte) {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		seal, err := Sealed(path)
		if err != nil {
			return
		}
		rs, err := Records(path)
		if err != nil {
			t.Fatalf("Records: %v", err)
		}
		again := []byte(magic)
		for _, r := range rs {
			again = appendRecord(again, r)
		}
		if err := os.WriteFile(path, again, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := Sealed(path); err != nil || got != seal {
			t.Errorf("%q: sealed %+v; written anew %+v, %v", b, seal, got, err)
		}
	})
}
