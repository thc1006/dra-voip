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
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// Prefix starts every event line in the log.
const Prefix = "dravoip-event "

// Event is one line after Prefix. A process that ends without a crash
// writes a stop event last; its error, if any, says why, and the stop
// only means that the record is complete, not that the end was planned.
type Event struct {
	Seq      uint64          `json:"seq"`      // from 1 in this process
	Process  string          `json:"process"`  // random, one per process
	Start    uint64          `json:"start"`    // the process's start time, clock ticks after boot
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
	mu      sync.Mutex
	w       io.Writer
	process string
	start   uint64
	bootID  string
	clock   func() (boottime, realtime int64)
	seq     uint64
	cut     bool // the last write may have left a line open
}

// New returns a Recorder with a new random process ID; a process makes
// one. start is the process's start time in clock ticks after boot, and
// clock reads CLOCK_BOOTTIME and CLOCK_REALTIME.
func New(w io.Writer, bootID string, start uint64, clock func() (boottime, realtime int64)) *Recorder {
	return &Recorder{w: w, process: rand.Text(), start: start, bootID: bootID, clock: clock}
}

// Record writes an event with data as its JSON content.
func (r *Recorder) Record(kind string, data any) error {
	d, err := json.Marshal(data)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	if err != nil {
		return fmt.Errorf("event %d (%s): %w", r.seq, kind, err)
	}
	bt, rt := r.clock()
	b, _ := json.Marshal(Event{Seq: r.seq, Process: r.process, Start: r.start, BootID: r.bootID, Boottime: bt, Realtime: rt, Kind: kind, Data: d})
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
