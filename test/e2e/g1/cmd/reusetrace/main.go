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

// Command reusetrace prints the events of a dra-voip-node log about one
// block and two claims that held it one after the other, one JSON object
// per line. sinceNs is the boottime since the line before.
//
// It prints the events that name the block or a claim in a block, claim or
// claims field, those with a devices field, and the first and the stop event
// of each process. Others, such as file events and epoch-status, are left
// out.
//
// The times are those at which the node wrote the events. A
// publish-resources event comes before the publication, and a slice-seen
// event is the node's own watch. Neither shows what the scheduler saw.
//
// The log is of one boot, and may hold several processes. Its end may be
// missing unless the last process wrote a stop event. reusetrace exits 1
// when an event before the end is missing, when the log has no event of the
// block or of one of the claims, or when it shows a claim on another block.
// Exit status 0 does not show that the next claim held the block.
//
// Usage: reusetrace -block NAME -old UID -next UID LOG
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// point is an event of the trace.
type point struct {
	Process  string          `json:"process"`
	Seq      uint64          `json:"seq"`
	Boottime int64           `json:"boottime"`
	SinceNs  int64           `json:"sinceNs"`
	Kind     string          `json:"kind"`
	Data     json.RawMessage `json:"data"`
}

// device is the Data of a point whose event lists devices.
type device struct {
	Slice           string  `json:"slice,omitempty"`
	ResourceVersion string  `json:"resourceVersion,omitempty"`
	Taint           *string `json:"taint"` // null when the block is not listed
}

func main() {
	block := flag.String("block", "", "the block's device `name`")
	old := flag.String("old", "", "the `UID` of the claim that held the block first")
	next := flag.String("next", "", "the `UID` of the claim that held it next")
	flag.Parse()
	if flag.NArg() != 1 || *block == "" || *old == "" || *next == "" || *old == *next {
		fmt.Fprintln(os.Stderr, "usage: reusetrace -block NAME -old UID -next UID LOG")
		os.Exit(2)
	}
	if err := run(os.Stdout, flag.Arg(0), *block, *old, *next); err != nil {
		fmt.Fprintln(os.Stderr, "reusetrace:", err)
		os.Exit(1)
	}
}

func run(w io.Writer, path, block, old, next string) error {
	log, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	record, err := g1.ReadEvents(bytes.NewReader(log))
	if err != nil {
		return err
	}
	points, err := trace(record, block, old, next)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	for _, p := range points {
		if err := enc.Encode(p); err != nil {
			return err
		}
	}
	return nil
}

// trace returns the events of record about block, old and next, and the
// first and the stop event of each process.
func trace(record []events.Event, block, old, next string) ([]point, error) {
	if _, lost := g1.Whole(record); lost != "" {
		return nil, errors.New(lost)
	}
	record = slices.SortedStableFunc(slices.Values(record), func(a, b events.Event) int { return cmp.Compare(a.Boottime, b.Boottime) })
	var out []point
	seen := map[string]bool{}
	for _, e := range record {
		var d struct {
			Block, Claim           string
			Claims                 []string
			Devices                map[string]string
			Slice, ResourceVersion string
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return nil, fmt.Errorf("event %d of process %s: %w", e.Seq, e.Process, err)
		}
		p := point{Process: e.Process, Seq: e.Seq, Boottime: e.Boottime, Kind: e.Kind, Data: e.Data}
		about := d.Block == block || e.Seq == 1 || e.Kind == "stop"
		for _, uid := range []string{old, next} {
			if d.Claim != uid && !slices.Contains(d.Claims, uid) {
				continue
			}
			if d.Block != "" && d.Block != block {
				return nil, fmt.Errorf("event %d of process %s: claim %s is on block %s", e.Seq, e.Process, uid, d.Block)
			}
			about, seen[uid] = true, true
		}
		if d.Devices != nil {
			v := device{Slice: d.Slice, ResourceVersion: d.ResourceVersion}
			if taint, ok := d.Devices[block]; ok {
				v.Taint = &taint
			}
			p.Data, _ = json.Marshal(v)
			about = true
		}
		if !about {
			continue
		}
		seen[block] = seen[block] || d.Block == block
		if len(out) > 0 {
			p.SinceNs = e.Boottime - out[len(out)-1].Boottime
		}
		out = append(out, p)
	}
	for _, name := range []string{block, old, next} {
		if !seen[name] {
			return nil, fmt.Errorf("no event of %s", name)
		}
	}
	return out, nil
}
