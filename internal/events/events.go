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

// Package events writes the event record of dra-voip-node.
package events

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// Prefix starts every event line in the log.
const Prefix = "dravoip-event "

// Event is one line after Prefix.
type Event struct {
	Seq      uint64          `json:"seq"`      // from 1 in this process
	BootID   string          `json:"bootID"`   // the kernel's boot ID
	Boottime int64           `json:"boottime"` // CLOCK_BOOTTIME, ns
	Realtime int64           `json:"realtime"` // CLOCK_REALTIME, ns since the epoch
	Kind     string          `json:"kind"`
	Data     json.RawMessage `json:"data"`
}

// Recorder numbers events from 1 and writes each in one Write to w, in
// the order of the numbers. A lost event keeps its number, so the record
// shows the gap.
type Recorder struct {
	mu     sync.Mutex
	w      io.Writer
	bootID string
	clock  func() (boottime, realtime int64)
	seq    uint64
	cut    bool // the last write may have left a line open
}

// New returns a Recorder. clock reads CLOCK_BOOTTIME and CLOCK_REALTIME.
func New(w io.Writer, bootID string, clock func() (boottime, realtime int64)) *Recorder {
	return &Recorder{w: w, bootID: bootID, clock: clock}
}

// Record writes an event with data as its JSON content.
func (r *Recorder) Record(kind string, data any) error {
	d, derr := json.Marshal(data)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	if derr != nil {
		return fmt.Errorf("event %d (%s): %w", r.seq, kind, derr)
	}
	bt, rt := r.clock()
	b, err := json.Marshal(Event{Seq: r.seq, BootID: r.bootID, Boottime: bt, Realtime: rt, Kind: kind, Data: d})
	if err != nil {
		return fmt.Errorf("event %d (%s): %w", r.seq, kind, err)
	}
	var l []byte
	if r.cut {
		l = append(l, '\n')
	}
	l = append(append(append(l, Prefix...), b...), '\n')
	_, err = r.w.Write(l)
	r.cut = err != nil
	if err != nil {
		return fmt.Errorf("event %d (%s): %w", r.seq, kind, err)
	}
	return nil
}
