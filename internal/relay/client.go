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
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"

	"github.com/thc1006/dra-voip/internal/authority"
)

// pushQueue bounds the pushes that wait to be taken.
const pushQueue = 8

// errOtherOp marks a reply that does not carry the request's op.
var errOtherOp = errors.New("reply to another op")

// Client is the relay's connection to dra-voip-node. It sends one request
// at a time, each with its protocol v, and dials when it has no
// connection. A reader hands the node's pushes to Pushes and never waits
// for them to be taken.
type Client struct {
	dial   func(context.Context) (net.Conn, error)
	v      int
	pushes chan authority.Push
	qmu    sync.Mutex // one queue at a time, as an old reader may still run

	mu   sync.Mutex // held for a request and its reply
	conn *nodeConn
}

// nodeConn is a connection and the replies its reader read. The reader
// sets err and then closes replies when it ends.
type nodeConn struct {
	net.Conn
	replies chan authority.Reply
	err     error
	ended   chan struct{} // closed when the reader ends
}

// NewClient returns a client of protocol v on connections from dial.
func NewClient(dial func(context.Context) (net.Conn, error), v int) *Client {
	return &Client{dial: dial, v: v, pushes: make(chan authority.Push, pushQueue)}
}

// Pushes returns the node's pushes, those of each kind in the order they
// came. Pushes of different kinds keep their order too, unless Pushes was
// full and was read while the reader refilled it.
func (c *Client) Pushes() <-chan authority.Push { return c.pushes }

// Call sends r with the client's v and returns the reply, within
// authority.RequestTimeout and before ctx ends. A call that gets no
// reply closes the connection, so that a late reply answers nothing.
func (c *Client) Call(ctx context.Context, r authority.Request) (authority.Reply, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.connect(ctx); err != nil {
		return authority.Reply{}, err
	}
	r.V = c.v
	rep, err := c.conn.call(ctx, r)
	if err != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	return rep, err
}

// connect dials, with c.mu held, when c has no connection.
func (c *Client) connect(ctx context.Context) error {
	if c.conn != nil {
		return nil
	}
	conn, err := c.dial(ctx)
	if err != nil {
		return err
	}
	c.conn = &nodeConn{Conn: conn, replies: make(chan authority.Reply, 1), ended: make(chan struct{})}
	go c.read(c.conn)
	return nil
}

func (n *nodeConn) call(ctx context.Context, r authority.Request) (authority.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, authority.RequestTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := n.SetWriteDeadline(deadline); err != nil {
		return authority.Reply{}, err
	}
	if _, err := n.Write(authority.EncodeRequest(r)); err != nil {
		return authority.Reply{}, err
	}
	select {
	case <-ctx.Done():
		return authority.Reply{}, fmt.Errorf("reading the reply: %w", ctx.Err())
	case rep, ok := <-n.replies:
		if !ok {
			return rep, fmt.Errorf("reading the reply: %w", n.err)
		}
		if rep.Op != r.Op {
			return rep, fmt.Errorf("%w %q", errOtherOp, rep.Op)
		}
		return rep, nil
	}
}

// Close closes the connection; a later Call dials again.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

// read reads n until a line fails: a push, which has a push key (decision
// 4), goes to Pushes, and a reply to n.replies.
func (c *Client) read(n *nodeConn) {
	defer close(n.ended)
	defer close(n.replies)
	defer func() { _ = n.Close() }()
	r := bufio.NewReaderSize(n, authority.MaxMessage+1)
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			n.err = err
			return
		}
		line = line[:len(line)-1]
		var keys map[string]json.RawMessage
		_ = json.Unmarshal(line, &keys)
		if _, ok := keys["push"]; ok {
			p, err := authority.DecodePush(line)
			if err != nil {
				n.err = err
				return
			}
			c.queue(p)
			continue
		}
		rep, err := authority.DecodeReply(line)
		if err != nil {
			n.err = err
			return
		}
		select {
		case n.replies <- rep:
		default:
			n.err = errors.New("a second reply to one request")
			return
		}
	}
}

// queue hands p to Pushes without waiting. When Pushes is full, it keeps
// the latest push of each kind: the node pushes a state, again on each
// change, so the latest tells all.
func (c *Client) queue(p authority.Push) {
	c.qmu.Lock()
	defer c.qmu.Unlock()
	select {
	case c.pushes <- p:
		return
	default:
	}
	var all []authority.Push
	for range pushQueue {
		select {
		case q := <-c.pushes:
			all = append(all, q)
		default:
		}
	}
	all = append(all, p)
	for i, q := range all {
		// No other send runs meanwhile, and the kinds are fewer than pushQueue.
		if !slices.ContainsFunc(all[i+1:], func(o authority.Push) bool { return o.Push == q.Push }) {
			c.pushes <- q
		}
	}
}
