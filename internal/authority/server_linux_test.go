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

package authority

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/files"
)

const authorize = `{"v":1,"op":"AuthorizeStart"}` + "\n"

// callerHandler is fakeHandler that passes on its callers.
type callerHandler struct {
	fakeHandler
	caller chan Caller
}

func (h *callerHandler) AuthorizeStart(ctx context.Context, c Caller, v int) Reply {
	h.caller <- c
	return h.fakeHandler.AuthorizeStart(ctx, c, v)
}

func noChown(string, int, int) error { return nil }

func listen(t *testing.T, dir string, h Handler) *Server {
	t.Helper()
	s, err := Listen(dir, h, noChown)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Close()
		s.Wait()
	})
	return s
}

// conn is a relay's end. It dials through a descriptor of dir, as Listen
// binds: a test directory's path may be too long for a socket address.
type conn struct {
	t *testing.T
	c net.Conn
	r *bufio.Reader
}

func dial(t *testing.T, dir string) conn {
	t.Helper()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	c, err := net.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), files.SocketName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return conn{t, c, bufio.NewReader(c)}
}

// call writes s and returns the reply.
func (c conn) call(s string) Reply {
	c.t.Helper()
	if _, err := io.WriteString(c.c, s); err != nil {
		c.t.Fatal(err)
	}
	_ = c.c.SetReadDeadline(time.Now().Add(10 * time.Second)) // fail, not hang
	b, err := c.r.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("reply to %.40q: %v", s, err)
	}
	rep, err := DecodeReply(b[:len(b)-1])
	if err != nil {
		c.t.Fatal(err)
	}
	return rep
}

// closed reports whether the server closes the connection within 5 s.
func (c conn) closed() bool {
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := c.r.ReadByte()
	return err == io.EOF
}

func lstat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// isPidfd reports whether fd is a pidfd of a running process.
func isPidfd(fd int) bool { return unix.PidfdSendSignal(fd, 0, nil, 0) == nil }

func TestServeCallerIsPeer(t *testing.T) {
	dir := t.TempDir()
	h := &callerHandler{caller: make(chan Caller, 1)}
	listen(t, dir, h)
	c := dial(t, dir)
	if rep := c.call(authorize); rep != (Reply{V: 1, Op: OpAuthorizeStart, Result: OK, Epoch: testEpoch}) {
		t.Errorf("reply %+v", rep)
	}
	if got := <-h.caller; got.PID != os.Getpid() || !isPidfd(got.Pidfd) {
		t.Errorf("caller %+v, want PID %d with a pidfd", got, os.Getpid())
	}
	// The connection stays for the next request.
	if rep := c.call(`{"v":1,"op":"RetireEpoch","epoch":"` + testEpoch + `"}` + "\n"); rep.Op != OpRetireEpoch || rep.Result != OK {
		t.Errorf("second reply %+v", rep)
	}
}

func TestOversizeRequestRejected(t *testing.T) {
	dir := t.TempDir()
	listen(t, dir, &fakeHandler{})
	c := dial(t, dir)
	if rep := c.call(strings.Repeat("x", MaxMessage+1)); rep.Result != BadRequest {
		t.Errorf("reply %+v, want BadRequest", rep)
	}
	if !c.closed() {
		t.Error("connection not closed after an oversize line")
	}
}

func TestDeadlinePerRequestNotConnection(t *testing.T) {
	const d = 200 * time.Millisecond // RequestTimeout, shortened
	old := requestTimeout
	requestTimeout = d
	t.Cleanup(func() { requestTimeout = old })
	dir := t.TempDir()
	listen(t, dir, &fakeHandler{})
	c := dial(t, dir)
	c.call(authorize)
	time.Sleep(3 * d) // held, idle
	if rep := c.call(authorize); rep.Result != OK {
		t.Fatalf("held connection: %+v", rep)
	}
	// A request not ended by the deadline is refused and closed.
	start := time.Now()
	if rep := c.call(`{"v":1,`); rep.Result != BadRequest || time.Since(start) < d {
		t.Errorf("reply %+v after %v, want BadRequest after %v", rep, time.Since(start), d)
	}
	if !c.closed() {
		t.Error("connection not closed")
	}
}

