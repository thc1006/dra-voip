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

package lab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Exec runs argv with stdin and returns what it wrote. A non-zero exit is
// an *ExitError. Lab tools run every outside command through an Exec, so
// tests can replace it.
type Exec func(ctx context.Context, argv []string, stdin []byte) (stdout, stderr []byte, err error)

// ExitError is a command that ran and exited non-zero.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("exit status %d: %s", e.Code, e.Stderr)
}

// command makes argv a command in its own process group, all of which is
// killed when ctx ends.
func command(ctx context.Context, argv []string) (*exec.Cmd, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd, nil
}

// LocalExec runs commands on this machine, each in its own process group.
func LocalExec() Exec {
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		cmd, err := command(ctx, argv)
		if err != nil {
			return nil, nil, err
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &stdout, &stderr
		err = cmd.Run()
		if ctx.Err() != nil {
			return stdout.Bytes(), stderr.Bytes(), ctx.Err()
		}
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
			return stdout.Bytes(), stderr.Bytes(), &ExitError{Code: exit.ExitCode(), Stderr: stderr.String()}
		}
		return stdout.Bytes(), stderr.Bytes(), err
	}
}

// Proc is a long-running command this process started.
type Proc interface {
	// Interrupt sends SIGINT to the started process only.
	Interrupt() error
	// Wait waits for it and returns its exit code.
	Wait() (code int, err error)
}

// Starter starts a long-running command, such as a capture, on this
// machine. It is not for commands over ssh: stopping the local ssh client
// does not stop the remote command.
type Starter func(ctx context.Context, argv []string, stdout, stderr io.Writer) (Proc, error)

type localProc struct{ cmd *exec.Cmd }

func (p localProc) Interrupt() error { return p.cmd.Process.Signal(syscall.SIGINT) }

func (p localProc) Wait() (int, error) {
	err := p.cmd.Wait()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
		return exit.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// LocalStarter starts commands on this machine, each in its own process
// group.
func LocalStarter() Starter {
	return func(ctx context.Context, argv []string, stdout, stderr io.Writer) (Proc, error) {
		cmd, err := command(ctx, argv)
		if err != nil {
			return nil, err
		}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return localProc{cmd}, nil
	}
}

// ShellQuote joins argv for a POSIX shell, such as the remote one ssh
// passes its command to: each argument in single quotes, where a single
// quote ends the quoting, adds a backslash-escaped quote and starts it
// again. The shell gives back each argument byte for byte, tabs and
// newlines too, which Bash's printf %q does not under sh. NUL cannot be
// in an argument.
func ShellQuote(argv []string) (string, error) {
	q := make([]string, len(argv))
	for i, a := range argv {
		if strings.IndexByte(a, 0) >= 0 {
			return "", fmt.Errorf("argument %d holds a NUL byte", i)
		}
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " "), nil
}
