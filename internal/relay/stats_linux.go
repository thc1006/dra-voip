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
	"log/slog"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
)

// statsEvery is the time between a relay's reports (other values in tests).
var statsEvery = 5 * time.Second

// statsTimeout bounds a report's wait for the node (shorter in some tests).
var statsTimeout = 2 * time.Second

// statsReporter sends ReportStats for the epoch of its gate until the
// node refuses the op, as a node that does not know it does.
type statsReporter struct {
	c       *Client
	g       *epochGate
	epoch   string
	log     *slog.Logger
	refused bool
	cancel  context.CancelFunc // of start's reports
	loop    sync.WaitGroup
}

// start reports every statsEvery until stop or the end of ctx, apart from
// Serve, which must close admission whatever the node does.
func (s *statsReporter) start(ctx context.Context) {
	ctx, s.cancel = context.WithCancel(ctx)
	s.loop.Go(func() {
		tick := time.NewTicker(statsEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.report(ctx)
			}
		}
	})
}

// stop ends start's reports, if any, and waits for the one under way.
func (s *statsReporter) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.loop.Wait()
}

// report sends the gate's totals, unless the node refused them before.
// A failed connection or Unavailable leaves the next report to try again.
func (s *statsReporter) report(ctx context.Context) {
	if s.refused {
		return
	}
	// This waits while the gate handles a request.
	stats := s.g.stats()
	ctx, cancel := context.WithTimeout(ctx, statsTimeout)
	defer cancel()
	r, err := s.c.Call(ctx, authority.Request{Op: authority.OpReportStats, Epoch: s.epoch, Stats: stats})
	if errors.Is(err, errOtherOp) || err == nil && r.Result != authority.OK && !authority.Retryable(r.Result) {
		s.refused = true
		s.log.Info("the node takes no ReportStats", "epoch", s.epoch, "result", r.Result, "detail", r.Detail, "err", err)
	}
}

// stats returns the totals of the gate and its journal, read at the
// serialization point.
func (g *epochGate) stats() authority.Stats {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.journal.Stats()
	return authority.Stats{Unknown: s.Unknown, Writes: s.Writes, WriteNs: uint64(s.WriteTime), Syncs: s.Syncs, SyncNs: uint64(s.SyncTime),
		RTP: &authority.RTPStats{Packets: g.rtp.packets, Lost: g.rtp.lost, JitterMs: g.rtp.jitterMs, JitterReports: g.rtp.reports}}
}
