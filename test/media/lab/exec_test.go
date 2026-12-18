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
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLocalExec(t *testing.T) {
	e := LocalExec()
	out, errOut, err := e(t.Context(), []string{"sh", "-c", "cat; echo err >&2; exit 3"}, []byte("in\n"))
	exit, ok := errors.AsType[*ExitError](err)
	if !ok || exit.Code != 3 || exit.Stderr != "err\n" || string(out) != "in\n" || string(errOut) != "err\n" {
		t.Errorf("got %q, %q, %v", out, errOut, err)
	}
	if out, _, err := e(t.Context(), []string{"echo", "ok"}, nil); err != nil || string(out) != "ok\n" {
		t.Errorf("echo: %q, %v", out, err)
	}
	if _, _, err := e(t.Context(), nil, nil); err == nil {
		t.Error("an empty command did not fail")
	}
}

func TestNoRouteTable(t *testing.T) {
	gone := &ExitError{Code: 2, Stderr: "Error: ipv4: FIB table does not exist.\n"}
	for _, tc := range []struct {
		name string
		out  string
		err  error
		want bool
	}{
		{"no table", "[]\n", gone, true},
		{"no table, wrapped", "[]\n", fmt.Errorf("ip: %w", gone), true},
		{"empty table", "[]\n", nil, false},
		{"another exit", "[]\n", &ExitError{Code: 1}, false},
		{"another output", "", gone, false},
		{"not an exit", "[]\n", errors.New("no ip"), false},
	} {
		if got := NoRouteTable([]byte(tc.out), tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestLocalExecKillsGroup cancels a shell whose child sleeps and checks that
// the child is gone too.
func TestLocalExecKillsGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, _, err := LocalExec()(ctx, []string{"sh", "-c", `sleep 30 & echo $! >"$0"; wait`, pidFile}, nil)
		done <- err
	}()
	var pid int
	for range 100 {
		if b, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(b), "\n") {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			break
		}
		time.Sleep(20 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if pid == 0 {
		t.Fatal("no child pid")
	}
	for range 100 {
		// A zombie was killed; whoever adopted it, here PID 1, can take
		// over 2 s to reap it on a busy host.
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if _, state, _ := strings.Cut(string(b), ") "); errors.Is(err, fs.ErrNotExist) || strings.HasPrefix(state, "Z") {
			return
		}
		time.Sleep(20 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	t.Errorf("child %d still runs", pid)
}

func TestLocalStarter(t *testing.T) {
	r, w := io.Pipe()
	p, err := LocalStarter()(t.Context(), []string{"sh", "-c", `trap 'exit 7' INT; echo ready; while :; do sleep 0.1; done`}, w, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := bufio.NewReader(r).ReadString('\n'); err != nil || l != "ready\n" {
		t.Fatalf("first line %q, %v", l, err)
	}
	go func() { _, _ = io.Copy(io.Discard, r) }()
	if err := p.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if code, err := p.Wait(); code != 7 || err != nil {
		t.Errorf("Wait = %d, %v; want 7", code, err)
	}
	_ = w.Close()
}

func TestShellQuoteRoundTrip(t *testing.T) {
	args := []string{"--dis-codec=*", "--outbound=sip:10.77.0.10;lr", "a b", "it's", "$HOME", "", "\\", "*", "a\tb", "first\nsecond"}
	q, err := ShellQuote(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", `printf '%s\0' `+q).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if !slices.Equal(got, args) {
		t.Errorf("/bin/sh got %q, want %q", got, args)
	}
	if _, err := ShellQuote([]string{"a\x00b"}); err == nil {
		t.Error("an argument with NUL did not fail")
	}
}

// testSSH returns an SSH whose key file exists, in a new directory.
func testSSH(t *testing.T) SSH {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "id")
	if err := os.WriteFile(key, []byte("key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return SSH{User: "dravoip", Key: key, KnownHosts: filepath.Join(dir, "known_hosts")}
}

func TestSSHArgv(t *testing.T) {
	s := testSSH(t)
	host := netip.MustParseAddr("10.78.0.21")
	opts := "-o BatchMode=yes -o IdentitiesOnly=yes -i " + s.Key + " -o UserKnownHostsFile=" + s.KnownHosts + " " +
		"-o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519 " +
		"-o ConnectTimeout=10 -o ServerAliveInterval=5 -o ServerAliveCountMax=3"
	argv, err := s.Argv(host, []string{"cat", "--", "/var/lib/dravoip/install-done"})
	if want := "ssh -F none " + opts + " dravoip@10.78.0.21 -- 'cat' '--' '/var/lib/dravoip/install-done'"; err != nil || strings.Join(argv, " ") != want {
		t.Errorf("Argv = %q, %v\nwant %s", argv, err, want)
	}
	argv, err = s.CopyTo(host, "/l/rec.wav", "/r/out/rec.wav")
	if want := "scp -F none -q " + opts + " /l/rec.wav dravoip@10.78.0.21:/r/out/rec.wav"; err != nil || strings.Join(argv, " ") != want {
		t.Errorf("CopyTo = %q, %v\nwant %s", argv, err, want)
	}
	argv, err = s.CopyFrom(host, "/r/out/rec.wav", "/l/rec.wav")
	if want := "scp -F none -q " + opts + " dravoip@10.78.0.21:/r/out/rec.wav /l/rec.wav"; err != nil || strings.Join(argv, " ") != want {
		t.Errorf("CopyFrom = %q, %v\nwant %s", argv, err, want)
	}
	if _, err := s.Argv(host, []string{"a\x00"}); err == nil {
		t.Error("a remote argument with NUL did not fail")
	}
	if _, err := s.Argv(host, nil); err == nil {
		t.Error("no remote command, which would open a login shell, did not fail")
	}
	// scp expands glob characters in a remote path.
	for _, p := range []string{"/r/a[12]", "/r/*", "/r/a?b", "/r/{a,b}", "/r/~x", "/r/a b", "r/a", "/r/../a", "/r/$x", "/r/a;b"} {
		if _, err := s.CopyFrom(host, p, "/l/a"); err == nil {
			t.Errorf("CopyFrom %q did not fail", p)
		}
		if _, err := s.CopyTo(host, "/l/a", p); err == nil {
			t.Errorf("CopyTo %q did not fail", p)
		}
	}
	missing, spaced, hosts := s, s, s
	missing.Key = s.Key + "-missing"
	spaced.Key = filepath.Join(filepath.Dir(s.Key), "my id")
	if err := os.WriteFile(spaced.Key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hosts.KnownHosts = filepath.Join(filepath.Dir(s.Key), "known hosts")
	for name, bad := range map[string]SSH{"missing key": missing, "key with a space": spaced, "known_hosts with a space": hosts,
		"key directory":     {User: "dravoip", Key: filepath.Dir(s.Key), KnownHosts: s.KnownHosts},
		"ProxyCommand user": {User: "-oProxyCommand=touch /tmp/x", Key: s.Key, KnownHosts: s.KnownHosts},
		"option user":       {User: "-x", Key: s.Key, KnownHosts: s.KnownHosts},
		"no user":           {Key: s.Key, KnownHosts: s.KnownHosts},
		"user with a space": {User: "dra voip", Key: s.Key, KnownHosts: s.KnownHosts},
		"user with a tab":   {User: "dra\tvoip", Key: s.Key, KnownHosts: s.KnownHosts},
		"user with a host":  {User: "root@10.78.0.1", Key: s.Key, KnownHosts: s.KnownHosts},
		"user with a colon": {User: "a:b", Key: s.Key, KnownHosts: s.KnownHosts},
		"uppercase user":    {User: "Root", Key: s.Key, KnownHosts: s.KnownHosts},
		"user with newline": {User: "dravoip\n", Key: s.Key, KnownHosts: s.KnownHosts}} {
		if _, err := bad.Argv(host, []string{"true"}); err == nil {
			t.Errorf("Argv with a %s did not fail", name)
		}
		if _, err := bad.CopyTo(host, "/l/a", "/r/a"); err == nil {
			t.Errorf("CopyTo with a %s did not fail", name)
		}
		if _, err := bad.CopyFrom(host, "/r/a", "/l/a"); err == nil {
			t.Errorf("CopyFrom with a %s did not fail", name)
		}
	}
}

// fakeSSH answers ssh argvs by the remote file path, the last word of the
// command: content to print, or an exit code.
func fakeSSH(t *testing.T, files map[string]string, codes map[string]int) Exec {
	return func(ctx context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if argv[0] != "ssh" || argv[len(argv)-2] != "--" {
			t.Fatalf("argv %q is not ssh", argv)
		}
		cmd := argv[len(argv)-1]
		path := strings.Trim(cmd[strings.LastIndex(cmd, " ")+1:], "'")
		if c, ok := codes[path]; ok {
			return nil, []byte("failed\n"), &ExitError{Code: c, Stderr: "failed\n"}
		}
		return []byte(files[path]), nil, nil
	}
}

func TestSSHFS(t *testing.T) {
	s := testSSH(t)
	host := netip.MustParseAddr("10.78.0.11")
	fsys := s.FS(t.Context(), fakeSSH(t, map[string]string{
		"/sys/devices/system/clocksource/clocksource0/current_clocksource": "kvm-clock\n",
		"/proc/sys/kernel/tainted":        "0\n",
		"/proc/sys/kernel/osrelease":      "6.12.118+deb13-cloud-amd64\n",
		"/proc/sys/kernel/random/boot_id": "3f2c\n",
	}, map[string]int{"/missing": 3, "/secret": 4, "/broken": 5, "/down": 255}), host)
	b, err := fs.ReadFile(fsys, "sys/devices/system/clocksource/clocksource0/current_clocksource")
	if err != nil || string(b) != "kvm-clock\n" {
		t.Errorf("clocksource = %q, %v", b, err)
	}
	if k, err := ReadKernelState(fsys); err != nil || k.Release != "6.12.118+deb13-cloud-amd64" {
		t.Errorf("ReadKernelState = %+v, %v", k, err)
	}
	for name, want := range map[string]error{"missing": fs.ErrNotExist, "secret": fs.ErrPermission, "down": ErrTransport} {
		if _, err := fs.ReadFile(fsys, name); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	_, err = fs.ReadFile(fsys, "broken")
	if err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrTransport) {
		t.Errorf("broken: %v, want another error", err)
	}
	if _, err := fs.ReadFile(fsys, "../etc/passwd"); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("../etc/passwd: %v, want fs.ErrInvalid", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := fs.ReadFile(s.FS(ctx, fakeSSH(t, nil, nil), host), "proc/uptime"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

// TestSSHFSScript runs the remote read command with the local sh and
// checks its exit codes.
func TestSSHFSScript(t *testing.T) {
	dir := t.TempDir()
	ok, secret := filepath.Join(dir, "ok"), filepath.Join(dir, "secret")
	if err := os.WriteFile(ok, []byte("data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	// A file under a directory that cannot be searched is not known to be
	// missing.
	closed := filepath.Join(dir, "closed")
	if err := os.Mkdir(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(closed, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	// A symlink to a missing file is missing; one whose target cannot be
	// reached or resolved, such as a link into closed or a loop, is not
	// known to be.
	link, dangling := filepath.Join(dir, "link"), filepath.Join(dir, "dangling")
	intoClosed, intoClosedNone, loop := filepath.Join(dir, "into-closed"), filepath.Join(dir, "into-closed-none"), filepath.Join(dir, "loop")
	if err := errors.Join(os.Symlink(ok, link), os.Symlink(filepath.Join(dir, "none"), dangling),
		os.Symlink(filepath.Join(closed, "f"), intoClosed), os.Symlink(filepath.Join(closed, "none"), intoClosedNone),
		os.Symlink("loop", loop)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{ok: 0, link: 0, dangling: 3, intoClosed: 4, intoClosedNone: 4, loop: 4, filepath.Join(loop, "x"): 4,
		secret: 4, filepath.Join(dir, "none"): 3, filepath.Join(dir, "none", "deeper"): 3, dir: 5,
		filepath.Join(closed, "f"): 4, filepath.Join(closed, "none"): 4, filepath.Join(closed, "none", "deeper"): 4} {
		cmd := exec.Command("sh", append([]string{"-c"}, readFile(path)[2:]...)...)
		out, err := cmd.Output()
		code := 0
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			code = exit.ExitCode()
		}
		if code != want || code == 0 && string(out) != "data\n" {
			t.Errorf("%s: exit %d, output %q; want exit %d", path, code, out, want)
		}
	}
}
