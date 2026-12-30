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

// Package containers runs the G0 lab containers with podman or docker.
package containers

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Prefix starts the name of every container and network this package creates,
// changes or removes. Which of those a caller owns is for its labels to say.
const Prefix = "dravoip-"

// Runtime runs container commands. Tests replace Cmd and Host.
type Runtime struct {
	Name string
	Cmd  func(ctx context.Context, args ...string) (stdout, stderr []byte, err error)
	// Host runs args[0] on the host, as the reads of a docker bridge need.
	Host func(ctx context.Context, args ...string) (stdout, stderr []byte, err error)
	// Attach makes the command of RunAttached and of a log stream; nil runs
	// Name.
	Attach func(ctx context.Context, args ...string) *exec.Cmd

	root, runRoot string      // the libpod instance, set by UseInstance
	logs          *logStreams // set by New
}

// ExitError is a container command that exited non-zero.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	if s := strings.TrimSpace(e.Stderr); s != "" {
		return fmt.Sprintf("exit status %d: %s", e.Code, s)
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// WaitDelay bounds how long a command killed by its context may keep its
// caller waiting for its output, as when a child of it still holds the pipes.
// A call that exits 0 while a child holds them that long fails with
// exec.ErrWaitDelay.
const WaitDelay = 2 * time.Second

// RunWaitDelay is WaitDelay for podman run. Rootless podman holds SIGTERM
// off while it creates a container, and killing it then can leave a
// container that only storage knows; it gets this long to finish first.
const RunWaitDelay = 30 * time.Second

func waitDelay(args []string) time.Duration {
	// Past the flags that select an instance.
	for len(args) >= 2 && (args[0] == "--root" || args[0] == "--runroot") {
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "run" {
		return RunWaitDelay
	}
	return WaitDelay
}

// New returns the runtime CONTAINER_RUNTIME names, podman or docker.
func New() (*Runtime, error) {
	name := cmp.Or(os.Getenv("CONTAINER_RUNTIME"), "podman")
	if name != "podman" && name != "docker" {
		return nil, fmt.Errorf("unknown CONTAINER_RUNTIME %q", name)
	}
	rt := &Runtime{Name: name, logs: &logStreams{m: map[string]*logStream{}}}
	rt.Cmd = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		return command(ctx, rt.Name, args)
	}
	rt.Host = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		if len(args) == 0 {
			return nil, nil, errors.New("no host command")
		}
		return command(ctx, args[0], args[1:])
	}
	return rt, nil
}

func command(ctx context.Context, name string, args []string) ([]byte, []byte, error) {
	var stdout, stderr bytes.Buffer
	c := exec.CommandContext(ctx, name, args...)
	// A group of its own: a terminal Ctrl-C goes to g0run, which cancels
	// ctx, and not to a podman call of the teardown.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return cancelGroup(c.Process.Pid) }
	c.Stdout, c.Stderr = &stdout, &stderr
	// podman writes before it exits; a child holding the pipes after that is cut off.
	c.WaitDelay = waitDelay(args)
	err := c.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() >= 0 {
		err = &ExitError{Code: exit.ExitCode(), Stderr: stderr.String()}
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

// cancelGroup sends SIGTERM to the group a canceled call leads. Not SIGKILL:
// rootless podman holds SIGTERM off while it creates a container and has
// its children get SIGTERM when it dies, and SIGKILL to them all can leave
// a container that only storage knows. WaitDelay kills podman later if it
// must.
func cancelGroup(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGTERM); !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return os.ErrProcessDone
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
	NetnsOf     string // a container whose network namespace to join
	Netns       string // a named network namespace of the host to join
	HostNetwork bool   // --network host; excludes Network, NetnsOf, Netns, IP and KeepID
	IP          netip.Addr
	MAC         net.HardwareAddr // with IP; empty for one of podman's
	KeepID      bool             // map the host user to uid and gid 10001
	AsCaller    bool             // run as the user that runs the runtime
	User        string           // "uid:gid" in the container; empty for the image's
	Tmpfs       []string
	Mounts      []Mount
	Workdir     string
	CapAdd      []string
	Sysctls     map[string]string // of the container's own namespaces
	Env         map[string]string
	Args        []string
	// Secrets maps an argument in Args to the one the container gets in
	// its place, which no error names.
	Secrets map[string]string
	// FollowLogs has Start, of a Runtime from New, keep a logs -f stream
	// of the container until Remove, for Followed.
	FollowLogs bool
}

// Start runs s detached.
func (r *Runtime) Start(ctx context.Context, s Spec) error {
	if _, err := r.runSpec(ctx, s, "-d"); err != nil {
		return err
	}
	if s.FollowLogs {
		r.follow(ctx, s.Name)
	}
	return nil
}

// RunOnce runs s to completion, removes it and returns its stdout followed by
// its stderr. A non-zero exit is an *ExitError, which holds the stderr.
func (r *Runtime) RunOnce(ctx context.Context, s Spec) ([]byte, error) {
	return r.runSpec(ctx, s, "--rm")
}

// Run is RunOnce without removing the container, which the caller then
// does. Unlike with --rm, a container whose podman client was killed stays
// after a stop, with its log.
func (r *Runtime) Run(ctx context.Context, s Spec) ([]byte, error) {
	return r.runSpec(ctx, s)
}

func (r *Runtime) runSpec(ctx context.Context, s Spec, modes ...string) ([]byte, error) {
	args, err := runArgs(s, r.Name == "docker", modes...)
	if err != nil {
		return nil, err
	}
	stdout, stderr, err := r.runWith(ctx, s.Secrets, args)
	return append(stdout, stderr...), err
}

func (r *Runtime) run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	return r.runWith(ctx, nil, args)
}

