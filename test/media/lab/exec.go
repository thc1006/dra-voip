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
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"regexp"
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

// NoRouteTable reports whether out and err are what ip -j route show
// table gives for a table that does not exist: [] and exit status 2.
func NoRouteTable(out []byte, err error) bool {
	exit, ok := errors.AsType[*ExitError](err)
	return ok && exit.Code == 2 && strings.TrimSpace(string(out)) == "[]"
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

// SSH reaches lab VMs as User with the lab's own key and known_hosts,
// ignoring every ssh config file, and only with the pinned ed25519 host
// key.
type SSH struct {
	User, Key, KnownHosts string
}

// check refuses a user that is not a plain login name, such as one ssh
// would read as an option, paths ssh would split at a space, and a key that
// is not a file: ssh then only warns and offers the user's own keys instead.
func (s SSH) check() error {
	if !userName.MatchString(s.User) {
		return fmt.Errorf("ssh user %q is not a plain login name", s.User)
	}
	if err := firstErr(plainPath("ssh key", s.Key), plainPath("ssh known_hosts", s.KnownHosts)); err != nil {
		return err
	}
	if fi, err := os.Stat(s.Key); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("ssh key %s is not a file", s.Key)
	}
	return nil
}

func (s SSH) options() []string {
	return []string{"-F", "none", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-i", s.Key,
		"-o", "UserKnownHostsFile=" + s.KnownHosts, "-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "StrictHostKeyChecking=yes", "-o", "HostKeyAlgorithms=ssh-ed25519", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=3"}
}

// Argv returns the ssh argv that runs remote on host, quoted so that the
// remote shell gives it back unchanged. An empty remote is an error: ssh
// would open a login shell instead.
func (s SSH) Argv(host netip.Addr, remote []string) ([]string, error) {
	if len(remote) == 0 {
		return nil, errors.New("no remote command")
	}
	q, err := ShellQuote(remote)
	if err == nil {
		err = s.check()
	}
	if err != nil {
		return nil, err
	}
	return append(append([]string{"ssh"}, s.options()...), s.User+"@"+host.String(), "--", q), nil
}

// CopyTo returns the scp argv that copies the file src to the final path
// dst on host. It never copies a directory: scp puts a directory inside
// one that already exists. dst must pass RemotePath.
func (s SSH) CopyTo(host netip.Addr, src, dst string) ([]string, error) {
	if err := firstErr(s.check(), RemotePath("scp destination", dst)); err != nil {
		return nil, err
	}
	return append(s.scp(), src, s.User+"@"+host.String()+":"+dst), nil
}

// CopyFrom returns the scp argv that copies the file src on host to the
// final path dst. src must pass RemotePath.
func (s SSH) CopyFrom(host netip.Addr, src, dst string) ([]string, error) {
	if err := firstErr(s.check(), RemotePath("scp source", src)); err != nil {
		return nil, err
	}
	return append(s.scp(), s.User+"@"+host.String()+":"+src, dst), nil
}

var remoteChars = regexp.MustCompile(`^[A-Za-z0-9._/+-]+$`)

// RemotePath refuses a remote path that is not absolute and clean, or that
// has a character other than letters, digits, '.', '_', '/', '+' and '-'.
// scp in SFTP mode expands glob characters such as *, ? and [ in a remote
// path, and the remote shell more.
func RemotePath(what, p string) error {
	if err := plainPath(what, p); err != nil {
		return err
	}
	if !remoteChars.MatchString(p) {
		return fmt.Errorf("%s %q has a character other than letters, digits, '.', '_', '/', '+' and '-'", what, p)
	}
	return nil
}

func (s SSH) scp() []string {
	o := s.options()
	return append([]string{"scp", o[0], o[1], "-q"}, o[2:]...)
}

// ErrTransport is ssh itself failing, exit status 255: the remote side
// said nothing, so whether a file is there is unknown.
var ErrTransport = errors.New("ssh transport failed")

// readFile is the remote command that prints the file at path. Its exit
// status tells the outcomes apart without reading stderr, whose wording
// depends on the locale: 3 no such file, 4 not readable, 5 read failed.
// A path that does not show is missing only if its nearest existing
// ancestor can be searched; otherwise it may be there, unreadable. A
// symlink whose target is missing by the same rule is missing too, as for
// os.Open; one whose target cannot be resolved may be there.
func readFile(path string) []string {
	return []string{"sh", "-c", missing + `if [ ! -e "$1" ]; then
  t=$(readlink -m -- "$1") || exit 4
  [ "$t" != "$1" ] || exit 4
  d=$t
  while d=$(dirname -- "$d"); [ ! -e "$d" ]; do [ ! -L "$d" ] || exit 4; done
  [ -x "$d" ] || exit 4
  exit 3
fi
[ -r "$1" ] || exit 4; cat -- "$1" || exit 5`, "sh", path}
}

// missing is the start of a remote command that exits 3 when "$1" is not
// there and 4 when an ancestor cannot be searched, or is a symlink that
// cannot be resolved, to tell.
const missing = `if [ ! -e "$1" ] && [ ! -L "$1" ]; then
  d=$1
  while d=$(dirname -- "$d"); [ ! -e "$d" ]; do [ ! -L "$d" ] || exit 4; done
  [ -x "$d" ] || exit 4
  exit 3
fi
`

type remoteFS struct {
	ctx  context.Context
	e    Exec
	s    SSH
	host netip.Addr
}

// FS returns the file system of host, rooted at /, read over ssh one file
// at a time. A missing file is fs.ErrNotExist and an unreadable one
// fs.ErrPermission; a failed ssh is ErrTransport, which a gate must treat
// as unknown, never as a missing file.
func (s SSH) FS(ctx context.Context, e Exec, host netip.Addr) fs.FS {
	return remoteFS{ctx, e, s, host}
}

func (r remoteFS) Open(name string) (fs.File, error) {
	fail := func(err error) (fs.File, error) { return nil, &fs.PathError{Op: "open", Path: name, Err: err} }
	if !fs.ValidPath(name) {
		return fail(fs.ErrInvalid)
	}
	argv, err := r.s.Argv(r.host, readFile("/"+name))
	if err != nil {
		return fail(err)
	}
	out, _, err := r.e(r.ctx, argv, nil)
	if ctxErr := r.ctx.Err(); ctxErr != nil {
		return fail(ctxErr)
	}
	if exit, ok := errors.AsType[*ExitError](err); ok {
		switch exit.Code {
		case 3:
			return fail(fs.ErrNotExist)
		case 4:
			return fail(fs.ErrPermission)
		case 255:
			return fail(fmt.Errorf("%w: %s", ErrTransport, strings.TrimSpace(exit.Stderr)))
		}
		return fail(fmt.Errorf("remote read failed: %w", err))
	}
	if err != nil {
		return fail(err)
	}
	return &remoteFile{Reader: bytes.NewReader(out), name: path.Base(name), size: int64(len(out))}, nil
}

// remoteFile is a remote file read whole.
type remoteFile struct {
	*bytes.Reader
	name string
	size int64
}

func (f *remoteFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f *remoteFile) Close() error               { return nil }
func (f *remoteFile) Name() string               { return f.name }
func (f *remoteFile) Size() int64                { return f.size }
func (f *remoteFile) Mode() fs.FileMode          { return 0o444 }
func (f *remoteFile) ModTime() time.Time         { return time.Time{} }
func (f *remoteFile) IsDir() bool                { return false }
func (f *remoteFile) Sys() any                   { return nil }
