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
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// localVM runs an ssh argv's remote command with the local sh, in a
// directory holding files a remote shell would glob --dis-codec=* and lr
// onto. Its PATH has only sh, sudo as the given script and the stubs.
func localVM(t *testing.T, sudo string) lab.Exec {
	dir, bin := t.TempDir(), t.TempDir()
	for _, n := range []string{"--dis-codec=x", "lr"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\n"+sudo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", filepath.Join(bin, "sh")); err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		if argv[0] != "ssh" || argv[len(argv)-2] != "--" || !strings.HasSuffix(argv[len(argv)-3], "@10.78.0.21") {
			t.Fatalf("not ssh to ua-1: %q", argv)
		}
		c := exec.CommandContext(ctx, "sh", "-c", argv[len(argv)-1])
		c.Dir, c.Env = dir, append(os.Environ(), "PATH="+bin+":"+stubDir)
		var stdout, stderr bytes.Buffer
		c.Stdout, c.Stderr = &stdout, &stderr
		err := c.Run()
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			err = &lab.ExitError{Code: exit.ExitCode(), Stderr: stderr.String()}
		}
		return stdout.Bytes(), stderr.Bytes(), err
	}
}

// echoSudo passes sudo -n -l and prints the argv of any other command,
// NUL-separated, in place of running it.
const echoSudo = `[ "$1" = -n ] || exit 3
shift
[ "$1" = -l ] && exit 0
printf '%s\0' "$@" > "$OUT"
`

func TestRemoteUAArgvSurvivesShell(t *testing.T) {
	out := filepath.Join(t.TempDir(), "argv")
	t.Setenv("OUT", out)
	tp := topology.G0b()
	args, err := g0a.CallerArgs(tp, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ua, _ := tp.UA("ua-a")
	vm, _ := lab.G0b().HostOf("ua-a")
	rt := RemoteRuntime(localVM(t, echoSudo), testSSH(t), vm.Mgmt)
	if err := rt.Start(t.Context(), UASpec(tp, ua, testRunID, args)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	got := strings.Split(string(bytes.TrimSuffix(b, []byte{0})), "\x00")
	if err != nil || got[0] != "podman" || !slices.Equal(got[len(got)-len(args):], args) {
		t.Errorf("command run by sudo %q, %v; want podman ... then %q", got, err, args)
	}
	for _, a := range []string{"--dis-codec=*", "--outbound=sip:10.77.0.10;lr"} {
		if !slices.Contains(got, a) {
			t.Errorf("remote argv lacks %q: %q", a, got)
		}
	}
}

func TestRemoteRuntimeSudoFails(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	t.Setenv("RAN", ran)
	vm, _ := lab.G0b().HostOf("ua-a")
	failing := RemoteRuntime(localVM(t, `[ "$2" = -l ] && { echo "sudo: a password is required" >&2; exit 1; }
: > "$RAN"
`), testSSH(t), vm.Mgmt)
	ok, err := failing.Exists(t.Context(), "dravoip-g0b-ua-a")
	if ok || !errors.Is(err, ErrSudo) || !strings.Contains(err.Error(), "a password is required") {
		t.Errorf("Exists with a failing sudo = %v, %v; want ErrSudo, not a missing container", ok, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("podman ran after the sudo probe failed")
	}
	// podman itself exiting 1 still reads as no such container.
	absent := RemoteRuntime(localVM(t, `[ "$2" = -l ] && exit 0
exit 1
`), testSSH(t), vm.Mgmt)
	if ok, err := absent.Exists(t.Context(), "dravoip-g0b-ua-a"); ok || err != nil {
		t.Errorf("Exists when podman exits 1 = %v, %v; want false, nil", ok, err)
	}
}

func TestRemoteRuntimeExitCodes(t *testing.T) {
	for _, tc := range []struct {
		code            int
		exists, exitErr bool
		transport       bool
	}{{1, false, false, false}, {125, false, true, false}, {255, false, false, true}} {
		e := func(context.Context, []string, []byte) ([]byte, []byte, error) {
			return nil, []byte("boom"), &lab.ExitError{Code: tc.code, Stderr: "boom"}
		}
		rt := RemoteRuntime(e, testSSH(t), cpAddr)
		ok, err := rt.Exists(t.Context(), "dravoip-g0b-ua-a")
		_, isExit := errors.AsType[*containers.ExitError](err)
		if ok != tc.exists || isExit != tc.exitErr || errors.Is(err, lab.ErrTransport) != tc.transport || (tc.code == 1) != (err == nil) {
			t.Errorf("exit %d: Exists = %v, %v", tc.code, ok, err)
		}
	}
}

func TestUASpecG0b(t *testing.T) {
	tp := topology.G0b()
	ua, _ := tp.UA("ua-a")
	s := UASpec(tp, ua, testRunID, []string{"--null-audio"})
	run := "/var/lib/dravoip/runs/" + testRunID + "/ua-a"
	want := containers.Spec{
		Name: "dravoip-g0b-ua-a", Image: g0a.PjsuaImage, HostNetwork: true,
		Labels: map[string]string{"io.dravoip.tool": "g0run", "io.dravoip.run": testRunID},
		Tmpfs:  []string{"/run/pjsua:rw,size=256m,mode=1777"},
		Mounts: []containers.Mount{{Host: run + "/out", Container: "/out"}, {Host: run + "/in", Container: "/in", ReadOnly: true}},
		Args:   []string{"pjsua-wrapper", "/out", "--null-audio"},
	}
	if s.Name != want.Name || s.Image != want.Image || !s.HostNetwork || s.KeepID || s.Network != "" || s.IP.IsValid() ||
		!slices.Equal(s.Tmpfs, want.Tmpfs) || !slices.Equal(s.Mounts, want.Mounts) || !slices.Equal(s.Args, want.Args) ||
		len(s.Labels) != 2 || s.Labels["io.dravoip.run"] != testRunID || s.Labels["io.dravoip.tool"] != "g0run" {
		t.Errorf("UASpec =\n%+v\nwant\n%+v", s, want)
	}
}
