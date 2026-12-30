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

package gatefault

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// relayLogCut returns an error unless relayLog is the whole log of a relay
// that ended with an error, which voip-relay writes last.
func relayLogCut(relayLog []byte) error {
	if err := g1.LogCut(relayLog); err != nil {
		return err
	}
	if !bytes.Contains(relayLog, []byte("\nvoip-relay run: ")) {
		return errors.New("the log ends before voip-relay does")
	}
	return nil
}

// ReadHits returns the lines of a copy of the relay's fault-hits.log, with an
// error when the last does not end.
func ReadHits(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var hits []string
	for l := range strings.Lines(string(b)) {
		hits = append(hits, strings.TrimSuffix(l, "\n"))
	}
	if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
		return hits, fmt.Errorf("%s is cut: its last line does not end", file)
	}
	return hits, nil
}

// A HoldEvent is a line of hold.log, which the driver's hold helper writes
// on the relay's worker: the time in nanoseconds since the epoch, and what
// happened, such as "hit gate/offer-admitted" or "released drain/before-close".
type HoldEvent struct {
	At   time.Time
	What string
}

// ReadHold returns the events of a copy of hold.log.
func ReadHold(file string) ([]HoldEvent, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var events []HoldEvent
	for l := range strings.Lines(string(b)) {
		ns, what, ok := strings.Cut(strings.TrimSuffix(l, "\n"), " ")
		n, err := strconv.ParseInt(ns, 10, 64)
		if !ok || err != nil || what == "" {
			return nil, fmt.Errorf("%s: bad line %q", file, l)
		}
		events = append(events, HoldEvent{time.Unix(0, n), what})
	}
	return events, nil
}

// The relay's lines when it decides to drain and when its admission closed.
var (
	drainRequestedLine  = regexp.MustCompile(`^time=(\S+) level=INFO msg="drain requested" epoch=(\S+)$`)
	admissionClosedLine = regexp.MustCompile(`^time=(\S+) level=INFO msg="admission closed" epoch=(\S+) sent=(\d+) waited=(\S+)(?: at=(\S+))?$`)
)

// Closed is what the relay logged of epoch's drain: when it was requested,
// and when admission closed, with the last cookie before the close and
// the time the close waited for the gate's lock. A zero time is a line
// the log does not have. exact says At is the record's own microsecond
// time, not the log's millisecond.
type Closed struct {
	requested, At time.Time
	sent          int
	waited        time.Duration
	exact         bool
}

// ReadClosed returns what relayLog, the relay's log, has of epoch's drain.
func ReadClosed(relayLog []byte, epoch string) (Closed, error) {
	var c Closed
	for line := range bytes.Lines(relayLog) {
		line = bytes.TrimSpace(line)
		if m := drainRequestedLine.FindSubmatch(line); m != nil && string(m[2]) == epoch {
			c.requested, _ = time.Parse(time.RFC3339Nano, string(m[1]))
		}
		m := admissionClosedLine.FindSubmatch(line)
		if m == nil || string(m[2]) != epoch {
			continue
		}
		var errs [3]error
		at := m[1]
		if c.exact = len(m[5]) > 0; c.exact {
			at = m[5]
		}
		c.At, errs[0] = time.Parse(time.RFC3339Nano, string(at))
		c.sent, errs[1] = strconv.Atoi(string(m[3]))
		c.waited, errs[2] = time.ParseDuration(string(m[4]))
		for _, err := range errs {
			if err != nil {
				return Closed{}, fmt.Errorf("admission closed line %q: %w", line, err)
			}
		}
	}
	return c, nil
}

// DrainedAt returns when relayLog, the relay's log, says the drain of
// epoch ended, or the zero time.
func DrainedAt(relayLog []byte, epoch string) time.Time {
	var at time.Time
	for line := range bytes.Lines(relayLog) {
		if m := g2.DrainedLine.FindSubmatch(bytes.TrimSpace(line)); m != nil && string(m[2]) == epoch {
			at, _ = time.Parse(time.RFC3339Nano, string(m[1]))
		}
	}
	return at
}
