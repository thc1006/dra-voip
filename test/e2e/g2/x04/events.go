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

package x04

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// nodeLogs names the logs of dra-voip-node's Pods on worker-a, which the
// driver streams one a file, as a deleted Pod's log is gone.
const nodeLogs = "node-worker-a-*.log"

// workerRecord returns the events of dir's nodeLogs, each once, by boot
// ID and then boottime.
func workerRecord(dir string) ([]events.Event, error) {
	files, _ := filepath.Glob(filepath.Join(dir, nodeLogs)) // the pattern is valid
	if len(files) == 0 {
		return nil, fmt.Errorf("no %s in %s: %w", nodeLogs, dir, fs.ErrNotExist)
	}
	type key struct {
		process string
		seq     uint64
	}
	seen := map[key][]byte{}
	var record []events.Event
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		evs, err := g1.ReadEvents(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
		}
		for _, e := range evs {
			k := key{e.Process, e.Seq}
			line, _ := json.Marshal(e) // ReadEvents decoded it
			old, ok := seen[k]
			if ok && !bytes.Equal(old, line) {
				return nil, fmt.Errorf("%s: event %d of process %s differs from another log's", filepath.Base(file), e.Seq, e.Process)
			}
			if !ok {
				seen[k] = line
				record = append(record, e)
			}
		}
	}
	slices.SortFunc(record, func(a, b events.Event) int {
		return cmp.Or(strings.Compare(a.BootID, b.BootID), cmp.Compare(a.Boottime, b.Boottime),
			strings.Compare(a.Process, b.Process), cmp.Compare(a.Seq, b.Seq))
	})
	return record, nil
}
