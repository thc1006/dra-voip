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

package gateway

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/test/media/inject"
)

// sendUDP hands data to the kernel without waiting and without a second try:
// a reply whose packet may be out is not sent again.
func sendUDP(c *net.UDPConn, data []byte, to netip.AddrPort) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	dest := &unix.SockaddrInet4{Port: int(to.Port()), Addr: to.Addr().As4()}
	var sendErr error
	err = raw.Write(func(fd uintptr) bool {
		sendErr = unix.Sendto(int(fd), data, unix.MSG_DONTWAIT, dest)
		return true
	})
	return errors.Join(err, sendErr)
}

// stream sends the frames of one reply after another as one RTP stream.
type stream struct {
	conn     *net.UDPConn
	to       netip.AddrPort
	seq      uint16
	ts, ssrc uint32
	frames   [][]byte
	next     time.Time // when the next frame is due
}

// send sends the first of the frames left. The marker starts a reply.
func (s *stream) send(ctx context.Context, marker bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	if marker && !s.next.IsZero() {
		s.ts += uint32(max(now.Sub(s.next), 0) * 8000 / time.Second) // the silence before it
	}
	// A frame late by most of its 20 ms moves the rest, which would else go out in a burst.
	if marker || now.Sub(s.next) >= 15*time.Millisecond {
		s.next = now
	}
	if err := sendUDP(s.conn, inject.Packet(marker, s.seq, s.ts, s.ssrc, s.frames[0]), s.to); err != nil {
		return err
	}
	s.frames = s.frames[1:]
	s.seq++
	s.ts += inject.Samples
	s.next = s.next.Add(inject.PTime)
	return nil
}
