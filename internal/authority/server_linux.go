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
	conns  map[*net.UnixConn]bool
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
	s := &Server{l: l, h: h, conns: map[*net.UnixConn]bool{}}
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
		s.conns[c] = true
		s.mu.Unlock()
		s.wg.Go(func() { s.serve(c) })
	}
}

func (s *Server) serve(c *net.UnixConn) {
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		_ = c.Close()
	}()
	pidfd, pid, err := proc.PeerPidfd(c)
	if err != nil {
		_ = reply(c, 0, Reply{V: 1, Result: CallerRejected, Detail: err.Error()})
		return
	}
	defer func() { _ = unix.Close(pidfd) }()
	r := bufio.NewReaderSize(c, MaxMessage+1)
	for {
		if _, err := r.Peek(1); err != nil {
			return
		}
		end := time.Now().Add(requestTimeout)
		if c.SetDeadline(end) != nil {
			return
		}
		line, err := r.ReadSlice('\n')
		if err != nil {
			// Over MaxMessage, or not ended in time: the line's end is
			// lost, so the connection closes after the reply.
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			_ = reply(c, pid, Reply{V: 1, Result: BadRequest, Detail: "no complete message: " + err.Error()})
			return
		}
		ctx, cancel := context.WithDeadline(s.ctx, end)
		rep := answer(ctx, s.h, Caller{Pidfd: pidfd, PID: pid}, line[:len(line)-1])
		cancel()
		if reply(c, pid, rep) != nil || c.SetDeadline(time.Time{}) != nil {
			return
		}
	}
}

// reply writes rep to the caller pid and logs it unless it is OK: a relay
// may be gone before it reads the reason.
func reply(c *net.UnixConn, pid int, rep Reply) error {
	if rep.Result != OK {
		slog.Warn("node socket request refused", "pid", pid, "op", rep.Op, "result", rep.Result, "detail", rep.Detail)
	}
	_, err := c.Write(EncodeReply(rep))
	return err
}
