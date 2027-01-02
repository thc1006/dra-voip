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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

// dialSocket dials the node socket in dir.
func dialSocket(dir string) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", filepath.Join(dir, files.SocketName))
	}
}

// rawNode listens on a node socket that a test answers by hand, and
// returns it with a client of protocol v.
func rawNode(t *testing.T, v int) (*Client, *net.UnixListener) {
	t.Helper()
	dir := fdDir(t)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, files.SocketName), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	c := NewClient(dialSocket(dir), v)
	t.Cleanup(func() { _ = c.Close() })
	return c, l
}

// call sends r through c in the background, as the test plays the node.
func call(c *Client, r authority.Request) <-chan error {
	ch := make(chan error, 1)
	go func() {
		rep, err := c.Call(context.Background(), r)
		if err == nil && (rep.Op != r.Op || rep.Result != authority.OK) {
			err = fmt.Errorf("reply %+v", rep)
		}
		ch <- err
	}()
	return ch
}

// accept is acceptRaw with a reader that leaves out each ReportStats,
// which the test's node answers OK itself.
func accept(t *testing.T, l *net.UnixListener) (*net.UnixConn, *bufio.Reader) {
	t.Helper()
	conn, r := acceptRaw(t, l)
	return conn, bufio.NewReader(&statsHider{conn: conn, r: r})
}

func acceptRaw(t *testing.T, l *net.UnixListener) (*net.UnixConn, *bufio.Reader) {
	t.Helper()
	conn, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, bufio.NewReader(conn)
}

// statsHider reads the requests on conn from r and answers ReportStats.
// An error, such as a passed deadline, leaves it ready to read on.
type statsHider struct {
	conn       net.Conn
	r          *bufio.Reader
	part, line []byte // of a line cut by an error; of the line being read
}

func (h *statsHider) Read(p []byte) (int, error) {
	for len(h.line) == 0 {
		b, err := h.r.ReadBytes('\n')
		h.part = append(h.part, b...)
		if err != nil {
			return 0, err
		}
		h.line, h.part = h.part, nil
		if bytes.Contains(h.line, []byte(`"op":"ReportStats"`)) {
			h.line = nil
			if _, err := h.conn.Write(authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReportStats, Result: authority.OK})); err != nil {
				return 0, err
			}
		}
	}
	n := copy(p, h.line)
	h.line = h.line[n:]
	return n, nil
}

// answer reads a request and writes pushes, then a reply with result.
func answer(t *testing.T, conn net.Conn, r *bufio.Reader, result string, pushes ...authority.Push) string {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var req authority.Request
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		t.Fatal(err)
	}
	for _, p := range pushes {
		if _, err := conn.Write(authority.EncodePush(p)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Write(authority.EncodeReply(authority.Reply{V: req.V, Op: req.Op, Result: result, Epoch: epoch, Detail: "why"})); err != nil {
		t.Fatal(err)
	}
	return line
}

func TestClientSendsItsProtocol(t *testing.T) {
	reqs := []authority.Request{{Op: authority.OpAuthorizeStart}, {Op: authority.OpReadyToRegister, Epoch: epoch}}
	// The AuthorizeStart of protocol 1 is a regression guard: G1's bytes.
	for v, want := range map[int][]string{
		1: {`{"v":1,"op":"AuthorizeStart"}`, `{"v":1,"op":"ReadyToRegister","epoch":"` + epoch + `"}`},
		2: {`{"v":2,"op":"AuthorizeStart"}`, `{"v":2,"op":"ReadyToRegister","epoch":"` + epoch + `"}`},
	} {
		c, l := rawNode(t, v)
		done := call(c, reqs[0])
		conn, r := accept(t, l)
		for i := range reqs {
			if i > 0 {
				done = call(c, reqs[i])
			}
			if line := answer(t, conn, r, authority.OK); line != want[i]+"\n" {
				t.Errorf("protocol %d sent %q, want %q", v, line, want[i])
			}
			if err := <-done; err != nil {
				t.Errorf("protocol %d, %s: %v", v, reqs[i].Op, err)
			}
		}
	}
}

func drainRequest(ms int64) authority.Push {
	return authority.Push{V: 2, Push: authority.PushDrainRequest, Epoch: epoch, DeadlineMs: ms}
}

func TestPushesBeforeReply(t *testing.T) {
	c, l := rawNode(t, 2)
	done := call(c, authority.Request{Op: authority.OpReadyToRegister, Epoch: epoch})
	conn, r := accept(t, l)
	registered := authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch}
	answer(t, conn, r, authority.OK, drainRequest(30000), registered)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, want := range []authority.Push{drainRequest(30000), registered} {
		if got := <-c.Pushes(); got != want {
			t.Errorf("push %+v, want %+v", got, want)
		}
	}
}