func TestRebindReplacesSocketOnly(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, files.SocketName)
	before := lstat(t, dir)
	s := listen(t, dir, &fakeHandler{})
	old := lstat(t, sock)
	// A restart: the old socket file stays behind.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	listen(t, dir, &fakeHandler{})
	if !os.SameFile(before, lstat(t, dir)) || os.SameFile(old, lstat(t, sock)) {
		t.Error("want the same directory with a new socket file")
	}
	if names, _ := os.ReadDir(dir); len(names) != 1 {
		t.Errorf("dir holds %v", names)
	}
	if rep := dial(t, dir).call(authorize); rep.Result != OK {
		t.Errorf("reply %+v", rep)
	}
	// Anything else at the name stays.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, files.SocketName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Listen(other, &fakeHandler{}, noChown); err == nil {
		_ = s.Close()
		t.Error("Listen replaced a regular file")
	}
}

func TestSocketModeAndOwner(t *testing.T) {
	dir := t.TempDir()
	var name string
	var ino uint64
	s, err := Listen(dir, &fakeHandler{}, func(path string, uid, gid int) error {
		name, ino = filepath.Base(path), lstat(t, path).Sys().(*syscall.Stat_t).Ino
		if uid != RelayUID || gid != RelayUID {
			t.Errorf("chown to %d:%d, want %d:%d", uid, gid, RelayUID, RelayUID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	// The socket got its owner before it took the name.
	fi := lstat(t, filepath.Join(dir, files.SocketName))
	if !strings.HasPrefix(name, files.SocketName+".") || ino != fi.Sys().(*syscall.Stat_t).Ino {
		t.Errorf("chown on %q", name)
	}
	if fi.Mode() != os.ModeSocket|0o600 {
		t.Errorf("mode %v, want socket 0600", fi.Mode())
	}
}

// A connection accepted while Close runs is closed too, or Wait would
// wait for its relay to hang up.
func TestCloseWhileAccepting(t *testing.T) {
	for range 50 {
		dir := t.TempDir()
		s, err := Listen(dir, &fakeHandler{}, noChown)
		if err != nil {
			t.Fatal(err)
		}
		d, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		addr := fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), files.SocketName)
		stop, dialed := make(chan struct{}), make(chan struct{}, 8)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				var held []net.Conn
				defer func() {
					for _, c := range held {
						_ = c.Close()
					}
				}()
				for {
					select {
					case <-stop:
						return
					default:
					}
					if c, err := net.Dial("unix", addr); err == nil {
						held = append(held, c)
						select {
						case dialed <- struct{}{}:
						default:
						}
					}
				}
			})
		}
		<-dialed
		// No timer: under load Wait may be slow, and a Wait that hangs
		// fails at the test timeout with every goroutine's stack.
		_ = s.Close()
		s.Wait()
		close(stop)
		wg.Wait()
		_ = d.Close()
	}
}

func TestRefusalLogged(t *testing.T) {
	var logged bytes.Buffer
	def, w, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() {
		slog.SetDefault(def)
		log.SetOutput(w)
		log.SetFlags(flags)
	})
	dir := t.TempDir()
	s := listen(t, dir, &fakeHandler{})
	c := dial(t, dir)
	c.call(authorize)
	c.call(`{"v":3,"op":"AuthorizeStart"}` + "\n")
	_ = s.Close()
	s.Wait() // its goroutines have written
	want := fmt.Sprintf("pid=%d op=AuthorizeStart result=BadRequest", os.Getpid())
	if got := logged.String(); strings.Count(got, "refused") != 1 || !strings.Contains(got, want) {
		t.Errorf("log %q, want one refusal with %q", got, want)
	}
}

// refusingHandler is fakeHandler that refuses every caller.
type refusingHandler struct{ fakeHandler }

func (h *refusingHandler) CheckCaller(Caller) error { return errors.New("not the relay") }

