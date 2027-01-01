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

package substrate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

// listening is the line kubectl-ate prints to stderr once its port is open.
var listening = regexp.MustCompile(`^Proxying 127\.0\.0\.1:([0-9]{1,5}) -> [^ ]+:8080$`)

// announcement takes the stderr of kubectl-ate and sends the URL of its port.
type announcement struct {
	start []byte // of all it took, for an error
	line  []byte
	ready chan string // nil once sent
}

func (a *announcement) Write(p []byte) (int, error) {
	a.start = append(a.start, p[:min(len(p), 500-len(a.start))]...)
	if a.ready == nil {
		return len(p), nil
	}
	a.line = append(a.line, p...)
	for {
		line, rest, ok := bytes.Cut(a.line, []byte{'\n'})
		if !ok {
			break
		}
		a.line = rest
		m := listening.FindSubmatch(line)
		if m == nil {
			continue
		}
		if port, err := strconv.ParseUint(string(m[1]), 10, 16); err == nil && port > 0 {
			a.ready <- "http://127.0.0.1:" + string(m[1])
			a.ready = nil
			return len(p), nil
		}
	}
	if len(a.line) > 65536 {
		return 0, errors.New("line of kubectl-ate is too long")
	}
	return len(p), nil
}

// Proxy forwards a loopback port to the running Actor a while fn runs with
// its URL. What fn got counts only if Proxy returns nil: a is read again
// after fn, since kubectl-ate resumes an Actor suspended in between.
func (c Client) Proxy(ctx context.Context, a Actor, fn func(string) error) error {
	if a.State != Running {
		return errors.New("proxy needs a running Actor")
	}
	if err := c.confirm(ctx, a); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(cmdCtx, c.binary(), "proxy", "actor", a.Name, "0:8080", "-a", c.Atespace, "--address", "127.0.0.1")
	ready := make(chan string, 1)
	stderr := &announcement{ready: ready}
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait() // cancel ends it
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Minute):
		return errors.New("kubectl-ate proxy did not listen within a minute")
	case <-done:
		return fmt.Errorf("kubectl-ate proxy ended before it listened: %q", stderr.start)
	case url := <-ready:
		if err := fn(url); err != nil {
			return err
		}
	}
	if err := c.confirm(ctx, a); err != nil {
		return err
	}
	ended := false
	select {
	case <-done:
		ended = true
	default:
		cancel()
		<-done
	}
	if ended || cmd.ProcessState.Exited() { // and was not killed by cancel
		return fmt.Errorf("kubectl-ate proxy ended during the request: %q", stderr.start)
	}
	return nil
}
