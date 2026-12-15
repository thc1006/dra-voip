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
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestWatchReadsAroundInterruptedPolls sends the watching thread SIGURG,
// Go's preemption signal, as a poll starts until one returns EINTR, which
// Watch retries without passing it to each.
func TestWatchReadsAroundInterruptedPolls(t *testing.T) {
	var reads int64
	var polls []Poll
	signal := make(chan struct{}, 1)
	old := clock
	clock = func() time.Time {
		// Each poll takes two reads; more than two for each poll that
		// reached each mean one returned EINTR, and the signals end.
		if reads++; reads%2 == 1 && reads-1 == 2*int64(len(polls)) {
			select {
			case signal <- struct{}{}:
			default:
			}
		}
		return time.Unix(0, reads)
	}
	t.Cleanup(func() { clock = old })
	c, fd := child(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	tid, stop, stopped := unix.Gettid(), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-signal:
				_ = unix.Tgkill(os.Getpid(), tid, unix.SIGURG)
			}
		}
	}()
	var killed int64
	each := func(p Poll) {
		polls = append(polls, p)
		if killed == 0 && (reads > 2*int64(len(polls)) || len(polls) == 1000) {
			close(stop)
			<-stopped
			killed = reads
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	}
	iv, err := Watch(t.Context(), fd, each)
	if err != nil || !iv.Exited {
		t.Fatalf("Watch = %+v, %v", iv, err)
	}
	if reads == 2*int64(len(polls)) {
		t.Fatalf("no poll of %d returned EINTR", len(polls))
	}
	checkPolls(t, polls, iv, killed)
}
