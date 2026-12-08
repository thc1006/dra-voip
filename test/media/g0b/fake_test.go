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

package g0b

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

var cpAddr = netip.MustParseAddr("10.78.0.10")

// testSSH is an SSH whose key file exists, as SSH.Argv requires.
func testSSH(t *testing.T) lab.SSH {
	dir := t.TempDir()
	key := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(key, []byte("key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return lab.SSH{User: "dravoip", Key: key, KnownHosts: filepath.Join(dir, "known_hosts")}
}

// vmCall is one command a fake VM got over ssh.
type vmCall struct {
	host  string
	argv  []string
	stdin []byte
}

// fakeVMs answers ssh commands; each argv is the remote command as the
// remote shell gives it back.
type fakeVMs struct {
	t      *testing.T
	mu     sync.Mutex
	calls  []vmCall
	answer func(c vmCall) (stdout, stderr string, err error)
}

func (f *fakeVMs) exec(_ context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	if argv[0] != "ssh" || len(argv) < 3 || argv[len(argv)-2] != "--" {
		f.t.Errorf("not an ssh argv: %q", argv)
		return nil, nil, errors.New("not ssh")
	}
	_, host, _ := strings.Cut(argv[len(argv)-3], "@")
	c := vmCall{host: host, argv: unquote(f.t, argv[len(argv)-1]), stdin: stdin}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	o, e, err := f.answer(c)
	return []byte(o), []byte(e), err
}

func (f *fakeVMs) argvs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var s []string
	for _, c := range f.calls {
		s = append(s, c.host+": "+strings.Join(c.argv, " "))
	}
	return s
}

// unquote splits a remote command quoted by lab.ShellQuote: words of
// single-quoted parts, with \' between parts for a quote. It runs no
// shell, so a wrongly quoted command fails the test instead of running.
func unquote(t *testing.T, q string) []string {
	var words []string
	for i := 0; i < len(q); {
		if q[i] != '\'' {
			t.Fatalf("%q: no quote at byte %d", q, i)
		}
		var w strings.Builder
		for {
			end := strings.IndexByte(q[i+1:], '\'')
			if end < 0 {
				t.Fatalf("%q: unclosed quote at byte %d", q, i)
			}
			w.WriteString(q[i+1 : i+1+end])
			if i += end + 2; !strings.HasPrefix(q[i:], `\''`) {
				break
			}
			w.WriteByte('\'')
			i += 2
		}
		words = append(words, w.String())
		if i < len(q) {
			if q[i] != ' ' {
				t.Fatalf("%q: no space after the word at byte %d", q, i)
			}
			i++
		}
	}
	return words
}

// stubDir holds stubs of the commands a lab run uses; TestMain puts it
// first on PATH.
var stubDir string

// stubbed are the commands that must never run for real in these tests.
var stubbed = []string{"sudo", "ssh", "podman", "kubectl", "crictl", "virsh", "tcpdump"}

// TestMain makes a test that reaches one of the stubbed commands by
// mistake fail the package instead of running it on this machine, where
// sudo needs no password. Tests that need one put their own fake earlier
// on PATH.
func TestMain(m *testing.M) {
	var err error
	if stubDir, err = os.MkdirTemp("", "g0b-stubs-"); err != nil {
		panic(err)
	}
	called := filepath.Join(stubDir, "called")
	for _, c := range stubbed {
		stub := "#!/bin/sh\necho \"$0 $*\" >> '" + called + "'\necho \"stub $0: not in tests\" >&2\nexit 97\n"
		if err := os.WriteFile(filepath.Join(stubDir, c), []byte(stub), 0o755); err != nil {
			panic(err)
		}
	}
	if err := os.Setenv("PATH", stubDir+":"+os.Getenv("PATH")); err != nil {
		panic(err)
	}
	code := m.Run()
	if b, err := os.ReadFile(called); err == nil {
		fmt.Fprintf(os.Stderr, "FAIL: stubbed commands ran:\n%s", b)
		code = 1
	}
	_ = os.RemoveAll(stubDir)
	os.Exit(code)
}

func TestStubsFirstOnPath(t *testing.T) {
	for _, c := range stubbed {
		if p, err := exec.LookPath(c); err != nil || filepath.Dir(p) != stubDir {
			t.Errorf("%s resolves to %q, %v; want the stub in %s", c, p, err, stubDir)
		}
	}
}

func TestUnquote(t *testing.T) {
	argv := []string{"sh", "-c", `a "$1"; b 'c'`, "it's", "", "--dis-codec=*", "x;y"}
	q, err := lab.ShellQuote(argv)
	if err != nil {
		t.Fatal(err)
	}
	if got := unquote(t, q); !slices.Equal(got, argv) {
		t.Errorf("unquote(%q) = %q, want %q", q, got, argv)
	}
}

// fsVMs runs the ssh and scp commands of lab VMs on local directories: a
// VM's / is root/<address>, with /var/lib/dravoip/runs and kamailio made
// as install.sh makes them. sudo runs the command as the test's user, and
// setpriv --reuid N reads a file only when others may read it. scp keeps the
// source's mode less the VM's umask 022, as the real one does. The scp
// numbered failCopy, from 1, fails. With sftpServer, the real scp copies,
// through that local sftp-server and no network.
type fsVMs struct {
	t          *testing.T
	root       string
	failCopy   int
	copies     int
	log        []string
	sftpServer string
}

func newFSVMs(t *testing.T) *fsVMs {
	f := &fsVMs{t: t, root: t.TempDir()}
	for _, vm := range lab.G0b().VMs {
		for _, d := range []string{RunsDir, KamailioDir} {
			if err := os.MkdirAll(f.local(vm.Mgmt.String(), d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

// local is the local path of path p on the VM at host.
func (f *fsVMs) local(host, p string) string { return filepath.Join(f.root, host, p) }

func (f *fsVMs) exec(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	switch argv[0] {
	case "ssh":
		_, host, _ := strings.Cut(argv[len(argv)-3], "@")
		remote := unquote(f.t, argv[len(argv)-1])
		f.log = append(f.log, host+": "+strings.Join(remote, " "))
		if remote[0] == "sudo" {
			end := slices.Index(remote, "--")
			if end < 0 {
				f.t.Fatalf("sudo without -- would run on this machine: %q", remote)
			}
			remote = remote[end+1:]
			other := remote[0] == "setpriv"
			if other {
				remote = remote[slices.Index(remote, "--")+1:]
			}
			if other && !f.othersRead(host, remote[len(remote)-1]) {
				return nil, []byte("Permission denied"), &lab.ExitError{Code: 1, Stderr: "Permission denied"}
			}
		}
		for i, a := range remote {
			if strings.HasPrefix(a, "/var/lib/dravoip/") {
				remote[i] = f.local(host, a)
			}
		}
		q, err := lab.ShellQuote(remote)
		if err != nil {
			return nil, nil, err
		}
		return lab.LocalExec()(ctx, []string{"sh", "-c", q}, stdin)
	case "scp":
		f.log = append(f.log, strings.Join(argv, " "))
		if f.copies++; f.copies == f.failCopy {
			return nil, nil, &lab.ExitError{Code: 1, Stderr: "scp failed"}
		}
		ends := slices.Clone(argv[len(argv)-2:])
		for i, p := range ends {
			if user, hp, ok := strings.Cut(p, "@"); ok {
				host, rp, _ := strings.Cut(hp, ":")
				ends[i] = f.local(host, rp)
				if f.sftpServer != "" {
					ends[i] = user + "@" + host + ":" + ends[i]
				}
			}
		}
		if f.sftpServer != "" {
			return lab.LocalExec()(ctx, slices.Concat([]string{"scp", "-D", f.sftpServer}, argv[1:len(argv)-2], ends), stdin)
		}
		b, err := os.ReadFile(ends[0])
		fi, err2 := os.Stat(ends[0])
		if err = errors.Join(err, err2); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(ends[1], b, 0o600); err != nil {
			return nil, nil, err
		}
		return nil, nil, os.Chmod(ends[1], fi.Mode().Perm()&^0o022)
	}
	f.t.Fatalf("fsVMs cannot run %q", argv)
	return nil, nil, nil
}

// othersRead reports whether a user other than the owner may read the file
// at path p on host: the file readable by others, each directory above it
// in the VM searchable by them.
func (f *fsVMs) othersRead(host, p string) bool {
	fi, err := os.Stat(f.local(host, p))
	if err != nil || fi.Mode().Perm()&0o004 == 0 {
		return false
	}
	for d := path.Dir(p); d != "/"; d = path.Dir(d) {
		if di, err := os.Stat(f.local(host, d)); err != nil || di.Mode().Perm()&0o001 == 0 {
			return false
		}
	}
	return true
}
