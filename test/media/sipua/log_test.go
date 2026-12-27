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
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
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
		if !errors.Is(err, ErrLog) || !strings.HasSuffix(err.Error(), ": rtp-in.tsv: not every line was written in time") || time.Since(start) != flushWait {
			t.Errorf("closeLogs = %v after %v, want an error for rtp-in.tsv only after %v", err, time.Since(start), flushWait)
		}
		close(stuck.free) // ends its goroutine
	})
}

// While a log's writes wait, media goes on, and each packet has the time
// that it was sent or came.
func TestMediaLogHeld(t *testing.T) {
	a, b := listen(t), listen(t)
	free := make(chan struct{})
	out, in := &heldLog{free: free}, &heldLog{free: free}
	qOut, qIn := newLogQueue(out, queueLines), newLogQueue(in, queueLines)
	play := playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: 10}
	var sent strings.Builder
	came := make(lines, 1000)
	ma, mb := newMedia(a, play, qOut, qIn), newMedia(b, play, &sent, came)
	ma.set(true, b.LocalAddr().(*net.UDPAddr), 0)
	mb.set(true, a.LocalAddr().(*net.UDPAddr), 0)
	for range 20 {
		select {
		case <-came:
		case <-time.After(30 * time.Second):
			t.Fatal("ua-a stopped sending")
		}
	}
	freed := time.Now()
	close(free)
	for _, m := range []*media{ma, mb} {
		if _, err := m.close(); err != nil {
			t.Fatal(err)
		}
	}
	for name, q := range map[string]*logQueue{"rtp-out.tsv": qOut, "rtp-in.tsv": qIn} {
		if err := q.close(t.Context()); err != nil {
			t.Fatal(err)
		}
		n := 0
		for l := range strings.Lines(q.w.(*heldLog).String()) {
			at, err := time.Parse(time.RFC3339Nano, strings.Split(l, "\t")[0])
			if err != nil {
				t.Fatal(err)
			}
			if at.Before(freed) {
				n++
			}
		}
		// ua-a may not have read the last of ua-b's packets yet.
		if n < 10 {
			t.Errorf("%s has %d packets from before its writes went on, want 10 or more", name, n)
		}
	}
}

// A run sends its INVITE again and again while sip.log takes no write, and
// writes each to the log once it can.
func TestRunLogHeld(t *testing.T) {
	out, proxy := t.TempDir(), listen(t)
	path := filepath.Join(out, "sip.log")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pipe.Close() }()
	_ = pipe.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	full := 0
	for err == nil {
		var n int
		n, err = pipe.Write(make([]byte, 512))
		full += n
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	c := Call{User: "ua-a", Proxy: proxy.LocalAddr().(*net.UDPAddr).AddrPort(), t1: 10 * time.Millisecond,
		Steps: []Step{{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}}}
	done := make(chan error, 1)
	go func() { done <- c.run(t.Context(), listen(t), listen(t), out) }()
	_ = proxy.SetReadDeadline(time.Now().Add(30 * time.Second))
	for i := range 3 {
		if _, err := proxy.Read(make([]byte, 2048)); err != nil {
			t.Fatalf("%d INVITEs while sip.log is full, want 3: %v", i, err)
		}
	}
	b := make([]byte, full+512)
	n, err := io.ReadAtLeast(pipe, b, full+1)
	if err != nil || !strings.Contains(string(b[full:n]), "send INVITE") {
		t.Errorf("sip.log = %q, %v; want the INVITE", b[full:n], err)
	}
	if err := <-done; err == nil || err.Error() != "0 of 1 steps met" {
		t.Errorf("run = %v, want 0 of 1 steps met", err)
	}
}
