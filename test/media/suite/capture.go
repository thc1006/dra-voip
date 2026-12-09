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

package suite

import (
	"context"
	"fmt"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Capturer captures run r in dir/RUN-ID, dir the suite's, and returns RUN-ID.
type Capturer func(ctx context.Context, dir string, r Run) (runjson.RunID, error)

// Capture captures in order each run of the suite in dir that has no run
// ID yet, and saves suite.json after each. It stops at the first that
// fails, which pauses the suite: a later Capture goes on from there.
func Capture(ctx context.Context, dir string, capture Capturer) error {
	s, err := Load(dir)
	if err != nil {
		return err
	}
	for i, r := range s.Runs {
		if r.RunID != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		id, err := capture(ctx, dir, r)
		if err != nil {
			return fmt.Errorf("%s %s attempt %d: %w", r.CaseID, r.Variant, r.Attempt, err)
		}
		s.Runs[i].RunID = id
		if err := s.Save(dir); err != nil {
			return err
		}
	}
	return nil
}
