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

package containers_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// fakeRuntime records each argv and answers with the given output and error.
func fakeRuntime(stdout, stderr string, err error) (*containers.Runtime, *[][]string) {
	var calls [][]string
	return &containers.Runtime{Name: "podman", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		calls = append(calls, slices.Clone(args))
		return []byte(stdout), []byte(stderr), err
	}}, &calls
}

func TestNew(t *testing.T) {
	for _, tc := range []struct{ env, wantErr string }{
		{"", ""}, {"podman", ""}, {"docker", "not supported yet"}, {"nerdctl", "nerdctl"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("CONTAINER_RUNTIME", tc.env)
			rt, err := containers.New()
			if tc.wantErr == "" && (err != nil || rt.Name != "podman" || rt.Cmd == nil) {
				t.Errorf("New() = %+v, %v", rt, err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("New() error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestStartArgs(t *testing.T) {
	base := " --memory=16g --memory-swap=16g"
	for _, tc := range []struct {
		name string
		spec containers.Spec
		want string
	}{{
		name: "ua",
		spec: containers.Spec{
			Name:    "dravoip-g0a-ua-a",
			Image:   "localhost/dra-voip/pjsua:2.18",
			Labels:  map[string]string{"io.dravoip.tool": "g0run", "io.dravoip.run": "r1"},
			Network: "dravoip-g0a",
			IP:      netip.MustParseAddr("10.77.10.21"),
			KeepID:  true,
			Tmpfs:   []string{"/run/pjsua:rw,size=256m,mode=1777"},
			Mounts:  []containers.Mount{{Host: "/x/ua-a/out", Container: "/out"}, {Host: "/x/ua-a/in", Container: "/in", ReadOnly: true}},
			Args:    []string{"pjsua-wrapper", "/out", "--null-audio"},
		},
		want: "run -d --pull=never --name dravoip-g0a-ua-a --label io.dravoip.run=r1 --label io.dravoip.tool=g0run" + base +
			" --network dravoip-g0a --ip 10.77.10.21 --userns=keep-id:uid=10001,gid=10001" +
			" --tmpfs /run/pjsua:rw,size=256m,mode=1777 -v /x/ua-a/out:/out -v /x/ua-a/in:/in:ro" +
			" localhost/dra-voip/pjsua:2.18 pjsua-wrapper /out --null-audio",
	}, {
		name: "no network",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", IP: netip.MustParseAddr("10.77.10.5"), Args: []string{"a"}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none img a",
	}, {
		name: "workdir",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", Workdir: "/cfg", Mounts: []containers.Mount{{Host: "/d", Container: "/cfg", ReadOnly: true}}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none -v /d:/cfg:ro -w /cfg img",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			rt, calls := fakeRuntime("", "", nil)
			if err := rt.Start(t.Context(), tc.spec); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(slices.Concat(*calls...), " "); got != tc.want {
				t.Errorf("argv\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestStartRefusesBadSpec(t *testing.T) {
	ok := containers.Spec{Name: "dravoip-x", Image: "img", Network: "dravoip-g0a", Workdir: "/cfg",
		Mounts: []containers.Mount{{Host: "/d", Container: "/cfg"}}}
	for name, change := range map[string]func(*containers.Spec){
		"foreign name":     func(s *containers.Spec) { s.Name = "x-dravoip-a" },
		"image as option":  func(s *containers.Spec) { s.Image = "--privileged" },
		"no image":         func(s *containers.Spec) { s.Image = "" },
		"host network":     func(s *containers.Spec) { s.Network = "host" },
		"named volume":     func(s *containers.Spec) { s.Mounts[0].Host = "cfg" },
		"colon in host":    func(s *containers.Spec) { s.Mounts[0].Host = "/d:/etc" },
		"relative target":  func(s *containers.Spec) { s.Mounts[0].Container = "cfg" },
		"relative workdir": func(s *containers.Spec) { s.Workdir = "cfg" },
	} {
		rt, calls := fakeRuntime("", "", nil)
		s := ok
		s.Mounts = slices.Clone(ok.Mounts)
		change(&s)
		if _, err := rt.RunOnce(t.Context(), s); rt.Start(t.Context(), s) == nil || err == nil || len(*calls) != 0 {
			t.Errorf("%s: accepted, or podman called: %q", name, *calls)
		}
	}
	rt, _ := fakeRuntime("", "", nil)
	if err := rt.Start(t.Context(), ok); err != nil {
		t.Errorf("good spec refused: %v", err)
	}
}

func TestRunOnce(t *testing.T) {
	rt, calls := fakeRuntime("out ", "boom", &containers.ExitError{Code: 255, Stderr: "boom"})
	out, err := rt.RunOnce(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", Args: []string{"-c"}})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("RunOnce error = %v, want one containing boom", err)
	}
	if string(out) != "out boom" {
		t.Errorf("output %q, want stdout then stderr", out)
	}
	want := "run --rm --pull=never --name dravoip-x --memory=16g --memory-swap=16g --network none img -c"
	if got := strings.Join((*calls)[0], " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
}

func TestRun(t *testing.T) {
	rt, calls := fakeRuntime("out ", "err", nil)
	out, err := rt.Run(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", Args: []string{"-c"}})
	if err != nil || string(out) != "out err" {
		t.Errorf("Run = %q, %v; want stdout then stderr", out, err)
	}
	want := "run --pull=never --name dravoip-x --memory=16g --memory-swap=16g --network none img -c"
	if got := strings.Join((*calls)[0], " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
}

func TestDefaultCmd(t *testing.T) {
	t.Setenv("CONTAINER_RUNTIME", "")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Name = "sh" // the default Cmd runs the program named at call time
	stdout, stderr, err := rt.Cmd(t.Context(), "-c", "echo o; echo e >&2; exit 3")
	exit, ok := errors.AsType[*containers.ExitError](err)
	if !ok || exit.Code != 3 || exit.Stderr != "e\n" || string(stdout) != "o\n" || string(stderr) != "e\n" {
		t.Errorf("Cmd = %q, %q, %v", stdout, stderr, err)
	}
}

func TestDefaultCmdOwnGroup(t *testing.T) {
	t.Setenv("CONTAINER_RUNTIME", "")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Name = "sh"
	// Field 5 of /proc/<pid>/stat is the process group.
	out, _, err := rt.Cmd(t.Context(), "-c", `cut -d" " -f5 /proc/$$/stat`)
	if err != nil {
		t.Fatal(err)
	}
	if pgid := strings.TrimSpace(string(out)); pgid == strconv.Itoa(syscall.Getpgrp()) {
		t.Errorf("podman runs in the caller's process group %s, where a terminal Ctrl-C reaches it", pgid)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := rt.Cmd(ctx, "-c", "exec sleep 10"); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("canceled Cmd = %v after %v, want an error at once", err, time.Since(start))
	}
}

func TestDefaultCmdChildHoldsOutput(t *testing.T) {
	t.Setenv("CONTAINER_RUNTIME", "")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Name = "sh"
	// The fake writes its pid, its group's since Cmd gives it a group of its
	// own, once the child runs; the context is canceled only then, so every
	// run has a child holding the pipes, and cleanup ends the group.
	pgid := filepath.Join(t.TempDir(), "pgid")
	t.Setenv("PGID_FILE", pgid)
	t.Cleanup(func() {
		if b, err := os.ReadFile(pgid); err == nil {
			if id, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && id > 1 {
				_ = syscall.Kill(-id, syscall.SIGKILL)
			}
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var canceled atomic.Int64 // unix ns
	go func() {
		defer cancel()
		for range 1000 {
			if b, err := os.ReadFile(pgid); err == nil && strings.HasSuffix(string(b), "\n") {
				canceled.Store(time.Now().UnixNano())
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	_, _, err = rt.Cmd(ctx, "-c", `sleep 30 & echo $$ > "$PGID_FILE"; exec sleep 30`)
	at := canceled.Load()
	if at == 0 {
		t.Fatalf("the fake did not start its child within 10s: %v", err)
	}
	took := time.Since(time.Unix(0, at))
	if err == nil || took > containers.WaitDelay+2*time.Second {
		t.Errorf("canceled Cmd = %v after %v, want an error within %v", err, took, containers.WaitDelay)
	}
}
