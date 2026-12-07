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
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/test/media/pidfd"
)

func watchPID(ctx context.Context, pid int, timeout time.Duration, stdout io.Writer) error {
	fd, err := proc.PidfdOpen(pid)
	if err != nil {
		return fmt.Errorf("pidfd_open %d: %w", pid, err)
	}
	defer func() { _ = unix.Close(fd) }()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Only after a poll found it running, so that a stop sent on this line
	// falls inside the interval.
	var ready bool
	var werr error
	iv, err := pidfd.Watch(ctx, fd, func() {
		if !ready {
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
	return err
}
