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
	"maps"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
)

// maxIngress bounds a request from Kamailio: a re-INVITE offer's 893 bytes and 25%.
const maxIngress = 1117

// maxRequest is the largest NG message the gate sends to RTPengine, which
// closes its TCP NG connection on more than 1024 bytes of a partial one.
const maxRequest = 1024

// maxReply bounds a whole reply from RTPengine, list and query pages included.
const maxReply = 64 << 10

// maxDatagram is the most one IPv4 UDP datagram to Kamailio can carry.
const maxDatagram = 65507

// maxDepth bounds the nesting of a reply's lists and dictionaries.
const maxDepth = 32

// maxQueued bounds the NG requests that wait for the gate.
const maxQueued = 64

// Gate sends each NG request on udp unchanged to RTPengine on backend, one
// at a time, and the reply back, or an error if either cannot go. It
// returns when either connection fails; it never reconnects.
func Gate(udp *net.UDPConn, backend net.Conn, log *slog.Logger) error {
	b := ngBackend{backend, bufio.NewReader(backend), log}
	return serveNG(udp, log, 0, func(req *ngRequest) error {
		msg, err := encodeRequest(req.cookie, req.v)
		if err != nil {
			return err
		}
		r, err := b.exchange(req.cookie, msg)
		if errors.Is(err, errReplyOver) {
			r, err = errorReply(err), nil
		}
		if err == nil {
			req.send(r)
		}
		return err
	})
}

// An ngRequest is an NG request from Kamailio. Past its deadline, counted
// from when the gate read it, Kamailio gets an error in place of a reply.
type ngRequest struct {
	cookie string
	v      any
	send   func(any) // sends Kamailio its first reply only
	timer  *time.Timer
	taken  atomic.Bool // by the gate to send it, or by the timer
	quiet  bool        // a rollback: Kamailio gets no error at its deadline
	over   atomic.Bool // answered or past its deadline
}

// newRequest returns the request v, read now under cookie, with its deadline
// if it has one (deadline > 0).
func newRequest(cookie string, v any, send func(any), deadline time.Duration) *ngRequest {
	d, _ := v.(dict)
	var once sync.Once
	req := &ngRequest{cookie: cookie, v: v, quiet: get(d, "dra-op") != nil}
	req.send = func(v any) {
		once.Do(func() {
			req.over.Store(true)
			send(v)
		})
	}
	if deadline > 0 {
		req.timer = time.AfterFunc(deadline, func() { req.expire(deadline) })
	}
	return req
}

// take reports whether req is still within its deadline. If not, the gate
// sends only a delete or a rollback.
func (req *ngRequest) take() bool { return req.taken.CompareAndSwap(false, true) }

// expire answers Kamailio at req's deadline. Kamailio takes an error to a
// rollback for a refusal and restores the call, so a rollback gets none.
func (req *ngRequest) expire(deadline time.Duration) {
	taken := req.take()
	switch {
	case req.quiet:
		req.over.Store(true)
	case taken:
		req.send(errorReply(fmt.Errorf("NG request not sent within %v", deadline)))
	default:
		req.send(unknownReply(deadline))
	}
}

// unknownReply is the reply at deadline to a request the gate took to send.
func unknownReply(deadline time.Duration) dict {
	return errorReply(fmt.Errorf("no NG reply within %v, outcome unknown", deadline))
}

// stop keeps req's deadline from passing and reports whether the gate may
// answer req: not past its deadline, and, if it has one, not twice.
func (req *ngRequest) stop() bool { return req.timer == nil || req.timer.Stop() }

// reply sends Kamailio v, unless req's deadline has passed.
func (req *ngRequest) reply(v any) {
	if req.stop() {
		req.send(v)
	}
}

// serveNG has handle answer the NG requests that come to udp, one at a time
// in the order read, until either fails. A request still queued at its
// deadline, if it has one (deadline > 0), is answered with an error then,
// and so is the request that handle failed on, unless it was answered.
func serveNG(udp *net.UDPConn, log *slog.Logger, deadline time.Duration, handle func(*ngRequest) error) error {
	reqs, read := make(chan *ngRequest, maxQueued), make(chan error, 1)
	go func() { read <- readRequests(udp, log, deadline, reqs) }()
	for {
		var req *ngRequest
		select {
		case err := <-read:
			return err
		case req = <-reqs:
		}
		err := handle(req)
		if err != nil && !errors.Is(err, errOverRequest) {
			err = fmt.Errorf("NG backend: %w", err)
			// As expire does, this leaves a rollback without a reply.
			if !req.quiet {
				req.send(errorReply(fmt.Errorf("%w, outcome unknown", err)))
			}
			return err
		}
		if err != nil {
			log.Warn("NG request refused", "cookie", req.cookie, "err", err)
			req.reply(errorReply(err))
		}
	}
}

