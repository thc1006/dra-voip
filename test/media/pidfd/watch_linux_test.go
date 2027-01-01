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

package pidfd

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// child starts a process to watch and opens a pidfd for it.
func child(t *testing.T) (*exec.Cmd, int) {
	t.Helper()
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Process.Kill()
		_ = c.Wait()
	})
	fd, err := unix.PidfdOpen(c.Process.Pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return c, fd
}

func TestWatchBracketsExit(t *testing.T) {
	c, fd := child(t)
	// The watcher stalls 150 ms right after it saw the process alive, and
	// the process is killed in that stall.
	var killed time.Time
	polls := 0
	between := func(Poll) {
		if polls++; polls == 3 {
			killed = Realtime()
			if err := c.Process.Signal(syscall.SIGKILL); err != nil {
				t.Error(err)
			}
			time.Sleep(150 * time.Millisecond) //nolint:forbidigo // the watcher's stall
		}
	}
	iv, err := Watch(t.Context(), fd, between)
	if err != nil {
		t.Fatal(err)
	}
	if !iv.Exited {
		t.Fatal("exit not seen")
	}
	// The process exited after the kill: Before is no later, After no
	// earlier than the stall's end.
	if iv.Before.After(killed) {
		t.Errorf("Before %v is after the kill at %v", iv.Before, killed)
	}
	if w := iv.After.Sub(iv.Before); w < 150*time.Millisecond {
		t.Errorf("interval %v wide, want at least the 150 ms stall", w)
	}
	if iv.After.Before(killed.Add(150 * time.Millisecond)) {
		t.Errorf("After %v is before the stall ended", iv.After)
	}
}

func TestWatchReadsAroundPolls(t *testing.T) {
	// The n-th read of the clock is n ns.
	var reads int64
	old := clock
	clock = func() time.Time { reads++; return time.Unix(0, reads) }
	t.Cleanup(func() { clock = old })
	c, fd := child(t)
	// After the third poll that found it running, the process is gone
	// before the next poll.
	var last int64
	var polls []Poll
	each := func(p Poll) {
		if polls = append(polls, p); len(polls) == 3 {
			last = reads
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	}
	iv, err := Watch(t.Context(), fd, each)
	if err != nil || !iv.Exited {
		t.Fatalf("Watch = %+v, %v", iv, err)
	}
	checkPolls(t, polls, iv, last)
}

// checkPolls checks the polls of a watch whose process was killed at clock
// read killed, in each of the next to last poll: each poll's After is the
// read right after its Before, the polls are in order, only the last saw
// the exit, and the interval runs from the kill's poll to the exit's.
func checkPolls(t *testing.T, polls []Poll, iv Interval, killed int64) {
	t.Helper()
	if len(polls) < 2 {
		t.Fatalf("polls %v, want the kill's and the exit's", polls)
	}
	for i, p := range polls {
		if p.After.UnixNano() != p.Before.UnixNano()+1 || p.Exited != (i == len(polls)-1) ||
			i > 0 && !p.Before.After(polls[i-1].After) {
			t.Errorf("poll %d of %d is %v, after %v", i, len(polls), p, polls[max(i-1, 0)])
		}
	}
	kill, exit := polls[len(polls)-2], polls[len(polls)-1]
	if kill.After.UnixNano() != killed || !iv.Before.Equal(kill.Before) || !iv.After.Equal(exit.After) {
		t.Errorf("interval %v, kill at read %d; want from poll %v to poll %v", iv, killed, kill, exit)
	}
}

func TestWatchUntilDone(t *testing.T) {
	_, fd := child(t)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := Realtime()
	iv, err := Watch(ctx, fd, func(Poll) {})
	if err != nil || iv.Exited {
		t.Fatalf("watch = %+v, %v; want a running process", iv, err)
	}
	if iv.Before.Before(start) {
		t.Errorf("last check %v before the watch started at %v", iv.Before, start)
	}
}

// TestWatchPassesLastPoll checks that each also gets the poll after which
// Watch finds ctx done, here its first.
func TestWatchPassesLastPoll(t *testing.T) {
	_, fd := child(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var polls []Poll
	iv, err := Watch(ctx, fd, func(p Poll) { polls = append(polls, p) })
	if err != nil || iv.Exited {
		t.Fatalf("Watch = %+v, %v; want a running process", iv, err)
	}
	if len(polls) != 1 || polls[0].Exited || !polls[0].Before.Equal(iv.Before) {
		t.Errorf("polls %v, want one that found it running at %v", polls, iv.Before)
	}
}

func TestWatchExitedAlready(t *testing.T) {
	c, fd := child(t)
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	if iv, err := Watch(t.Context(), fd, func(Poll) {}); err == nil {
		t.Errorf("watch = %+v; want an error for a process that exited before it", iv)
	}
}
