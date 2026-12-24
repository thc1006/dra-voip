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

package containers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
)

// RunAttached runs s with --rm, with its stdin and stdout piped to the
// caller and its stderr written to stderr, which may be nil. Start and
// RunOnce take no stdin. The caller ends the container by closing stdin,
// or by ending ctx, and calls wait once stdout is read to its end; a
// non-zero exit is an *ExitError.
func (r *Runtime) RunAttached(ctx context.Context, s Spec, stderr io.Writer) (stdin io.WriteCloser, stdout io.ReadCloser, wait func() error, err error) {
	args, err := runArgs(s, r.Name == "docker", "-i", "--rm")
	if err != nil {
		return nil, nil, nil, err
	}
	args = append(r.Global(), args...)
	attach := r.Attach
	if attach == nil {
		attach = r.attach
	}
	c := attach(ctx, withSecrets(args, s.Secrets)...)
	c.Stderr = stderr
	if stdin, err = c.StdinPipe(); err == nil {
		if stdout, err = c.StdoutPipe(); err == nil {
			err = c.Start()
		}
	}
	argv := r.Name + " " + strings.Join(args, " ")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", argv, err)
	}
	wait = func() error {
		err := c.Wait()
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() >= 0 {
			err = &ExitError{Code: exit.ExitCode()}
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", argv, err)
		}
		return err
	}
	return stdin, stdout, wait, nil
}

// attach is command's setup for a process that outlives the call.
func (r *Runtime) attach(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, r.Name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return cancelGroup(c.Process.Pid) }
	c.WaitDelay = RunWaitDelay
	return c
}
