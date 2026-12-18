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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LinkStatsFiles hold the bridge's ip -s -j link output when the capture
// starts and once it has stopped, or {"error": ...} when it was not read.
// tx_dropped counts what the bridge did not hand to a port: a violation
// seen in the capture may then not have reached the UA.
var LinkStatsFiles = [2]string{"capture/link-stats-before.json", "capture/link-stats-after.json"}

// recordLinkStats saves bridge's link statistics to file. A failed read is
// saved as the error and does not fail the run; a failed write does.
func (s *session) recordLinkStats(ctx context.Context, bridge, file string) error {
	out, err := s.rt.InNetns(ctx, "ip", "-s", "-j", "link", "show", bridge)
	if err != nil {
		s.logf("record %s: %v", file, err)
		err = errors.New(s.masked(err.Error()))
	}
	return WriteLinkStats(filepath.Join(s.dir, file), bridge, out, err)
}

// WriteLinkStats writes out, bridge's ip -s -j link output, to path, or
// {"error": ...} when readErr is set or out holds no tx_dropped.
func WriteLinkStats(path, bridge string, out []byte, readErr error) error {
	if readErr == nil {
		_, readErr = txDropped(out)
	}
	if readErr != nil {
		out, _ = json.Marshal(map[string]string{"error": "ip -s -j link show " + bridge + ": " + readErr.Error()})
	}
	return os.WriteFile(path, out, 0o644)
}

// txDropped returns stats64.tx.dropped of the one link in ip -s -j link
// output.
func txDropped(b []byte) (int64, error) {
	var links []struct {
		Stats64 *struct {
			TX struct {
				Dropped *int64 `json:"dropped"`
			} `json:"tx"`
		} `json:"stats64"`
	}
	if err := json.Unmarshal(b, &links); err != nil {
		var saved struct{ Error string }
		if json.Unmarshal(b, &saved) == nil && saved.Error != "" {
			return 0, errors.New(saved.Error)
		}
		return 0, err
	}
	if len(links) != 1 || links[0].Stats64 == nil || links[0].Stats64.TX.Dropped == nil {
		return 0, errors.New("no stats64.tx.dropped of one link")
	}
	return *links[0].Stats64.TX.Dropped, nil
}

// readTxDropped returns tx_dropped from both link statistics files in
// dir, as LinkStatsFiles.
func readTxDropped(dir string, files [2]string) ([2]int64, error) {
	var n [2]int64
	for i, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err == nil {
			n[i], err = txDropped(b)
		}
		if err != nil {
			return n, fmt.Errorf("%s: %w", f, err)
		}
	}
	return n, nil
}

// linkStatsCheck is the smoke check run.json names link-stats: without
// it, a capture record lacks txDropped.
func linkStatsCheck(dir string) Check {
	n, err := readTxDropped(dir, LinkStatsFiles)
	if err != nil {
		return Check{Name: "link-stats", Err: err}
	}
	return Check{Name: "link-stats", Detail: fmt.Sprintf("bridge tx_dropped %d before, %d after", n[0], n[1])}
}
