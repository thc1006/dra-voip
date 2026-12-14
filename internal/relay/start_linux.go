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
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

// Retries of a request to the node: the first after 0.5 s, each wait
// twice the last up to 5 s; AuthorizeStart's for 120 s in all.
const (
	firstRetry  = 500 * time.Millisecond
	maxRetry    = 5 * time.Second
	retryBudget = 120 * time.Second
)

// Authorize asks dra-voip-node for an epoch through c within retryBudget,
// each attempt on a new connection. The connection that got the epoch
// stays open.
func Authorize(ctx context.Context, c *Client) (string, error) {
	r, err := retry(ctx, retryBudget, func(ctx context.Context) (authority.Reply, error) {
		r, err := c.Call(ctx, authority.Request{Op: authority.OpAuthorizeStart})
		if err == nil && r.Result != authority.OK {
			_ = c.Close()
		}
		return r, err
	})
	if err != nil {
		return "", err
	}
	return r.Epoch, nil
}

// retry calls try until it returns OK or errUnconfirmed. It retries Unavailable and failed
// connections; any other result ends it, and so does the end of budget or
// of ctx, even during an attempt.
func retry(ctx context.Context, budget time.Duration, try func(context.Context) (authority.Reply, error)) (authority.Reply, error) {
	end := time.Now().Add(budget)
	actx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	wait := firstRetry
	for {
		r, err := try(actx)
		if err == nil && r.Result == authority.OK || errors.Is(err, errUnconfirmed) {
			return r, err
		}
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		if err == nil {
			err = fmt.Errorf("%s: %s", r.Result, r.Detail)
			if !authority.Retryable(r.Result) {
				return r, err
			}
		}
		if time.Now().Add(wait).After(end) {
			return r, fmt.Errorf("no OK within %v: %w", budget, err)
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetry)
	}
}

// Reconnect keeps c connected until ctx ends: when the connection ends,
// as when dra-voip-node restarts, it dials again after firstRetry and then
// waits twice as long each time up to maxRetry, so that the node's pushes
// reach the relay again. A request sent meanwhile dials too.
func (c *Client) Reconnect(ctx context.Context) {
	wait := firstRetry
	for {
		c.mu.Lock()
		err := c.connect(ctx)
		n := c.conn
		c.mu.Unlock()
		if err == nil {
			wait = firstRetry
			select {
			case <-ctx.Done():
				return
			case <-n.ended:
			}
			c.mu.Lock()
			if c.conn == n {
				c.conn = nil
			}
			c.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetry)
	}
}

// BindGate binds the gate's UDP socket without SO_REUSEADDR, so that any
// socket already on the port makes the bind fail.
func BindGate(l files.EndpointListener) (*net.UDPConn, error) {
	if l.Transport != "UDP" {
		return nil, fmt.Errorf("gateIngress transport %s, not UDP", l.Transport)
	}
	ip, err := netip.ParseAddr(l.BindIP)
	if err != nil {
		return nil, err
	}
	return net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, uint16(l.Port))))
}
