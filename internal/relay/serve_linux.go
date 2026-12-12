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
	"log/slog"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

// confirmBudget bounds ConfirmStart's retries, a guess until the lab measures one.
const confirmBudget = 25 * time.Second

// Serve runs the relay of epoch under protocol 2, through c, until ctx
// ends or RTPengine exits. RTPengine starts only after ConfirmStart's OK.
func Serve(ctx context.Context, e files.Endpoint, c *Client, epoch string, log *slog.Logger) error {
	_, err := retry(ctx, confirmBudget, func(ctx context.Context) (authority.Reply, error) {
		return c.Call(ctx, authority.Request{Op: authority.OpConfirmStart, Epoch: epoch})
	})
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
