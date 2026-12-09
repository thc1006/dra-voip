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

package g0a

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/topology"
)

// unblockID names T1's rule, which holds the callee's media back.
const unblockID = "unblock"

// t1Match selects what T1 holds back: c's callee's media to relay-1.
func t1Match(t topology.Topology, c Call) (string, error) {
	_, callee, err := c.check(t)
	r := t.Relays[0]
	return fmt.Sprintf("ip saddr %s udp dport %d-%d", callee.IP, r.MediaMin, r.MediaMax), err
}

// runT1 holds the callee's media back in relay-1's netns from before the
// call until delay after the connect. A delay of 0 holds nothing back.
func runT1(ctx context.Context, d deps, dir, runID string, c Call, nftclock string, delay time.Duration) (Session, error) {
	t := topology.G0a()
	if delay == 0 {
		return runSession(ctx, d, t, dir, runID, c)
	}
	match, err := t1Match(t, c)
	if err != nil {
		return Session{}, err
	}
	calleeArgs, _ := CalleeArgs(t, c) // checked by t1Match
	callerArgs, _ := CallerArgs(t, c)
	d.extra, d.nft = 1, true
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		n, err := r.startNFT(ctx, nftclock)
		if n == nil {
			return err
		}
		var release string
		if err == nil {
			release, err = n.Hold(unblockID, match)
			err = r.step("hold "+unblockID, err)
		}
		if err == nil {
			err = r.call(ctx, c, callerArgs, calleeArgs, func(ctx context.Context) error {
				return r.release(ctx, n, c, release, delay)
			})
		}
		return errors.Join(err, r.closeNFT(n))
	})
}

// release ends T1's hold delay after the connect. It reads the hold's
// counter first, as the release resets it.
func (r *runner) release(ctx context.Context, n *NFT, c Call, cmd string, delay time.Duration) error {
	at, err := r.connect(ctx, c)
	if err != nil {
		return err
	}
	r.until(at.Add(delay))
	if held, err := n.Counter(unblockID); err != nil {
		r.problem(fmt.Sprintf("counter of %s before the release: %v", unblockID, err))
	} else {
		r.logf("counter %s before the release: %d packets", unblockID, held)
	}
	return r.inject(ctx, n, unblockID, "unblock", cmd)
}
