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
	"fmt"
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

// Authorize asks dra-voip-node for an epoch through c. It retries
// Unavailable and failed connections, each attempt on a new connection;
// any other result ends it, and so does the end of retryBudget or of ctx,
// even during an attempt. The connection that got the epoch stays open.
func Authorize(ctx context.Context, c *Client) (string, error) {
	end := time.Now().Add(retryBudget)
	actx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	wait := firstRetry
	for {
		r, err := c.Call(actx, authority.Request{Op: authority.OpAuthorizeStart})
		if err == nil && r.Result == authority.OK {
			return r.Epoch, nil
		}
		_ = c.Close()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err == nil {
			err = fmt.Errorf("%s: %s", r.Result, r.Detail)
			if !authority.Retryable(r.Result) {
				return "", err
			}
		}
		if time.Now().Add(wait).After(end) {
			return "", fmt.Errorf("no epoch within %v: %w", retryBudget, err)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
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
