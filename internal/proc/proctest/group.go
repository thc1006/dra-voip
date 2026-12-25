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
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// WaitGroup waits up to limit for every process of group pgid to exit and
// returns those that have not, each as its pid, name and state. A zombie
// has exited: a killed orphan stays one until its adopter reaps it.
func WaitGroup(t testing.TB, pgid int, limit time.Duration) []string {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) { //nolint:forbidigo // poll interval
		// Read before the look, so that one look comes after the limit.
		late := time.Since(start) > limit
		left := running(t, pgid)
		if len(left) == 0 || late {
			return left
		}
	}
}

func running(t testing.TB, pgid int) []string {
	t.Helper()
	// Signal 0 is cheap, reading all of /proc is not, and most groups are gone.
	if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
		return nil
	}
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil || len(stats) == 0 {
		t.Fatalf("no processes in /proc: %v", err)
	}
	var left []string
	for _, f := range stats {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue // ended since the glob
		}
		if err != nil {
			t.Fatal(err)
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
	return left
}
