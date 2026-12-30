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

package binrpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	maxReply    = 64 << 20         // dlg.list of 12,000 dialogs with SDP of 382 bytes is 25 MB
	callTimeout = 10 * time.Second // twice the 5 s an RPC waits after a reload
)

// ErrReplyTooLarge is the error of a reply larger than the client reads.
var ErrReplyTooLarge = errors.New("reply too large")

// Client calls RPCs, one at a time, over a connection to Kamailio's ctl
// socket. Once a request is encoded, any error but a *Fault closes the
// connection, and every later call fails; dial again.
type Client struct {
	mu      sync.Mutex
	conn    net.Conn
	cookie  uint32
	err     error
	timeout time.Duration
}

// Dial connects to the ctl socket at path.
func Dial(ctx context.Context, path string) (*Client, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("binrpc: %w", err)
	}
	return &Client{conn: conn, timeout: callTimeout}, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.conn.Close() }

// Call calls method with params, each an int or a string, and returns the
// values of the reply, or an error that wraps a *Fault for a fault reply.
// It returns by the time ctx ends or ten seconds pass.
func (c *Client) Call(ctx context.Context, method string, params ...any) ([]Value, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, fmt.Errorf("binrpc: %s: connection closed after %w", method, c.err)
	}
	// Nothing is written yet, so the connection stays in use.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("binrpc: %s: %w", method, err)
	}
	c.cookie++
	msg, err := encodeRequest(c.cookie, method, params)
	if err != nil {
		return nil, fmt.Errorf("binrpc: %s: %w", method, err)
	}
	vals, err := c.roundTrip(ctx, msg)
	if err == nil {
		return vals, nil
	}
	if _, ok := errors.AsType[*Fault](err); !ok {
		c.err = err
		_ = c.conn.Close()
	}
	return nil, fmt.Errorf("binrpc: %s: %w", method, err)
}

func (c *Client) roundTrip(ctx context.Context, msg []byte) ([]Value, error) {
	if err := c.conn.SetDeadline(time.Now().Add(c.timeout)); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.conn.SetDeadline(time.Now()) })
	typ, body, err := c.exchange(msg)
	// Once started, the AfterFunc may set the deadline under a later call.
	if !stop() {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return decodeReply(typ, body)
}

// exchange writes msg and reads the type and body of the reply to it.
func (c *Client) exchange(msg []byte) (byte, []byte, error) {
	if _, err := c.conn.Write(msg); err != nil {
		return 0, nil, err
	}
	typ, n, cookie, err := readHeader(c.conn)
	if err != nil {
		return 0, nil, err
	}
	if cookie != c.cookie {
		return 0, nil, fmt.Errorf("reply to cookie %#x, want %#x", cookie, c.cookie)
	}
	if n > maxReply {
		return 0, nil, fmt.Errorf("%w: %d bytes, more than %d", ErrReplyTooLarge, n, maxReply)
	}
	body := make([]byte, n)
	_, err = io.ReadFull(c.conn, body)
	return typ, body, err
}
