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

package relay

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

const epoch = "0123456789abcdef0123456789abcdef"

// node answers each AuthorizeStart with the next of replies, the last one
// again when they run out; a nil reply never answers, a late reply answers
// after its delay, and a dial error fails the dial. It records when each
// dial happened.
type node struct {
	replies []any
	dials   []time.Duration
	start   time.Time
	held    net.Conn // the server side of the last connection
}

type late struct {
	after time.Duration
	r     authority.Reply
}

func (n *node) dial(context.Context) (net.Conn, error) {
	n.dials = append(n.dials, time.Since(n.start))
	r := n.replies[min(len(n.dials), len(n.replies))-1]
	if err, ok := r.(error); ok {
		return nil, err
	}
	client, server := net.Pipe()
	n.held = server
	go func() {
		if _, err := bufio.NewReader(server).ReadSlice('\n'); err != nil || r == nil {
			return
		}
		if l, ok := r.(late); ok {
			time.Sleep(l.after)
			r = l.r
		}
		_, _ = server.Write(authority.EncodeReply(r.(authority.Reply)))
	}()
	return client, nil
}

func reply(result, detail string) authority.Reply {
	r := authority.Reply{V: 1, Op: authority.OpAuthorizeStart, Result: result, Detail: detail}
	if result == authority.OK {
		r.Epoch = epoch
	}
	return r
}

func seconds(ds []time.Duration) []float64 {
	var s []float64
	for i := 1; i < len(ds); i++ {
		s = append(s, (ds[i] - ds[i-1]).Seconds())
	}
	return s
}

func TestRetryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &node{replies: []any{reply(authority.Unavailable, "external lock busy")}, start: time.Now()}
		_, _, err := Authorize(t.Context(), n.dial)
		if err == nil || err.Error() != "no epoch within 2m0s: Unavailable: external lock busy" {
			t.Errorf("err %v", err)
		}
		gaps := seconds(n.dials)
		if !slices.Equal(gaps[:6], []float64{0.5, 1, 2, 4, 5, 5}) || slices.ContainsFunc(gaps[5:], func(g float64) bool { return g != 5 }) {
			t.Errorf("waits %v", gaps)
		}
		if last := n.dials[len(n.dials)-1]; last != 117500*time.Millisecond {
			t.Errorf("last attempt at %v", last)
		}
	})
}

func TestLateReplyAfterBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		busy := slices.Repeat([]any{reply(authority.Unavailable, "external lock busy")}, 26)
		n := &node{replies: append(busy, late{20 * time.Second, reply(authority.OK, "")}), start: time.Now()}
		c, _, err := Authorize(t.Context(), n.dial)
		took := time.Since(n.start)
		if err == nil {
			_ = c.Close()
		}
		if last := n.dials[len(n.dials)-1]; last != 117500*time.Millisecond {
			t.Errorf("last attempt at %v", last)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) || took != retryBudget {
			t.Errorf("%v after %v, want a timeout after %v", err, took, retryBudget)
		}
		// Let the late reply find the connection closed.
		time.Sleep(time.Minute)
	})
}

func TestNotRetried(t *testing.T) {
	for _, code := range []string{authority.AlreadyAuthorized, authority.Revoked, authority.Retired, authority.BadRequest,
		authority.CallerRejected, authority.NotPrepared, authority.SocketConflict} {
		synctest.Test(t, func(t *testing.T) {
			n := &node{replies: []any{reply(code, "why")}, start: time.Now()}
			if _, _, err := Authorize(t.Context(), n.dial); err == nil || err.Error() != code+": why" || len(n.dials) != 1 {
				t.Errorf("%s: %v after %d dials", code, err, len(n.dials))
			}
		})
	}
}

func TestRetriesUntilEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wrongOp := reply(authority.OK, "")
		wrongOp.Op = authority.OpConfirmStart
		n := &node{replies: []any{errors.New("no socket yet"), nil, wrongOp, reply(authority.OK, "")}, start: time.Now()}
		c, got, err := Authorize(t.Context(), n.dial)
		if err != nil || got != epoch {
			t.Fatalf("epoch %q, %v", got, err)
		}
		// The second attempt waited a whole request timeout for its reply.
		if want := []float64{0.5, 26, 2}; !slices.Equal(seconds(n.dials), want) {
			t.Errorf("waits %v, want %v", seconds(n.dials), want)
		}
		// The connection stays open, with no deadline left.
		time.Sleep(time.Hour)
		go func() { _, _ = n.held.Write([]byte("x")) }()
		if _, err := c.Read(make([]byte, 1)); err != nil {
			t.Errorf("held connection: %v", err)
		}
		_ = c.Close()
	})
}

func TestAuthorizeStopsWithContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		n := &node{replies: []any{reply(authority.Unavailable, "")}, start: time.Now()}
		if _, _, err := Authorize(ctx, n.dial); !errors.Is(err, context.DeadlineExceeded) || len(n.dials) != 3 {
			t.Errorf("%v after %d dials", err, len(n.dials))
		}
	})
}

func TestCancelEndsAttempt(t *testing.T) {
	// At 116 s no retry fits in the budget any more.
	for _, at := range []time.Duration{time.Second, 116 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(at, cancel)
			n := &node{replies: []any{nil}, start: time.Now()}
			if _, _, err := Authorize(ctx, n.dial); !errors.Is(err, context.Canceled) || time.Since(n.start) != at {
				t.Errorf("cancel at %v: %v after %v", at, err, time.Since(n.start))
			}
		})
	}
}

func reuseAddr(fd uintptr) (int, error) {
	return syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR)
}

func endpointListener(transport string, port uint16) files.EndpointListener {
	return files.EndpointListener{Transport: transport, BindIP: "127.0.0.1", Port: int64(port)}
}

func gate(port uint16) files.EndpointListener { return endpointListener("UDP", port) }

func TestNoReuseAddr(t *testing.T) {
	g, err := BindGate(gate(0))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Close() }()
	rc, err := g.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var reuse int
	if err := rc.Control(func(fd uintptr) { reuse, err = reuseAddr(fd) }); err != nil || reuse != 0 {
		t.Errorf("SO_REUSEADDR %d, %v", reuse, err)
	}
	port := uint16(g.LocalAddr().(*net.UDPAddr).Port)
	if second, err := BindGate(gate(port)); err == nil {
		_ = second.Close()
		t.Error("a second gate bound the same port")
	}
	// Nor does SO_REUSEADDR on the socket that is there let it in.
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Port: int(port) + 1, Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Skipf("port %d: %v", port+1, err)
	}
	if second, err := BindGate(gate(port + 1)); err == nil {
		_ = second.Close()
		t.Error("the gate bound a port held with SO_REUSEADDR")
	}
	if _, err := BindGate(endpointListener("TCP", port)); err == nil || !strings.Contains(err.Error(), "not UDP") {
		t.Errorf("TCP gate: %v", err)
	}
}

type grant struct{}

func (grant) AuthorizeStart(context.Context, authority.Caller, int) authority.Reply {
	return authority.Reply{Result: authority.OK, Epoch: epoch}
}
func (grant) ConfirmStart(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}
func (grant) ReadyToRegister(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}
func (grant) RetireEpoch(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}
func (grant) ReportDraining(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}
func (grant) ReportDrainComplete(context.Context, authority.Caller, authority.Request) authority.Reply {
	return authority.Reply{Result: authority.BadRequest}
}

func TestAuthorizeWithNodeServer(t *testing.T) {
	dir := fdDir(t)
	s, err := authority.Listen(dir, grant{}, func(string, int, int) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	dial := func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", filepath.Join(dir, files.SocketName))
	}
	c, got, err := Authorize(t.Context(), dial)
	if err != nil || got != epoch {
		t.Fatalf("epoch %q, %v", got, err)
	}
	_ = c.Close()
}
