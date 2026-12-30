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

package executor

import (
	"context"
	"time"

	"github.com/thc1006/dra-voip/internal/metrics"
)

// reinviteEvery is how often the executor reads the re-INVITE failures.
const reinviteEvery = 10 * time.Second

// countReinvites sets metrics.ReinviteFailures, every reinviteEvery, to the
// sums over the sets of g2.cfg's resf and resu.
func (e *Executor) countReinvites(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.readErr != nil || time.Since(e.reinvitesRead) < reinviteEvery {
		return nil
	}
	sums := map[string]float64{}
	for result, table := range map[string]string{"failed": "resf", "unknown": "resu"} {
		sets, err := e.dump(ctx, table)
		if err != nil {
			return err
		}
		sums[result] = 0
		for _, n := range sets {
			sums[result] += float64(n.Int)
		}
	}
	metrics.ReinviteFailures.Set(sums)
	e.reinvitesRead = time.Now()
	return nil
}
