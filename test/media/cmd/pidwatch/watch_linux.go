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

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/test/media/pidfd"
)

func watchPID(ctx context.Context, pid int, argv []string, timeout time.Duration, polls string, stdout io.Writer) error {
	start, err := readStart(pid)
	if err != nil {
		return err
	}
	fd, err := proc.PidfdOpen(pid)
	if err != nil {
		return fmt.Errorf("pidfd_open %d: %w", pid, err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := check(pid, start, argv); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Only after a poll found it running, so that a stop sent on this line
	// falls inside the interval.
	var ready bool
	var werr error
	// Kept in memory, so that writing them does not delay the next poll.
	var kept []pidfd.Poll
	iv, err := pidfd.Watch(ctx, fd, func(p pidfd.Poll) {
		if polls != "" {
			kept = append(kept, p)
		}
		if !ready && !p.Exited {
			ready = true
			_, werr = fmt.Fprintf(stdout, "watching %d\n", pid)
		}
	})
	if err != nil || werr != nil {
		return errors.Join(err, werr)
	}
	if iv.Exited {
		_, err = fmt.Fprintf(stdout, "exited %d %d\n", iv.Before.UnixNano(), iv.After.UnixNano())
	} else {
		_, err = fmt.Fprintf(stdout, "running %d\n", iv.Before.UnixNano())
	}
	if polls == "" {
		return err
	}
	var b []byte
	for _, p := range kept {
		result := "running"
		if p.Exited {
			result = "exited"
		}
		b = fmt.Appendf(b, "%d %d %s\n", p.Before.UnixNano(), p.After.UnixNano(), result)
	}
	return errors.Join(err, os.WriteFile(polls, b, 0o644))
}

// procRoot is where the checks read /proc; a variable for tests.
var procRoot = "/proc"

// readStart returns the process's start time from its stat; a variable for
// tests.
var readStart = func(pid int) (uint64, error) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}
	return proc.StartTicks(b)
}

// check fails unless pid still has the start time read before its pidfd
// was opened, and the command line argv.
func check(pid int, start uint64, argv []string) error {
	now, err := readStart(pid)
	if err != nil {
		return err
	}
	if now != start {
		return fmt.Errorf("pid %d: start time %d, then %d after pidfd_open: another process", pid, start, now)
	}
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return err
	}
	if got := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"); !slices.Equal(got, argv) {
		return fmt.Errorf("pid %d runs %q, want %q", pid, got, argv)
	}
	return nil
}