// readRequests queues the NG requests read from udp on reqs and refuses
// those it cannot queue, until udp fails. It drops a copy of a request that
// is not over: Kamailio sends one under the same cookie, and would take an
// error to the copy for the reply to the request.
func readRequests(udp *net.UDPConn, log *slog.Logger, deadline time.Duration, reqs chan<- *ngRequest) error {
	type datagram struct {
		from netip.AddrPort
		msg  string
	}
	open := map[datagram]*ngRequest{}
	buf := make([]byte, maxIngress+1)
	for {
		n, from, err := udp.ReadFromUDPAddrPort(buf)
		if err != nil {
			return err
		}
		maps.DeleteFunc(open, func(_ datagram, r *ngRequest) bool { return r.over.Load() })
		dg := datagram{from, string(buf[:n])}
		if open[dg] != nil {
			continue
		}
		// The TCP stream has no framing but the messages: send exactly one.
		req := bufio.NewReader(bytes.NewReader(buf[:n]))
		cookie, v, err := readNG(req)
		switch {
		case n > maxIngress:
			err = fmt.Errorf("NG request over %d bytes", maxIngress)
		case err != nil:
			err = fmt.Errorf("not an NG message: %w", err)
		case req.Buffered() > 0:
			err = errors.New("more than one NG message")
		}
		reply := func(v any) {
			msg := encodeNG(cookie, v)
			if len(msg) > maxDatagram {
				err := fmt.Errorf("NG reply over %d bytes, outcome unknown", maxDatagram)
				log.Warn("NG reply not sent", "to", from, "err", err)
				msg = encodeNG(cookie, errorReply(err))
			}
			if _, err := udp.WriteToUDPAddrPort(msg, from); err != nil {
				log.Warn("NG reply not sent", "to", from, "err", err)
			}
		}
		if err == nil {
			d, _ := v.(dict)
			if err := fault.PointCall(fault.GateRequestRead, value(d, "command"), value(d, "call-id")); err != nil {
				return err
			}
			r := newRequest(cookie, v, reply, deadline)
			select {
			case reqs <- r:
				open[dg] = r
				continue
			default:
				// Through r, so that its timer does not answer as well.
				err, reply = errors.New("NG queue full"), r.reply
			}
		}
		log.Warn("NG request refused", "from", from, "err", err)
		// Without a cookie, Kamailio could not match a reply.
		if cookie != "" {
			reply(errorReply(err))
		}
	}
}

// errorReply is the NG reply that refuses a request for err.
func errorReply(err error) dict {
	return dict{{"result", "error"}, {"error-reason", err.Error()}}
}

// ngBackend is the gate's TCP NG connection to RTPengine.
type ngBackend struct {
	conn net.Conn
	r    *bufio.Reader
	log  *slog.Logger
}

// encodeRequest returns req under cookie as the gate sends it to RTPengine,
// or errOverRequest.
func encodeRequest(cookie string, req any) ([]byte, error) {
	msg := encodeNG(cookie, req)
	if len(msg) > maxRequest {
		return nil, errOverRequest
	}
	return msg, nil
}

// exchange sends msg to RTPengine and returns the reply to cookie, or
// errReplyOver when the reply was too large to keep.
func (b ngBackend) exchange(cookie string, msg []byte) (any, error) {
	if _, err := b.conn.Write(msg); err != nil {
		return nil, err
	}
	return b.reply(cookie)
}

// reply reads up to RTPengine's reply to cookie and returns it, as exchange does.
func (b ngBackend) reply(cookie string) (any, error) {
	for {
		c, reply, err := readNG(b.r)
		if errors.Is(err, errTooLarge) {
			b.log.Warn("NG reply dropped", "cookie", c, "err", err)
			reply, err = nil, errReplyOver
		}
		if err != nil || c == cookie {
			return reply, err
		}
		b.log.Warn("NG message from the backend for another cookie, dropped", "cookie", c)
	}
}

