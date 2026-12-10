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
	"fmt"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

// AuthorizeStart's retries: the first after 0.5 s, each wait twice the
// last up to 5 s, for 120 s in all.
const (
	firstRetry  = 500 * time.Millisecond
	maxRetry    = 5 * time.Second
	retryBudget = 120 * time.Second
)

// Authorize asks dra-voip-node for an epoch on connections from dial. It
// retries Unavailable and failed connections; any other result ends it,
// and so does the end of retryBudget or of ctx, even during an attempt.
// The connection it returns holds the epoch while it stays open.
func Authorize(ctx context.Context, dial func(context.Context) (net.Conn, error)) (net.Conn, string, error) {
	end := time.Now().Add(retryBudget)
	actx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	wait := firstRetry
	for {
		c, r, err := AuthorizeOnce(actx, dial)
		if err == nil && r.Result == authority.OK {
			return c, r.Epoch, nil
		}
		if c != nil {
			_ = c.Close()
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if err == nil {
			err = fmt.Errorf("%s: %s", r.Result, r.Detail)
			if !authority.Retryable(r.Result) {
				return nil, "", err
			}
		}
		if time.Now().Add(wait).After(end) {
			return nil, "", fmt.Errorf("no epoch within %v: %w", retryBudget, err)
		}
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetry)
	}
}

// AuthorizeOnce sends one AuthorizeStart and reads the reply within
// authority.RequestTimeout and before ctx ends.
func AuthorizeOnce(ctx context.Context, dial func(context.Context) (net.Conn, error)) (net.Conn, authority.Reply, error) {
	var r authority.Reply
	c, err := dial(ctx)
	if err != nil {
		return nil, r, err
	}
	deadline := time.Now().Add(authority.RequestTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := c.SetDeadline(deadline); err != nil {
		return c, r, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })
	defer stop()
	if _, err := c.Write(authority.EncodeRequest(authority.Request{V: 1, Op: authority.OpAuthorizeStart})); err != nil {
		return c, r, err
	}
	line, err := bufio.NewReaderSize(io.LimitReader(c, authority.MaxMessage+1), authority.MaxMessage+1).ReadSlice('\n')
	if err != nil {
		return c, r, fmt.Errorf("reading the reply: %w", err)
	}
	if r, err = authority.DecodeReply(line[:len(line)-1]); err != nil {
		return c, r, err
	}
	if r.Op != authority.OpAuthorizeStart {
		return c, r, fmt.Errorf("reply to op %q", r.Op)
	}
	// A reply read as ctx ends is too late, and the AfterFunc could still
	// set its deadline after the one below.
	if !stop() {
		return c, r, ctx.Err()
	}
	return c, r, c.SetDeadline(time.Time{})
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
