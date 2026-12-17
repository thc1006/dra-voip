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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// Verdicts of a verification besides Corrupt and Unreadable. The zero
// Verdict is a usable database.
const (
	// Incomplete is a verification that gave no verdict: it was killed,
	// timed out or could not read the file. It is no evidence against the
	// bytes.
	Incomplete Verdict = iota + 3
	// Foreign bytes are intact, but another machine's.
	Foreign
)

// ExitCode is the exit status of a verification, or a refusal, of v.
func (v Verdict) ExitCode() int { return 80 + int(v) }

// Report is the one line a verification writes on stdout.
type Report struct {
	Verdict  Verdict  `json:"verdict"`
	Evidence string   `json:"evidence,omitempty"`
	Path     [][]byte `json:"path,omitempty"` // bucket names from the root, then the key
	// LostCommit is a usable database whose newest meta page is not
	// valid: the last commit may be lost.
	LostCommit bool `json:"lostCommit,omitempty"`
	// Excluded is why a crc32c mismatch did not stand when read or
	// summed again: "cpu" or "page cache". The verdict is Incomplete.
	Excluded string `json:"excluded,omitempty"`
	// The stored meta/schema and meta/writerMaxSchema, 0 if not read.
	Schema          uint32 `json:"schema,omitempty"`
	WriterMaxSchema uint32 `json:"writerMaxSchema,omitempty"`
	// Fresh is a database of Inspect with only the empty layout, meta and
	// at most one marker, Marker.
	Fresh  bool    `json:"fresh,omitempty"`
	Marker *Marker `json:"marker,omitempty"`
}

// selfExe is this binary, which runs the verification.
var selfExe = "/proc/self/exe"

// Verify checks the state database at path, which must belong to the
// machine of productUUID, in a child process of this binary, `state
// verify`, pinned to one physical core, and returns the verdict it
// reports. A child
// that ends any other way, or when ctx does, gave no verdict: Incomplete.
// unwritten is the transaction of a failed commit SettleCommit found did
// not happen, or 0: its meta page may be half written.
func Verify(ctx context.Context, path, productUUID string, unwritten uint64) Report {
	return runChild(ctx, 0, "verify", path, productUUID, strconv.FormatUint(unwritten, 10))
}

// Inspect is the check before a recovery of the file at path, in a
// child process, `state inspect`: whether this binary reads it, and
// whether it is a fresh database.
func Inspect(ctx context.Context, path string) Report {
	return runChild(ctx, 0, "inspect", path)
}

// runChild runs `state ARGS` pinned to the physical core at index core
// and returns the Report it writes.
func runChild(ctx context.Context, core int, args ...string) Report {
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, selfExe, append([]string{"state"}, args...)...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := startPinned(cmd, core)
	if err == nil {
		err = cmd.Wait()
	}
	r := Report{Verdict: Incomplete, Evidence: fmt.Sprint(err)}
	if ps := cmd.ProcessState; ps != nil && ps.Exited() {
		r = reported(out.Bytes(), ps.ExitCode())
	}
	if r.Verdict == Incomplete {
		first, _, _ := bytes.Cut(stderr.Bytes(), []byte("\n"))
		r.Evidence = fmt.Sprintf("%s; stderr %q", r.Evidence, first)
		if ctx.Err() != nil {
			r.Evidence += "; " + context.Cause(ctx).Error()
		}
	}
	return r
}

// reported is the verdict of a child that wrote out and exited with code:
// one line whose verdict has that exit code.
func reported(out []byte, code int) Report {
	var r Report
	line, rest, _ := bytes.Cut(out, []byte("\n"))
	d := json.NewDecoder(bytes.NewReader(line))
	d.DisallowUnknownFields()
	switch err := d.Decode(&r); {
	case len(rest) > 0:
		return Report{Verdict: Incomplete, Evidence: fmt.Sprintf("more than one line: %q", out)}
	case err != nil || r.Verdict > Foreign:
		return Report{Verdict: Incomplete, Evidence: fmt.Sprintf("no verdict in %q: %v", out, err)}
	case code != r.Verdict.ExitCode():
		return Report{Verdict: Incomplete, Evidence: fmt.Sprintf("%v reported with exit status %d", r.Verdict, code)}
	}
	return r
}

// Command is `dra-voip-node state ARGS`, which ARGS selects:
//
//	verify PATH PRODUCT_UUID TXID
//	                          verifies the state database at PATH read-only
//	                          and writes one Report line, with the
//	                          verdict's exit status; TXID is Verify's unwritten
//	inspect PATH              the same for the check before a recovery
//	export PATH PRODUCT_UUID  writes the database at PATH, a copy, as
//	                          JSON Lines
//	archive-unreadable        archives the node's state.db whatever its
//	                          verdict (ArchiveUnreadable), while no
//	                          node runs, and writes the archive
func Command(args []string, stdout, stderr io.Writer) int {
	var r Report
	switch {
	case len(args) == 3 && args[0] == "export":
		if err := Export(context.Background(), stdout, args[1], args[2]); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case len(args) == 4 && args[0] == "verify":
		unwritten, err := strconv.ParseUint(args[3], 10, 64)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		r = verifyFile(args[1], args[2], unwritten)
	case len(args) == 2 && args[0] == "inspect":
		r = inspectFile(args[1])
	case len(args) == 1 && args[0] == "archive-unreadable":
		return archiveUnreadable(stdout, stderr)
	default:
		_, _ = fmt.Fprintln(stderr, "usage: dra-voip-node state verify PATH PRODUCT_UUID TXID | inspect PATH | export PATH PRODUCT_UUID | archive-unreadable")
		return 2
	}
	line, _ := json.Marshal(r)
	_, _ = stdout.Write(append(line, '\n'))
	return r.Verdict.ExitCode()
}

