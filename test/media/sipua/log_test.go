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
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// A heldLog is a file whose writes wait for free, and fail with fail's
// next error.
type heldLog struct {
	strings.Builder
	free   chan struct{}
	fail   []error
	closed bool
}

func (l *heldLog) Write(b []byte) (int, error) {
	<-l.free
	if len(l.fail) > 0 {
		err := l.fail[0]
		l.fail = l.fail[1:]
		if err != nil {
			n, _ := l.Builder.Write(b[:1])
			return n, err
		}
	}
	return l.Builder.Write(b)
}

func (l *heldLog) Close() error {
	l.closed = true
	return nil
}

func TestLogQueue(t *testing.T) {
	for _, c := range []struct {
		name   string
		fail   []error
		held   string // lines queued while the first write waits
		after  string // lines queued once all of those are written
		stuck  bool   // the writes never go on
		want   string
		err    string
		closed bool
	}{
		{"slow", nil, "abc", "d", false, "a b c d ", "", true},
		{"full, then not", nil, "abcde", "fg", false, "a b c  2 lines lost f g ", "2 lines lost: the queue was full", true},
		{"full at the end", nil, "abcd", "", false, "a b c  1 lines lost ", "1 lines lost: the queue was full", true},
		{"writes that fail", []error{nil, syscall.ENOSPC, syscall.EIO}, "abc", "de", false, "a b  2 lines lost d e ", "no space left on device", true},
		{"full, then a write that fails", []error{nil, nil, nil, syscall.ENOSPC}, "abcde", "fg", false, "a b c   3 lines lost g ", "no space left on device", true},
		{"stuck", nil, "abc", "", true, "", "not every line was written in time", false},
		{"stuck and full", nil, "abcd", "", true, "", "not every line was written in time", false},
	} {
		synctest.Test(t, func(t *testing.T) {
			l := &heldLog{free: make(chan struct{}), fail: c.fail}
			q := newLogQueue(l, 2)
			write := func(b byte) {
				line := []byte{b, '\n'}
				if _, err := q.Write(line); err != nil {
					t.Fatal(err)
				}
				clear(line) // the queue has its own copy
			}
			write(c.held[0])
			synctest.Wait() // its write waits, and the queue is empty
			for i := range c.held[1:] {
				write(c.held[1+i])
			}
			if !c.stuck {
				close(l.free)
				synctest.Wait()
			}
			for i := range c.after {
				write(c.after[i])
				synctest.Wait()
			}
			ctx, cancel := context.WithTimeout(t.Context(), flushWait)
			defer cancel()
			err := q.close(ctx)
			if got := strings.ReplaceAll(l.String(), "\n", " "); got != c.want || l.closed != c.closed || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: got %q, closed %t, error %v; want %q, %t, %q", c.name, got, l.closed, err, c.want, c.closed, c.err)
			}
			if c.stuck {
				close(l.free) // ends the queue's goroutine
			}
		})
	}
}

// Two goroutines write sip.log. Each line is in the log or counted as lost.
func TestLogQueueShared(t *testing.T) {
	const each = 20000
	free := make(chan struct{})
	close(free)
	l := &heldLog{free: free}
	q := newLogQueue(l, 1)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for range each {
				_, _ = q.Write([]byte("a\n"))
			}
		})
	}
	wg.Wait()
	err := q.close(t.Context())
	written, lost := 0, 0
	for line := range strings.Lines(l.String()) {
		var n int
		if line == "a\n" {
			written++
		} else if _, err := fmt.Sscanf(line, "%d lines lost", &n); err == nil {
			lost += n
		}
	}
	if written+lost != 2*each || lost != q.dropped || (err == nil) != (lost == 0) {
		t.Errorf("%d lines written and %d lost of %d, %d dropped, error %v", written, lost, 2*each, q.dropped, err)
	}
}

// A log whose write never returns fails after flushWait, and no other does.
func TestCloseLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stuck, free := &heldLog{free: make(chan struct{})}, make(chan struct{})
		close(free)
		logs := map[string]*logQueue{"rtp-in.tsv": newLogQueue(stuck, 2)}
		for _, name := range []string{"sip.log", "rtp-out.tsv", "steps.jsonl"} {
			logs[name] = newLogQueue(&heldLog{free: free}, 2)
		}
		for _, q := range logs {
			_, _ = q.Write([]byte("a\n"))
		}
		start := time.Now()
		err := closeLogs(logs)
		if err == nil || err.Error() != "rtp-in.tsv: not every line was written in time" || time.Since(start) != flushWait {
			t.Errorf("closeLogs = %v after %v, want an error for rtp-in.tsv only after %v", err, time.Since(start), flushWait)
		}
		close(stuck.free) // ends its goroutine
	})
}
