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

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// UnblockID names T1's rule, which holds the callee's media back.
const UnblockID = "unblock"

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
	// For checkModules: the hold is an nft rule.
	d.rules = []string{match}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		n, err := r.startNFT(ctx, nftclock)
		if n == nil {
			return err
		}
		var release string
		if err == nil {
			release, err = n.Hold(UnblockID, match)
			err = r.step("hold "+UnblockID, err)
		}
		if err == nil {
			// The caller dials as it starts, before the run sees its prompt,
			// so the release waits for the connect beside the UAs' start.
			rctx, cancel := context.WithCancel(ctx)
			done, got := make(chan released, 1), false
			go func() { done <- r.releaseAfter(rctx, n, c, release, delay) }()
			err = r.call(ctx, c, callerArgs, calleeArgs, func(ctx context.Context) error {
				got = true
				if err := r.recordRelease(<-done); err != nil {
					return err
				}
				return r.block(ctx, nil, c, withQuery(d, nil))
			})
			cancel()
			if !got {
				<-done
			}
		}
		return errors.Join(err, r.closeNFT(n))
	})
}

// released is what T1's release saw: the connect, the hold's counter
// just before the release, and the release.
type released struct {
	at              time.Time
	connErr         error
	held            int64
	heldErr, injErr error
	in              *runjson.Injection
}

// releaseAfter ends T1's hold delay after c's connect. It reads the hold's
// counter first, as the release resets it. It runs beside the UAs' start,
// so it uses only r's deps and n.
func (r *runner) releaseAfter(ctx context.Context, n *NFT, c Call, cmd string, delay time.Duration) released {
	var out released
	out.at, out.connErr = r.waitConnect(ctx, c)
	if out.connErr != nil {
		return out
	}
	r.until(out.at.Add(delay))
	if out.injErr = ctx.Err(); out.injErr != nil {
		return out
	}
	out.held, out.heldErr = n.Counter(UnblockID)
	in, err := n.Inject(UnblockID, "unblock", cmd)
	out.in, out.injErr = &in, err
	return out
}

// recordRelease records what releaseAfter saw, as connect and inject do.
func (r *runner) recordRelease(rel released) error {
	r.rec.Call.Connect = rel.at
	if err := r.step("call connect", rel.connErr); err != nil {
		return err
	}
	switch {
	case rel.in == nil:
		return r.step("inject "+UnblockID, rel.injErr)
	case rel.heldErr != nil:
		r.problem(fmt.Sprintf("counter of %s before the release: %v", UnblockID, rel.heldErr))
	default:
		r.logf("counter %s before the release: %d packets", UnblockID, rel.held)
	}
	return r.recordInjection(*rel.in, rel.injErr)
}
