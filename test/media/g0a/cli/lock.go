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

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// lockName is the run lock, a file in the home directory.
const lockName = ".dra-voip-g0run.lock"

// LockWait is how long a run waits for a run lock that another run holds;
// a variant run does not wait. lockDir, LockWait and lockTick are seams
// for tests, and lockTick paces the tries of a waiting run.
var (
	lockDir  = os.UserHomeDir
	LockWait = 10 * time.Minute
	lockTick = func() <-chan time.Time { return time.After(100 * time.Millisecond) }
)

// LockRuns takes the G0a run lock for subcommand kind, waiting up to wait
// while another run holds it, and tells waiting once whom it waits for.
// The lock lasts until the file is closed.
func LockRuns(ctx context.Context, kind string, wait time.Duration, waiting func(error)) (*os.File, error) {
	dir, err := lockDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, lockName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	end := time.Now().Add(wait)
	said := false
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		holder, _ := os.ReadFile(path)
		err = fmt.Errorf("another G0a run (%s) holds the run lock", strings.Join(strings.Fields(string(holder)), " "))
		if !time.Now().Before(end) {
			break
		}
		if !said {
			waiting(fmt.Errorf("%w; waiting up to %v", err, wait))
			said = true
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("interrupted: %w", ctx.Err())
		case <-lockTick():
		}
	}
	if err == nil {
		err = f.Truncate(0)
	}
	if err == nil {
		_, err = fmt.Fprintf(f, "pid %d %s\n", os.Getpid(), kind)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