// runWith runs args with secrets in place; its error has args as given.
func (r *Runtime) runWith(ctx context.Context, secrets map[string]string, args []string) ([]byte, []byte, error) {
	args = append(r.Global(), args...)
	stdout, stderr, err := r.Cmd(ctx, withSecrets(args, secrets)...)
	if err != nil {
		err = fmt.Errorf("%s %s: %w", r.Name, strings.Join(args, " "), err)
	}
	return stdout, stderr, err
}

// withSecrets is args as the command gets them.
func withSecrets(args []string, secrets map[string]string) []string {
	args = slices.Clone(args)
	for i, a := range args {
		args[i] = cmp.Or(secrets[a], a)
	}
	return args
}

func checkName(name string) error {
	if !strings.HasPrefix(name, Prefix) {
		return fmt.Errorf("refusing to touch %q: name does not start with %s", name, Prefix)
	}
	return nil
}

// checkSpec refuses what podman would read as something else: an image
// taken for an option, another tool's network, a mount spec split by a colon
// or a relative path taken for a named volume.
func checkSpec(s Spec) error {
	if err := checkName(s.Name); err != nil {
		return err
	}
	if s.Image == "" || strings.HasPrefix(s.Image, "-") {
		return fmt.Errorf("%s: bad image %q", s.Name, s.Image)
	}
	if s.HostNetwork && (s.Network != "" || s.NetnsOf != "" || s.Netns != "" || s.IP.IsValid() || s.KeepID) {
		return fmt.Errorf("%s: host network excludes a network, another network namespace, an IP and keep-id", s.Name)
	}
	if s.Netns != "" && (s.Network != "" || s.NetnsOf != "" || checkName(s.Netns) != nil) {
		return fmt.Errorf("%s: cannot join network namespace %q on network %q or with %q", s.Name, s.Netns, s.Network, s.NetnsOf)
	}
	if s.Network != "" && !strings.HasPrefix(s.Network, Prefix) {
		return fmt.Errorf("%s: network %q does not start with %s", s.Name, s.Network, Prefix)
	}
	if s.NetnsOf != "" && (s.Network != "" || checkName(s.NetnsOf) != nil) {
		return fmt.Errorf("%s: cannot join %q's network namespace on network %q", s.Name, s.NetnsOf, s.Network)
	}
	if slices.Contains(s.CapAdd, "") {
		return fmt.Errorf("%s: empty capability", s.Name)
	}
	paths := []string{s.Workdir}
	for _, m := range s.Mounts {
		paths = append(paths, m.Host, m.Container)
	}
	for _, p := range paths {
		if p != "" && (!filepath.IsAbs(p) || strings.Contains(p, ":")) {
			return fmt.Errorf("%s: path %q is not absolute or holds a colon", s.Name, p)
		}
	}
	return nil
}

func runArgs(s Spec, docker bool, modes ...string) ([]string, error) {
	if err := checkSpec(s); err != nil {
		return nil, err
	}
	args := append([]string{"run"}, modes...)
	args = append(args, "--pull=never", "--name", s.Name)
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	args = append(args, "--memory=16g", "--memory-swap=16g")
	// podman's default can be the systemd journal, which may store lines
	// seconds late on a busy host.
	if !docker {
		args = append(args, "--log-driver", "k8s-file")
	}
	network := cmp.Or(s.Network, "none")
	if s.NetnsOf != "" {
		network = "container:" + s.NetnsOf
	}
	if s.Netns != "" {
		network = "ns:/run/netns/" + s.Netns
	}
	if s.HostNetwork {
		network = "host"
	}
	args = append(args, "--network", network)
	// docker writes no hosts line for the container's own name, so looking
	// it up waits on name servers that --network none cannot reach.
	if docker && network == "none" {
		args = append(args, "--hostname", "dravoip", "--add-host", "dravoip:127.0.0.1")
	}
	if s.Network != "" && s.IP.IsValid() {
		args = append(args, "--ip", s.IP.String())
		if len(s.MAC) > 0 {
			args = append(args, "--mac-address", s.MAC.String())
		}
	}
	for _, c := range s.CapAdd {
		args = append(args, "--cap-add", c)
	}
	for _, k := range slices.Sorted(maps.Keys(s.Sysctls)) {
		args = append(args, "--sysctl", k+"="+s.Sysctls[k])
	}
	// docker has no keep-id: the image's user, 10001, runs as itself.
	if s.KeepID && !docker {
		args = append(args, "--userns=keep-id:uid=10001,gid=10001")
	}
	// Rootless podman's root already is that user; rootful docker's is not.
	if s.AsCaller && docker {
		args = append(args, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	}
	if s.User != "" {
		args = append(args, "--user", s.User)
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
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		args = append(args, "-e", k+"="+s.Env[k])
	}
	args = append(args, s.Image)
	return append(args, s.Args...), nil
}
