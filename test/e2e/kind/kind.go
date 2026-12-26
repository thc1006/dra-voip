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

// Package kind is the harness of the e2e cases that run on kind.
package kind

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// WaitFor calls ok until it returns true, for at most d, and returns how
// long that took. Between calls it sleeps an eighth of the time waited so
// far, at least 500 ms and at most 2 s.
func WaitFor(d time.Duration, ok func() bool) (time.Duration, bool) {
	start := time.Now()
	for !ok() {
		waited := time.Since(start)
		if waited > d {
			return waited, false
		}
		time.Sleep(min(max(waited/8, 500*time.Millisecond), 2*time.Second))
	}
	return time.Since(start), true
}

// Command runs a program from the repository root and returns its stdout.
func Command(root, name string, args ...string) ([]byte, error) {
	return CommandContext(context.Background(), root, name, args...)
}

// deleteLimit is the longest a cluster may take to be deleted, past
// cluster.sh's 6 minutes of waits for the nodes to stop.
const deleteLimit = 10 * time.Minute

// waitDelay is how long CommandContext waits for a program after its
// SIGTERM, or for its output after it ended, before it gives up on both.
var waitDelay = time.Minute

// CommandContext is Command that sends the program's process group SIGTERM
// when ctx ends or the test gets SIGINT or SIGTERM, and the program SIGKILL
// waitDelay later, or deleteLimit later for cluster.sh. Such a signal is
// raised again when the program ends.
func CommandContext(ctx context.Context, root, name string, args ...string) ([]byte, error) {
	// The program's group of its own does not get a signal sent to the
	// test's group, so it is passed on.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	ctx, cancel := context.WithCancel(ctx)
	var got os.Signal
	var wg sync.WaitGroup
	wg.Go(func() {
		select {
		case got = <-sig:
			cancel()
		case <-ctx.Done():
		}
	})
	defer func() {
		cancel()
		wg.Wait()
		signal.Stop(sig)
		if got == nil && len(sig) > 0 {
			got = <-sig
		}
		if got != nil {
			_ = syscall.Kill(os.Getpid(), got.(syscall.Signal))
		}
	}()
	return RunContext(ctx, root, name, args...)
}

// RunContext is CommandContext for a caller that handles SIGINT and
// SIGTERM itself: only the end of ctx stops the program, and no signal is
// raised again.
func RunContext(ctx context.Context, root, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return os.ErrProcessDone
	}
	cmd.WaitDelay = waitDelay
	if name == "hack/kind/cluster.sh" {
		// A stopped create deletes what it made, with up to four tries.
		cmd.WaitDelay = deleteLimit
	}
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, stderr.Bytes())
	}
	return out, nil
}

// Objects decodes the objects of a watch file, in the order it got them.
func Objects[T any](file string) ([]T, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []T
	for d := json.NewDecoder(f); ; {
		var e struct{ Object T }
		if err := d.Decode(&e); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return out, err
		}
		out = append(out, e.Object)
	}
}

// ImageRecord is the record hack/build-images.sh writes of an image it
// builds, _output/images/<name>.json.
type ImageRecord struct {
	Image, ImageID string
	Upstream       struct{ Version, Commit string }
}
