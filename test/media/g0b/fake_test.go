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