// A second reply that comes while the first still waits ends the
// connection, and the client dials again for a later request.
func TestSecondReplyEndsConnection(t *testing.T) {
	c, l := rawNode(t, 2)
	// No Call runs yet, so nothing takes the first reply.
	if err := c.connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	n := c.conn
	conn, r := accept(t, l)
	reply := authority.EncodeReply(authority.Reply{V: 2, Op: authority.OpReadyToRegister, Result: authority.OK, Epoch: epoch})
	if _, err := conn.Write(slices.Concat(reply, reply)); err != nil {
		t.Fatal(err)
	}
	receive(t, n.ended)
	if n.err == nil || n.err.Error() != "a second reply to one request" {
		t.Errorf("the reader ended with %v", n.err)
	}
	if _, err := r.ReadByte(); !errors.Is(err, io.EOF) {
		t.Errorf("the node read %v, want the connection's end", err)
	}
	req := authority.Request{Op: authority.OpReadyToRegister, Epoch: epoch}
	if rep, err := c.Call(t.Context(), req); err == nil {
		t.Errorf("Call on the ended connection: %+v, want an error", rep)
	}
	done := call(c, req)
	conn, r = accept(t, l)
	answer(t, conn, r, authority.OK)
	if err := receive(t, done); err != nil {
		t.Errorf("Call after it: %v", err)
	}
}

func TestBadLineEndsConnection(t *testing.T) {
	for _, line := range []string{`{"v":2,"push":"Other"}`, `{"v":2,"op":1}`} {
		c, l := rawNode(t, 2)
		if err := c.connect(t.Context()); err != nil {
			t.Fatal(err)
		}
		n := c.conn
		conn, _ := accept(t, l)
		if _, err := conn.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
		receive(t, n.ended)
		if n.err == nil || errors.Is(n.err, io.EOF) {
			t.Errorf("%s: the reader ended with %v, want a decoding error", line, n.err)
		}
	}
}

func TestNodeCloseEndsConnection(t *testing.T) {
	c, l := rawNode(t, 2)
	if err := c.connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	n := c.conn
	conn, _ := accept(t, l)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	receive(t, n.ended)
	if !errors.Is(n.err, io.EOF) {
		t.Errorf("the reader ended with %v, want %v", n.err, io.EOF)
	}
}

func TestPushesDoNotStallTheNode(t *testing.T) {
	c, l := rawNode(t, 2)
	done := call(c, authority.Request{Op: authority.OpAuthorizeStart})
	conn, r := accept(t, l)
	answer(t, conn, r, authority.OK)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A small send buffer stalls the node's writes as soon as the client
	// stops reading.
	if err := conn.SetWriteBuffer(4096); err != nil {
		t.Fatal(err)
	}
	const n = 200
	for i := range n {
		p := drainRequest(int64(i))
		if i == 0 {
			p = authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch}
		}
		// The node gives up on a push after 1 s.
		if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(authority.EncodePush(p)); err != nil {
			t.Fatalf("push %d of %d: %v", i, n, err)
		}
	}
	// The reply to a request sent after the pushes comes once the reader
	// has queued every push before it.
	done = call(c, authority.Request{Op: authority.OpReadyToRegister, Epoch: epoch})
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	answer(t, conn, r, authority.OK)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The queue kept the Registered and the latest drain requests, in order.
	if got := <-c.Pushes(); got.Push != authority.PushRegistered {
		t.Errorf("first push %+v", got)
	}
	last := int64(0)
	for last < n-1 {
		select {
		case p := <-c.Pushes():
			if p.Push != authority.PushDrainRequest || p.DeadlineMs <= last {
				t.Fatalf("push %+v after deadline %d", p, last)
			}
			last = p.DeadlineMs
		case <-time.After(10 * time.Second):
			t.Fatalf("last push of deadline %d", last)
		}
	}
}
