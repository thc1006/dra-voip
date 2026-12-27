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

package sipua

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
)

const (
	// queueLines is more than a minute of a UA's packets one way.
	queueLines = 4096
	// flushWait and a BYE's Timer F, 32 s, are less than the 40 s that a
	// stopped UA has to exit.
	flushWait = 5 * time.Second
)

// A logQueue writes a log's lines in a goroutine of its own, so that a
// slow write delays no packet. Where the log lacks lines, it gets one that
// says how many, which is not of the log's own form.
type logQueue struct {
	w     io.WriteCloser
	lines chan queued
	done  chan struct{}
	err   error // of the first failed write; read it after done

	mu      sync.Mutex
	lost    int // lines since the last that was queued
	dropped int // lines in all
}

// A queued line comes after lost others that found the queue full.
type queued struct {
	line []byte
	lost int
}

func newLogQueue(w io.WriteCloser, size int) *logQueue {
	q := &logQueue{w: w, lines: make(chan queued, size), done: make(chan struct{})}
	go q.run()
	return q
}

func (q *logQueue) run() {
	defer close(q.done)
	lost := 0
	for l := range q.lines {
		lost += l.lost
		b := l.line
		if lost > 0 {
			// A failed write may have left a part of a line.
			b = slices.Concat(fmt.Appendf(nil, "\n%d lines lost\n", lost), b)
		}
		if _, err := q.w.Write(b); err != nil {
			lost++
			if q.err == nil {
				q.err = err
			}
			continue
		}
		lost = 0
	}
}

// Write queues the line b, or drops it when the queue is full. It never
// waits or fails; close does.
func (q *logQueue) Write(b []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	select {
	case q.lines <- queued{slices.Clone(b), q.lost}:
		q.lost = 0
	default:
		q.lost++
		q.dropped++
	}
	return len(b), nil
}

// close waits until every line is written, or ctx ends, and closes the
// log. It fails if the log lacks a line. No Write may follow.
func (q *logQueue) close(ctx context.Context) error {
	if q.lost > 0 {
		select {
		case q.lines <- queued{lost: q.lost}:
		case <-ctx.Done():
		}
	}
	close(q.lines)
	select {
	case <-q.done:
	case <-ctx.Done():
		// The write that blocks still has the file.
		return errors.New("not every line was written in time")
	}
	err := errors.Join(q.err, q.w.Close())
	if q.dropped > 0 {
		err = errors.Join(err, fmt.Errorf("%d lines lost: the queue was full", q.dropped))
	}
	return err
}

// ErrLog is in the error of a call whose logs lack a line.
var ErrLog = errors.New("a log is not whole")

// closeLogs closes the logs of a run, all within flushWait.
func closeLogs(logs map[string]*logQueue) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), flushWait)
	defer cancel()
	errs := make(chan error)
	for name, q := range logs {
		go func() {
			err := q.close(ctx)
			if err != nil {
				err = fmt.Errorf("%w: %s: %w", ErrLog, name, err)
			}
			errs <- err
		}()
	}
	for range logs {
		err = errors.Join(err, <-errs)
	}
	return err
}
