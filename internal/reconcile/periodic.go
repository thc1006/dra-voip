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

package reconcile

import (
	"context"
	"time"
)

// Period is the interval of the periodic check.
const Period = 5 * time.Second

// heartbeatPeriod is how often the periodic check writes a heartbeat.
const heartbeatPeriod = 10 * time.Second

// Periodic runs a round every period until ctx ends: it syncs the
// tightenings, then calls round, which moves the node's deadlines on.
// After a round that succeeds, it writes a heartbeat once heartbeatPeriod
// has passed since the last one, less half a period: a tick may come a
// little late, and the one heartbeatPeriod after it is then a little
// short. A failure is logged and the next round runs.
func (r *Reconciler) Periodic(ctx context.Context, period time.Duration, round func(context.Context) error) error {
	t := r.Clock.NewTicker(period)
	defer t.Stop()
	var now, beat time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now = <-t.C():
		}
		if err := r.SyncTightenings(ctx); err != nil {
			r.Log.Warn("tightenings not synced", "record", r.Name, "err", err)
		}
		if err := round(ctx); err != nil {
			r.Log.Warn("periodic round failed", "record", r.Name, "err", err)
			continue
		}
		if now.Sub(beat) < heartbeatPeriod-period/2 {
			continue
		}
		if err := r.heartbeat(ctx); err != nil {
			r.Log.Warn("heartbeat not written", "record", r.Name, "err", err)
			continue
		}
		beat = now
	}
}
