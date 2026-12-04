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

// Package containers runs the G0 lab containers with podman.
package containers

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Runtime runs container commands. Tests replace Cmd.
type Runtime struct {
	Name string
	Cmd  func(ctx context.Context, args ...string) (stdout, stderr []byte, err error)
}

// ExitError is a container command that exited non-zero.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("exit status %d: %s", e.Code, strings.TrimSpace(e.Stderr))
}

// New returns the runtime CONTAINER_RUNTIME names; only podman is supported.
func New() (*Runtime, error) {
	switch name := os.Getenv("CONTAINER_RUNTIME"); name {
	case "", "podman":
	case "docker":
		return nil, errors.New("CONTAINER_RUNTIME=docker is not supported yet")
	default:
		return nil, fmt.Errorf("unknown CONTAINER_RUNTIME %q", name)
	}
	rt := &Runtime{Name: "podman"}
	rt.Cmd = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		var stdout, stderr bytes.Buffer
		c := exec.CommandContext(ctx, rt.Name, args...)
		c.Stdout, c.Stderr = &stdout, &stderr
		err := c.Run()
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() >= 0 {
			err = &ExitError{Code: exit.ExitCode(), Stderr: stderr.String()}
		}
		return stdout.Bytes(), stderr.Bytes(), err
	}
	return rt, nil
}

// Mount is a bind mount.
type Mount struct {
	Host, Container string
	ReadOnly        bool
}

// Spec describes a container to run.
type Spec struct {
	Name, Image string
	Labels      map[string]string
	Network     string // empty for none
	IP          netip.Addr
	KeepID      bool // map the host user to uid and gid 10001
	Tmpfs       []string
	Mounts      []Mount
	Workdir     string
	Args        []string
}

// Start runs s detached.
func (r *Runtime) Start(ctx context.Context, s Spec) error {
	_, err := r.runSpec(ctx, s, "-d")
	return err
}

// RunOnce runs s to completion, removes it and returns its stdout followed by
// its stderr. A non-zero exit is an *ExitError, which holds the stderr.
func (r *Runtime) RunOnce(ctx context.Context, s Spec) ([]byte, error) {
	return r.runSpec(ctx, s, "--rm")
}

func (r *Runtime) runSpec(ctx context.Context, s Spec, mode string) ([]byte, error) {
	stdout, stderr, err := r.run(ctx, runArgs(s, mode)...)
	return append(stdout, stderr...), err
}

func (r *Runtime) run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	stdout, stderr, err := r.Cmd(ctx, args...)
	if err != nil {
		err = fmt.Errorf("%s %s: %w", r.Name, strings.Join(args, " "), err)
	}
	return stdout, stderr, err
}

func runArgs(s Spec, mode string) []string {
	args := []string{"run", mode, "--pull=never", "--name", s.Name}
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	args = append(args, "--memory=16g", "--memory-swap=16g")
	args = append(args, "--network", cmp.Or(s.Network, "none"))
	if s.Network != "" && s.IP.IsValid() {
		args = append(args, "--ip", s.IP.String())
	}
	if s.KeepID {
		args = append(args, "--userns=keep-id:uid=10001,gid=10001")
	}
	for _, t := range s.Tmpfs {
		args = append(args, "--tmpfs", t)
	}
	for _, m := range s.Mounts {
		v := m.Host + ":" + m.Container
		if m.ReadOnly {
			v += ":ro"
		}
		args = append(args, "-v", v)
	}
	if s.Workdir != "" {
		args = append(args, "-w", s.Workdir)
	}
	args = append(args, s.Image)
	return append(args, s.Args...)
}