// verifyFile verifies the database at path.
func verifyFile(path, productUUID string, unwritten uint64) Report {
	return readFile(path, unwritten, func(tx *bolt.Tx, r *Report, at *[][]byte) error {
		if err := checkSchemaAndOwner(tx, productUUID, r); err != nil || r.Verdict != 0 {
			return err
		}
		return scan(tx, at)
	})
}

// readFile reads the database at path up to bbolt's check, then calls
// check, which sets the verdict, or the path it reads in at for a panic.
// A newer meta page that is not valid is no lost commit when it is the
// page of transaction unwritten, which did not happen.
// A fault reading the mapped file is an I/O error, and a runtime error
// outside bbolt the verifier's own: both Incomplete. Any other panic is
// bbolt's on a bad page, Corrupt.
func readFile(path string, unwritten uint64, check func(tx *bolt.Tx, r *Report, at *[][]byte) error) (r Report) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	var at [][]byte
	var mapped, size uintptr
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		r = Report{Verdict: Corrupt, Evidence: fmt.Sprintf("panic: %v", p), Path: at, Schema: r.Schema, WriterMaxSchema: r.WriterMaxSchema}
		f, fault := p.(interface{ Addr() uintptr })
		_, rterr := p.(runtime.Error)
		switch {
		case fault && f.Addr()-mapped < size:
			r.Verdict, r.Evidence = Incomplete, fmt.Sprintf("fault at %#x: %v", f.Addr(), p)
		case rterr && !raisedInBolt():
			r.Verdict, r.Evidence = Incomplete, fmt.Sprintf("verifier error: %v", p)
		}
	}()
	f, err := openOwned(path, os.O_RDONLY, 0)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = f.Close() }()
	fsize, err := prefetch(f)
	if err != nil {
		return Report{Verdict: Incomplete, Evidence: err.Error()}
	}
	r, m, lost := checkMetas(f, fsize)
	lost = lost && (unwritten == 0 || m.page == unwritten%2)
	if r.Verdict != 0 {
		return r
	}
	if err := checkPages(f, m); err != nil {
		return failed(err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true, Timeout: OpenTimeout, OpenFile: openOwned})
	if err != nil {
		return failed(err)
	}
	defer func() { _ = db.Close() }()
	mapped, size = db.Info().Data, uintptr(fsize)
	var checked error
	err = db.View(func(tx *bolt.Tx) error {
		// Check's goroutine reads the map until it closes the channel.
		for err := range tx.Check() {
			checked = cmp.Or(checked, err)
		}
		if checked != nil {
			return nil
		}
		return check(tx, &r, &at)
	})
	if checked != nil {
		return Report{Verdict: Corrupt, Evidence: "bbolt check: " + checked.Error()}
	}
	if err != nil {
		schema, writer := r.Schema, r.WriterMaxSchema
		r = failed(err)
		r.Schema, r.WriterMaxSchema = schema, writer
	}
	r.LostCommit = lost && r.Verdict == 0
	return r
}

// raisedInBolt reports whether the panic being recovered was raised in
// bbolt's code.
func raisedInBolt() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
	panicking := false
	for {
		f, more := frames.Next()
		switch {
		case f.Function == "runtime.gopanic":
			panicking = true
		case panicking && !strings.HasPrefix(f.Function, "runtime."):
			return strings.HasPrefix(f.Function, "go.etcd.io/bbolt")
		}
		if !more {
			return false
		}
	}
}

// readAt is (*os.File).ReadAt, an I/O error in tests.
var readAt = (*os.File).ReadAt

// prefetch reads all of f with pread before bbolt maps it, so that a read
// error comes back as an error and not as a fault in the map, and returns
// its size.
func prefetch(f *os.File) (int64, error) {
	buf := make([]byte, 1<<20)
	var off int64
	for {
		n, err := readAt(f, buf, off)
		off += int64(n)
		if errors.Is(err, io.EOF) {
			return off, nil
		}
		if err != nil {
			return off, fmt.Errorf("read at %d: %w", off, err)
		}
	}
}

// failed is the report of err: a ValueError's verdict, and Incomplete
// for any other error, which is no evidence against the bytes.
func failed(err error) Report {
	var ve *ValueError
	var ex *excludedError
	switch {
	case err == nil:
		return Report{}
	case errors.As(err, &ex):
		return Report{Verdict: Incomplete, Evidence: err.Error(), Excluded: ex.cause}
	case errors.As(err, &ve):
		return Report{Verdict: ve.Verdict, Evidence: err.Error(), Path: detached(ve.Path)}
	}
	return Report{Verdict: Incomplete, Evidence: err.Error()}
}

// detached copies path. A key may point into bbolt's map, which closes
// before a report or an error that holds the path is read.
func detached(path [][]byte) [][]byte {
	c := slices.Clone(path)
	for i, p := range c {
		c[i] = bytes.Clone(p)
	}
	return c
}

// detach copies the path of each ValueError in err: bbolt's keys are
// valid only until the transaction ends.
func detach(err error) {
	switch e := err.(type) {
	case *ValueError:
		e.Path = detached(e.Path)
	case interface{ Unwrap() error }:
		detach(e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, err := range e.Unwrap() {
			detach(err)
		}
	}
}
