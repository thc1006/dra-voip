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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
)

// maxRequest is the largest NG message the gate sends to RTPengine, which
// closes its TCP NG connection on more than 1024 bytes of a partial one.
const maxRequest = 1024

// maxReply bounds a reply from RTPengine until G2 sets the limit.
const maxReply = 64 << 10

// maxDepth bounds the nesting of a reply's lists and dictionaries.
const maxDepth = 32

// Gate sends each NG request that comes to its UDP socket, unchanged, to
// RTPengine on backend, waits for the reply and sends it back to where the
// request came from. One request is in flight at a time. It returns when
// either connection fails; it never reconnects.
func Gate(udp *net.UDPConn, backend net.Conn, log *slog.Logger) error {
	buf := make([]byte, maxRequest+1)
	r := bufio.NewReader(backend)
	for {
		n, from, err := udp.ReadFromUDPAddrPort(buf)
		if err != nil {
			return err
		}
		if n > maxRequest {
			log.Warn("NG request over 1024 bytes not sent", "from", from)
			continue
		}
		// The TCP stream has no framing but the messages: send exactly one.
		req := bufio.NewReader(bytes.NewReader(buf[:n]))
		if _, err := readNG(req); err != nil || req.Buffered() > 0 {
			log.Warn("datagram is not one NG message, not sent", "from", from, "err", err)
			continue
		}
		if _, err := backend.Write(buf[:n]); err != nil {
			return fmt.Errorf("NG backend: %w", err)
		}
		reply, err := readNG(r)
		if err != nil {
			return fmt.Errorf("NG backend: %w", err)
		}
		if _, err := udp.WriteToUDPAddrPort(reply, from); err != nil {
			return err
		}
	}
}

var errBencode = errors.New("bad bencode")

// readNG reads one TCP NG message, a cookie, a space and a bencoded value;
// the stream has no other framing.
func readNG(r *bufio.Reader) ([]byte, error) {
	b, err := r.ReadSlice(' ')
	if err != nil {
		return nil, err
	}
	if len(b) == 1 {
		return nil, errors.New("NG message without a cookie")
	}
	return readValue(r, append([]byte(nil), b...), 0)
}

// readValue appends one bencoded value read from r to b.
func readValue(r *bufio.Reader, b []byte, depth int) ([]byte, error) {
	if depth > maxDepth || len(b) > maxReply {
		return nil, errBencode
	}
	c, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	b = append(b, c)
	switch {
	case c == 'i':
		return readInt(r, b)
	case c == 'l' || c == 'd':
		for {
			next, err := r.Peek(1)
			if err != nil {
				return nil, err
			}
			if next[0] == 'e' {
				_, _ = r.ReadByte()
				return append(b, 'e'), nil
			}
			if b, err = readValue(r, b, depth+1); err != nil {
				return nil, err
			}
		}
	case c >= '0' && c <= '9':
		n := int(c - '0')
		for {
			if c, err = r.ReadByte(); err != nil {
				return nil, err
			}
			b = append(b, c)
			if c == ':' {
				break
			}
			if c < '0' || c > '9' || n > maxReply {
				return nil, errBencode
			}
			n = n*10 + int(c-'0')
		}
		if n > maxReply {
			return nil, errBencode
		}
		s := make([]byte, n)
		if _, err := io.ReadFull(r, s); err != nil {
			return nil, err
		}
		return append(b, s...), nil
	}
	return nil, errBencode
}

// readInt appends the rest of an integer, i<digits>e.
func readInt(r *bufio.Reader, b []byte) ([]byte, error) {
	for range 21 {
		c, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		b = append(b, c)
		if c == 'e' {
			return b, nil
		}
		if (c < '0' || c > '9') && c != '-' {
			return nil, errBencode
		}
	}
	return nil, errBencode
}
