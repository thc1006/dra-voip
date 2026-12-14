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
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// Interval brackets a process's exit on CLOCK_REALTIME: the process had not
// exited at Before, and had by After.
type Interval struct {
	Before, After time.Time
	Exited        bool
}

// clock is what Watch reads; tests replace it.
var clock = Realtime

// Realtime reads CLOCK_REALTIME, with no monotonic reading.
func Realtime() time.Time {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_REALTIME, &ts) // cannot fail for this clock
	return time.Unix(ts.Unix())
}

// Poll is one poll of Watch: the clock right before and right after it,
// and whether it found the process gone.
type Poll struct {
	Before, After time.Time
	Exited        bool
}

// Watch polls pidfd fd with a 1 ms timeout, reading the clock right before
// and right after each poll, until the process exits or ctx ends. The
// pidfd turns readable once the process has terminated, so it sends
// nothing after that. A watch that is scheduled late only widens the
// interval. each runs after every poll, the one that found the process
// gone included.
func Watch(ctx context.Context, fd int, each func(Poll)) (Interval, error) {
	var iv Interval
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		t0 := clock()
		n, err := unix.Poll(pfd, 1)
		t1 := clock()
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case err != nil:
			return iv, err
		case n > 0 && iv.Before.IsZero():
			return iv, errors.New("the process had exited before the watch began")
		case n > 0:
			iv.After, iv.Exited = t1, true
			each(Poll{Before: t0, After: t1, Exited: true})
			return iv, nil
		}
		iv.Before = t0
		if ctx.Err() != nil {
			return iv, nil
		}
		each(Poll{Before: t0, After: t1})
	}
}
