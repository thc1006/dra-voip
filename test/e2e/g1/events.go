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

package g1

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
)

// ReadEvents returns the event record in the log of dra-voip-node or of
// D11-G1's observer. A hard reset can leave zeros where the last lines of
// the boot before were, and the next boot's first line follows them;
// that line is read without the zeros. When kubelet cannot read a log, or
// the rest of it, kubectl logs can exit 0 with a last line that says so.
// Only that line, or one that a kill cut, has no newline. With an error
// come the events before the line that it is about.
func ReadEvents(log io.Reader) ([]events.Event, error) {
	var out []events.Event
	r := bufio.NewReader(log)
	for {
		text, err := r.ReadString('\n')
		switch {
		case errors.Is(err, io.EOF) && text == "":
			return out, nil
		case errors.Is(err, io.EOF):
			return out, fmt.Errorf("the log ends in %q without a newline", text)
		case err != nil:
			return nil, err
		}
		line, ok := strings.CutPrefix(strings.TrimLeft(text, "\x00"), events.Prefix)
		if !ok {
			continue
		}
		var e events.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return out, fmt.Errorf("event line %q: %w", line, err)
		}
		out = append(out, e)
	}
}

// gap returns the place in record, from 1, of the first event that neither
// follows the one before it nor starts a process, or 0 without one.
func gap(record []events.Event) int {
	var last events.Event
	for i, e := range record {
		if e.Seq != 1 && (e.Process != last.Process || e.Seq != last.Seq+1) {
			return i + 1
		}
		last = e
	}
	return 0
}

// noGap reports whether record has no gap, and voids c when it has one.
func (c *check) noGap(record []events.Event) bool {
	i := gap(record)
	if i > 0 {
		c.voidf("observation-requirement", "event %d is missing from the record", i)
	}
	return i == 0
}

// untilGap returns the events of record before its first gap, and whether
// it has none; a gap voids c.
func (c *check) untilGap(record []events.Event) ([]events.Event, bool) {
	if c.noGap(record) {
		return record, true
	}
	return record[:gap(record)-1], false
}

// Whole returns the boottime up to which no process of record lost an
// event, and why: a gap in a process's sequence numbers, or a process,
// not the last, that wrote no stop. An empty record, or one of two boots,
// is whole nowhere. The processes may come in any order. It cannot see a
// process that is not in record at all, or events lost at the end of the
// last process.
func Whole(record []events.Event) (int64, string) {
	if len(record) == 0 {
		return math.MinInt64, "the record has no events"
	}
	for _, e := range record {
		if e.BootID != record[0].BootID {
			return math.MinInt64, fmt.Sprintf("the record holds boots %s and %s", record[0].BootID, e.BootID)
		}
	}
	// crictl ps, for one, lists the newest container first.
	record = slices.SortedStableFunc(slices.Values(record), func(a, b events.Event) int { return cmp.Compare(a.Boottime, b.Boottime) })
	complete, lost := int64(math.MaxInt64), ""
	seq, last, stopped := map[string]uint64{}, map[string]int64{}, map[string]bool{}
	var procs []string
	for _, e := range record {
		if e.Seq != seq[e.Process]+1 && last[e.Process] < complete {
			complete, lost = last[e.Process], fmt.Sprintf("process %s lost the events before its event %d", e.Process, e.Seq)
		}
		if seq[e.Process] == 0 {
			procs = append(procs, e.Process)
		}
		seq[e.Process], last[e.Process] = e.Seq, e.Boottime
		stopped[e.Process] = stopped[e.Process] || e.Kind == "stop"
	}
	// The log of a process that wrote no stop may have ended before the
	// process did; the last process still runs.
	for i, p := range procs[:max(len(procs)-1, 0)] {
		if !stopped[p] && last[p] < complete {
			complete, lost = last[p], fmt.Sprintf("process %s wrote no stop event before process %s", p, procs[i+1])
		}
	}
	return complete, lost
}
