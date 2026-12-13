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
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/proc"
)

var requestTimeout = RequestTimeout

// maxConns bounds the connections a socket serves at once.
const maxConns = 4

// Server serves one claim's socket.
type Server struct {
	l      *net.UnixListener
	h      Handler
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	conns  map[*net.UnixConn]*peer
}

// peer is a connection, with its caller's PID once known.
type peer struct {
	c   *net.UnixConn
	pid int
	mu  sync.Mutex // held by each write with its own deadline
}

// Listen serves h on dir's node.sock. It binds the socket under a
// temporary name, gives it to RelayUID through chown with mode 0600 and
// renames it over node.sock, which must be a socket if there. A restart
// replaces only the socket file: a running relay has dir itself mounted.
func Listen(dir string, h Handler, chown func(path string, uid, gid int) error) (*Server, error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	// Through the descriptor, the socket address stays short.
	fd := int(d.Fd())
	at := fmt.Sprintf("/proc/self/fd/%d/", fd)
	if fi, err := os.Lstat(at + files.SocketName); err == nil && fi.Mode().Type() != os.ModeSocket {
		return nil, fmt.Errorf("%s/%s is not a socket", dir, files.SocketName)
	}
	tmp := files.SocketName + "." + rand.Text() + ".tmp"
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: at + tmp, Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	err = os.Chmod(at+tmp, 0o600)
	if err == nil {
		err = chown(at+tmp, RelayUID, RelayUID)
	}
	if err == nil {
		err = unix.Renameat(fd, tmp, fd, files.SocketName)
	}
	if err != nil {
		return nil, errors.Join(err, l.Close(), os.Remove(at+tmp))
	}
	s := &Server{l: l, h: h, conns: map[*net.UnixConn]*peer{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.wg.Go(s.accept)
	return s, nil
}

// Close stops serving and closes the connections; the ctx of a request
// in flight ends. The socket file stays.
func (s *Server) Close() error {
	s.cancel()
	err := s.l.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	return err
}

// Wait waits after Close for the requests in flight to end.
func (s *Server) Wait() { s.wg.Wait() }

func (s *Server) accept() {
	for {
		c, err := s.l.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(100 * time.Millisecond) // out of descriptors, say
			continue
		}
		s.mu.Lock()
		// Close may have closed the others already.
		if s.ctx.Err() != nil {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		if len(s.conns) >= maxConns {
			s.mu.Unlock()
			_ = c.Close()
			continue
		}
		p := &peer{c: c}
		s.conns[c] = p
		s.mu.Unlock()
		s.wg.Go(func() { s.serve(p) })
	}
}

func (s *Server) serve(p *peer) {
	c := p.c
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		_ = c.Close()
	}()
	pidfd, pid, err := proc.PeerPidfd(c)
	if err != nil {
		_ = p.reply(Reply{V: 1, Result: CallerRejected, Detail: err.Error()}, time.Time{})
		return
	}
	defer func() { _ = unix.Close(pidfd) }()
	s.mu.Lock()
	p.pid = pid
	s.mu.Unlock()
	if h, ok := s.h.(Pusher); ok {
		for _, push := range h.Pushes(Caller{Pidfd: pidfd, PID: pid}) {
			if p.push(push) != nil {
				return
			}
		}
	}
	r := bufio.NewReaderSize(c, MaxMessage+1)
	for {
		if _, err := r.Peek(1); err != nil {
			return
		}
		end := time.Now().Add(requestTimeout)
		if c.SetReadDeadline(end) != nil {
			return
		}
		line, err := r.ReadSlice('\n')
		if err != nil {
			// Over MaxMessage, or not ended in time: the line's end is
			// lost, so the connection closes after the reply.
			_ = p.reply(Reply{V: 1, Result: BadRequest, Detail: "no complete message: " + err.Error()}, time.Now().Add(time.Second))
			return
		}
		ctx, cancel := context.WithDeadline(s.ctx, end)
		rep := answer(ctx, s.h, Caller{Pidfd: pidfd, PID: pid}, line[:len(line)-1])
		cancel()
		if p.reply(rep, end) != nil || c.SetReadDeadline(time.Time{}) != nil {
			return
		}
	}
}

// Push writes p to each connection of process pid.
func (s *Server) Push(pid int, p Push) {
	s.mu.Lock()
	var to []*peer
	for _, c := range s.conns {
		if c.pid == pid {
			to = append(to, c)
		}
	}
	s.mu.Unlock()
	for _, c := range to {
		_ = c.push(p)
	}
}

// pushWait bounds a push's write: a relay that does not read costs no more.
var pushWait = time.Second

// push writes push. A connection whose write fails or stalls closes: its
// relay connects again and gets what is due then.
func (p *peer) push(push Push) error {
	err := p.write(EncodePush(push), time.Now().Add(pushWait))
	if err != nil {
		slog.Warn("push to the relay failed", "pid", p.pid, "push", push.Push, "epoch", push.Epoch, "err", err)
	}
	return err
}

// reply writes rep by deadline and logs it unless it is OK: a relay may be
// gone before it reads the reason.
func (p *peer) reply(rep Reply, deadline time.Time) error {
	if rep.Result != OK {
		slog.Warn("node socket request refused", "pid", p.pid, "op", rep.Op, "result", rep.Result, "detail", rep.Detail)
	}
	return p.write(EncodeReply(rep), deadline)
}

// write writes b by deadline. A failed write may have cut its line, so
// it closes the connection before any other write can follow.
func (p *peer) write(b []byte, deadline time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.c.SetWriteDeadline(deadline)
	if err == nil {
		_, err = p.c.Write(b)
	}
	if err != nil {
		_ = p.c.Close()
	}
	return err
}
