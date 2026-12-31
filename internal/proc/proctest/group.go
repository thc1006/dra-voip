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

// Package proctest looks at processes for tests.
package proctest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Exited reports whether process pid has exited: it is gone, or a zombie
// that waits for its parent or adopter to reap it.
func Exited(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return true
	}
	s := string(b)
	state := strings.TrimSpace(s[strings.LastIndex(s, ")")+1:])
	return strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")
}

// WaitGroup waits up to limit for every process of group pgid to exit and
// returns those that have not, as Running does.
func WaitGroup(t testing.TB, pgid int, limit time.Duration) []string {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) { //nolint:forbidigo // poll interval
		// Read before the look, so that one look comes after the limit.
		late := time.Since(start) > limit
		left, err := Running(pgid)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) == 0 || late {
			return left
		}
	}
}

// Running returns the processes of group pgid that have not exited, each as
// its pid, name and state. A zombie has exited: a killed orphan stays one
// until its adopter reaps it.
func Running(pgid int) ([]string, error) {
	if pgid <= 1 {
		return nil, fmt.Errorf("no process group %d to look at", pgid)
	}
	// Signal 0 is cheap, reading all of /proc is not, and most groups are gone.
	if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
		return nil, nil
	}
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil || len(stats) == 0 {
		return nil, fmt.Errorf("no processes in /proc: %w", errors.Join(err, fs.ErrNotExist))
	}
	var left []string
	for _, f := range stats {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue // ended since the glob
		}
		if err != nil {
			return nil, err
		}
		// State and pgrp are the first and third fields after the name.
		s := string(b)
		name := strings.LastIndex(s, ")") + 1
		fields := strings.Fields(s[name:])
		if len(fields) < 3 || fields[2] != strconv.Itoa(pgid) {
			continue
		}
		if fields[0] != "Z" && fields[0] != "X" {
			left = append(left, s[:name]+" "+fields[0])
		}
	}
	return left, nil
}
