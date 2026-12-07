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
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/proc"
)

// RelayUID is the user and group a relay runs as.
const RelayUID = 10001

// RequestTimeout bounds a request from its first byte to the end of its
// reply. A connection has no deadline: the relay holds it.
const RequestTimeout = 25 * time.Second

var requestTimeout = RequestTimeout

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

// Close stops serving and closes the connections. The socket file stays.
func (s *Server) Close() error {
	s.cancel()
	err := s.l.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return err
}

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
		_, _ = c.Write(EncodeReply(Reply{V: 1, Result: CallerRejected, Detail: err.Error()}))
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
			_, _ = c.Write(EncodeReply(Reply{V: 1, Result: BadRequest, Detail: "no complete message: " + err.Error()}))
			return
		}
		ctx, cancel := context.WithDeadline(s.ctx, end)
		rep := answer(ctx, s.h, Caller{Pidfd: pidfd, PID: pid}, line[:len(line)-1])
		cancel()
		if _, err := c.Write(EncodeReply(rep)); err != nil || c.SetDeadline(time.Time{}) != nil {
			return
		}
	}
}
