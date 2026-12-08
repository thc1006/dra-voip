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

package g0b

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// runCount is builds/<buildID>/runs-since-revert, which g0run alone
// writes: the runs measured since the revert begun at RevertStarted.
type runCount struct {
	RevertStarted time.Time `json:"revertStarted"`
	Count         int       `json:"count"`
}

func buildFile(d Deps, name string) string {
	return filepath.Join(d.StateDir, "builds", d.Build.BuildID, name)
}

// lastRevert reads labctl's revert.json of the build, whole and as read;
// nil if the build was never reverted.
func lastRevert(d Deps) (*labctl.SnapshotProgress, []byte, error) {
	b, err := os.ReadFile(buildFile(d, "revert.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var p labctl.SnapshotProgress
	if err := json.Unmarshal(b, &p); err != nil || p.BuildID != d.Build.BuildID || p.Op != labctl.OpRevert {
		return nil, nil, fmt.Errorf("revert.json does not fit build %s: %v", d.Build.BuildID, err)
	}
	return &p, b, nil
}

// readRunCount returns the runs since the last revert. A count kept for
// another revert is 0: each revert begun from scratch has a new Started,
// while a second revert to the same base keeps its generation.
func readRunCount(d Deps) (runCount, error) {
	rev, _, err := lastRevert(d)
	if err != nil {
		return runCount{}, err
	}
	c := runCount{}
	if rev != nil {
		c.RevertStarted = rev.Started
	}
	b, err := os.ReadFile(buildFile(d, "runs-since-revert"))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	var kept runCount
	if err == nil {
		err = json.Unmarshal(b, &kept)
	}
	if err != nil {
		return runCount{}, fmt.Errorf("runs-since-revert: %w", err)
	}
	if kept.RevertStarted.Equal(c.RevertStarted) {
		c.Count = kept.Count
	}
	return c, nil
}

// bumpRunCount counts one more run since the last revert; a run does it
// once its measurement starts, after the needs-revert mark.
func bumpRunCount(d Deps) error {
	c, err := readRunCount(d)
	if err != nil {
		return err
	}
	c.Count++
	return lab.WriteRecord(buildFile(d, "runs-since-revert"), c)
}

// recordRevert copies revert.json to lab/before and writes there the runs
// since that revert. revertedAt is when a complete revert finished.
func recordRevert(d Deps, rc RunContext) (revertedAt *time.Time, count int, err error) {
	before := filepath.Join(rc.Dir, "lab", "before")
	if err := os.MkdirAll(before, 0o700); err != nil {
		return nil, 0, err
	}
	rev, raw, err := lastRevert(d)
	if err != nil {
		return nil, 0, err
	}
	if rev != nil {
		if rev.State == labctl.ProgressComplete {
			revertedAt = &rev.Updated
		}
		if err := os.WriteFile(filepath.Join(before, "revert.json"), raw, 0o600); err != nil {
			return nil, 0, err
		}
	}
	c, err := readRunCount(d)
	if err == nil {
		err = lab.WriteRecord(filepath.Join(before, "runs-since-revert.json"), c)
	}
	return revertedAt, c.Count, err
}
