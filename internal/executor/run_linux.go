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
	"errors"
	"log/slog"

	"github.com/thc1006/dra-voip/internal/controller"
)

// Run answers, until ctx ends, the witness request of each record that
// comes on records with a nonce its witness lacks. A witness that is not
// written is logged; the record comes again at the watch's next resync.
func (e *Executor) Run(ctx context.Context, records <-chan controller.Ownership, log *slog.Logger) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case o, ok := <-records:
			if !ok {
				return errors.New("the watch of EndpointOwnerships ended")
			}
			if o.RequestNonce == "" || o.RequestNonce == o.WitnessNonce {
				continue
			}
			if err := e.Witness(ctx, o.Name); err != nil {
				log.Warn("witness not written", "record", o.Name, "err", err)
			}
		}
	}
}