var errBencode = errors.New("bad bencode")

var errOverRequest = fmt.Errorf("NG request over %d bytes for RTPengine", maxRequest)

var errReplyOver = fmt.Errorf("NG reply over %d bytes, outcome unknown", maxReply)

var errTooLarge = fmt.Errorf("NG message over %d bytes", maxReply)

// A dict is a bencode dictionary, its entries in the order read.
type dict []entry

// An entry's val, like a list's values, is a string, int64, []any or dict.
type entry struct {
	key string
	val any
}

// readNG reads one TCP NG message, a cookie, a space and a bencoded value;
// the stream has no other framing.
func readNG(r *bufio.Reader) (string, any, error) {
	b, err := r.ReadSlice(' ')
	if err != nil {
		return "", nil, err
	}
	if len(b) == 1 {
		return "", nil, errors.New("NG message without a cookie")
	}
	cookie := string(b[:len(b)-1])
	n := len(b)
	v, err := readValue(r, &n, 0)
	if err == nil && n > maxReply {
		err = errTooLarge
	}
	return cookie, v, err
}

// readValue reads one bencoded value from r; n counts the bytes read. Past
// maxReply it reads on to the value's end but keeps nothing.
func readValue(r *bufio.Reader, n *int, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errBencode
	}
	c, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	*n++
	switch {
	case c == 'i':
		return readInt(r, n, 'e')
	case c == 'l':
		return readList(r, n, depth)
	case c == 'd':
		l, err := readList(r, n, depth)
		if err != nil || *n > maxReply {
			return nil, err
		}
		if len(l)%2 != 0 {
			return nil, errBencode
		}
		d := make(dict, 0, len(l)/2)
		for i := 0; i < len(l); i += 2 {
			k, ok := l[i].(string)
			if !ok {
				return nil, errBencode
			}
			d = append(d, entry{k, l[i+1]})
		}
		return d, nil
	case c >= '0' && c <= '9':
		_ = r.UnreadByte()
		*n--
		size, err := readInt(r, n, ':')
		if err != nil {
			return nil, err
		}
		if size > int64(maxReply-*n) {
			// Once past maxReply, only the end of the message matters.
			*n = maxReply + 1
			_, err := r.Discard(int(size))
			return nil, err
		}
		*n += int(size)
		s := make([]byte, size)
		if _, err := io.ReadFull(r, s); err != nil {
			return nil, err
		}
		return string(s), nil
	}
	return nil, errBencode
}

// readList reads values up to the 'e' that ends a list or a dictionary.
func readList(r *bufio.Reader, n *int, depth int) ([]any, error) {
	var l []any
	for {
		next, err := r.Peek(1)
		if err != nil {
			return nil, err
		}
		if next[0] == 'e' {
			_, _ = r.ReadByte()
			*n++
			return l, nil
		}
		v, err := readValue(r, n, depth+1)
		if err != nil {
			return nil, err
		}
		if *n <= maxReply {
			l = append(l, v)
		}
	}
}

// readInt reads an integer up to end in the one form bencode allows, the
// form strconv.FormatInt writes: no "+", "-0" or leading zero.
func readInt(r *bufio.Reader, n *int, end byte) (int64, error) {
	b, err := r.ReadSlice(end)
	if err != nil {
		return 0, err
	}
	*n += len(b)
	s := string(b[:len(b)-1])
	i, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(i, 10) != s {
		return 0, errBencode
	}
	return i, nil
}

// encodeNG returns the NG message of cookie and v.
func encodeNG(cookie string, v any) []byte {
	return appendValue([]byte(cookie+" "), v)
}

// appendValue appends v, bencoded, to b.
func appendValue(b []byte, v any) []byte {
	switch v := v.(type) {
	case string:
		b = strconv.AppendInt(b, int64(len(v)), 10)
		return append(append(b, ':'), v...)
	case int64:
		return append(strconv.AppendInt(append(b, 'i'), v, 10), 'e')
	case []any:
		b = append(b, 'l')
		for _, x := range v {
			b = appendValue(b, x)
		}
		return append(b, 'e')
	case dict:
		b = append(b, 'd')
		for _, e := range v {
			b = appendValue(appendValue(b, e.key), e.val)
		}
		return append(b, 'e')
	}
	panic(fmt.Sprintf("no bencode for %T", v))
}
