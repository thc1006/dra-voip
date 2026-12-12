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
	"log/slog"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

// confirmBudget bounds ConfirmStart's retries, a guess until the lab measures one.
const confirmBudget = 25 * time.Second

// Serve runs the relay of epoch under protocol 2, through c, until ctx
// ends or RTPengine exits. RTPengine starts only after ConfirmStart's OK.
// A drain that comes before ConfirmStart is sent ends Serve at once: the
// node then cleans the unconfirmed block.
func Serve(ctx context.Context, e files.Endpoint, c *Client, epoch string, log *slog.Logger) error {
	if ctx.Err() != nil || drainPushed(c, epoch) {
		log.Info("drained before ConfirmStart", "epoch", epoch)
		return nil
	}
	// From here a drain waits for the reply: RTPengine starts on OK, as
	// the drain needs its answer (design L513). Unavailable means the node
	// did not commit, so after SIGTERM only a lost reply is sent again.
	unavailable := false
	_, err := retry(context.WithoutCancel(ctx), confirmBudget, func(rctx context.Context) (authority.Reply, error) {
		if unavailable && ctx.Err() != nil {
			return authority.Reply{}, errUnconfirmed
		}
		r, err := c.Call(rctx, authority.Request{Op: authority.OpConfirmStart, Epoch: epoch})
		unavailable = err == nil && r.Result == authority.Unavailable
		if unavailable && ctx.Err() != nil {
			return r, errUnconfirmed
		}
		return r, err
	})
	if errors.Is(err, errUnconfirmed) {
		log.Info("drained before the node confirmed the epoch", "epoch", epoch)
		return nil
	}
	if err != nil {
		return fmt.Errorf("ConfirmStart: %w", err)
	}
	rtp, err := startRTPengine(e)
	if err != nil {
		return err
	}
	defer rtp.stop(log)
	log.Info("rtpengine started", "pid", rtp.cmd.Process.Pid)
	select {
	case <-ctx.Done():
		return nil
	case <-rtp.exited:
		return fmt.Errorf("rtpengine exited: %v", rtp.err)
	}
}

// errUnconfirmed ends ConfirmStart's retries after a SIGTERM that came
// while the node had answered Unavailable.
var errUnconfirmed = errors.New("drained before the node confirmed the epoch")

// drainPushed reads the pushes that wait and reports whether one asks to
// drain epoch.
func drainPushed(c *Client, epoch string) bool {
	drain := false
	for {
		select {
		case p := <-c.Pushes():
			drain = drain || p.Push == authority.PushDrainRequest && p.Epoch == epoch
		default:
			return drain
		}
	}
}