// A Handler that checks callers refuses one before any of its ops runs.
func TestCallerCheckedFirst(t *testing.T) {
	dir := t.TempDir()
	h := &refusingHandler{}
	listen(t, dir, h)
	rep := dial(t, dir).call(authorize)
	if rep.Op != OpAuthorizeStart || rep.Result != CallerRejected || rep.Detail != "not the relay" || len(h.ops) != 0 {
		t.Errorf("reply %+v, ops %q; want CallerRejected before any op", rep, h.ops)
	}
}

// A socket serves maxConns connections at once and closes any more.
func TestConnectionsCapped(t *testing.T) {
	dir := t.TempDir()
	listen(t, dir, &fakeHandler{})
	var held []conn
	for range maxConns {
		held = append(held, dial(t, dir))
	}
	if !dial(t, dir).closed() {
		t.Fatalf("connection %d not closed", maxConns+1)
	}
	for i, c := range held {
		if rep := c.call(authorize); rep.Result != OK {
			t.Errorf("held connection %d: %+v", i, rep)
		}
	}
}

// pushHandler is fakeHandler that pushes testDrain to each caller that is
// this process, as it connects.
type pushHandler struct{ fakeHandler }

var testDrain = Push{V: 2, Push: PushDrainRequest, Epoch: testEpoch, DeadlineMs: 60000}

func (h *pushHandler) Pushes(c Caller) []Push {
	if c.PID != os.Getpid() || !isPidfd(c.Pidfd) {
		return nil
	}
	return []Push{testDrain}
}

// push reads the next line as a push.
func (c conn) push() Push {
	c.t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	b, err := c.r.ReadBytes('\n')
	if err != nil {
		c.t.Fatal(err)
	}
	p, err := DecodePush(b[:len(b)-1])
	if err != nil {
		c.t.Fatal(err)
	}
	return p
}

// A caller gets its pushes as it connects and those Push sends its PID.
func TestPush(t *testing.T) {
	dir := t.TempDir()
	s := listen(t, dir, &pushHandler{})
	c := dial(t, dir)
	if got := c.push(); got != testDrain {
		t.Errorf("push on connecting %+v, want %+v", got, testDrain)
	}
	registered := Push{V: 2, Push: PushRegistered, Epoch: testEpoch}
	s.Push(os.Getpid()+1, testDrain)
	s.Push(os.Getpid(), registered)
	if got := c.push(); got != registered {
		t.Errorf("push %+v, want %+v", got, registered)
	}
	// Nothing came for the other PID: the next line is the reply.
	if rep := c.call(authorize); rep.Result != OK {
		t.Errorf("reply %+v", rep)
	}
	// Each connection of the PID gets it.
	c2 := dial(t, dir)
	c2.push()
	s.Push(os.Getpid(), registered)
	for i, c := range []conn{c, c2} {
		if got := c.push(); got != registered {
			t.Errorf("connection %d: push %+v, want %+v", i+1, got, registered)
		}
	}
}

// A relay that does not read loses its connection once a push stalls.
func TestPushStalls(t *testing.T) {
	old := pushWait
	pushWait = 10 * time.Millisecond
	t.Cleanup(func() { pushWait = old })
	dir := t.TempDir()
	s := listen(t, dir, &fakeHandler{})
	c := dial(t, dir)
	c.call(authorize) // its PID is known
	// Far more than the socket's buffers hold.
	for range 1 << 16 {
		s.Push(os.Getpid(), testDrain)
	}
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, c.r); err != nil {
		t.Errorf("connection not closed: %v", err)
	}
}

// A failed write closes the connection before another write can follow
// the line it may have cut.
func TestWriteFailureCloses(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	relay := os.NewFile(uintptr(fds[1]), "relay")
	t.Cleanup(func() { _ = relay.Close() })
	f := os.NewFile(uintptr(fds[0]), "node")
	c, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	p := &peer{c: c.(*net.UnixConn)}
	if err := p.write([]byte("cut"), time.Now().Add(-time.Second)); err == nil {
		t.Fatal("write past its deadline succeeded")
	}
	if err := p.write(EncodePush(testDrain), time.Now().Add(time.Second)); err == nil {
		t.Fatal("a write after a failed one succeeded")
	}
	if b, err := io.ReadAll(relay); err != nil || len(b) != 0 {
		t.Errorf("relay read %q, %v; want nothing before EOF", b, err)
	}
}
