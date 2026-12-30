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
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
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
	for _, tc := range []struct{ env, want, wantErr string }{
		{"", "podman", ""}, {"podman", "podman", ""}, {"docker", "docker", ""}, {"nerdctl", "", "nerdctl"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("CONTAINER_RUNTIME", tc.env)
			rt, err := containers.New()
			if tc.wantErr == "" && (err != nil || rt.Name != tc.want || rt.Cmd == nil || rt.Host == nil) {
				t.Errorf("New() = %+v, %v; want %s", rt, err, tc.want)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("New() error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestStartArgs(t *testing.T) {
	base := " --memory=16g --memory-swap=16g --log-driver k8s-file"
	for _, tc := range []struct {
		name string
		spec containers.Spec
		want string
	}{{
		name: "ua",
		spec: containers.Spec{
			Name:    "dravoip-g0a-ua-a",
			Image:   "localhost/dra-voip/pjsua:2.18-9-g1ddb4e0f",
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
			" localhost/dra-voip/pjsua:2.18-9-g1ddb4e0f pjsua-wrapper /out --null-audio",
	}, {
		name: "MAC",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", Network: "dravoip-n", IP: netip.MustParseAddr("10.77.10.5"), MAC: net.HardwareAddr{0x0a, 0x64, 10, 77, 10, 5}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network dravoip-n --ip 10.77.10.5 --mac-address 0a:64:0a:4d:0a:05 img",
	}, {
		name: "user",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", User: "10002:0"},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none --user 10002:0 img",
	}, {
		name: "no network",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", IP: netip.MustParseAddr("10.77.10.5"), Args: []string{"a"}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none img a",
	}, {
		name: "workdir",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", Workdir: "/cfg", Mounts: []containers.Mount{{Host: "/d", Container: "/cfg", ReadOnly: true}}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none -v /d:/cfg:ro -w /cfg img",
	}, {
		name: "sysctls",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", CapAdd: []string{"NET_ADMIN"},
			Sysctls: map[string]string{"net.ipv4.ip_forward": "1", "net.netfilter.nf_conntrack_udp_timeout": "30"}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none --cap-add NET_ADMIN" +
			" --sysctl net.ipv4.ip_forward=1 --sysctl net.netfilter.nf_conntrack_udp_timeout=30 img",
	}, {
		name: "env",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", Env: map[string]string{"PJSUA_PAUSE_FOR_MS": "400", "PJSUA_PAUSE_AT_MS": "9000"}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none -e PJSUA_PAUSE_AT_MS=9000 -e PJSUA_PAUSE_FOR_MS=400 img",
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

func TestStartArgsDocker(t *testing.T) {
	rt, calls := fakeRuntime("", "", nil)
	rt.Name = "docker"
	err := rt.Start(t.Context(), containers.Spec{
		Name: "dravoip-g0a-ua-a", Image: "img", Network: "dravoip-g0a", IP: netip.MustParseAddr("10.77.10.21"), KeepID: true,
		Mounts: []containers.Mount{{Host: "/x/ua-a/out", Container: "/out"}}, Args: []string{"pjsua-wrapper"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// docker has no keep-id; the image's user 10001 writes to /out as it is.
	want := "run -d --pull=never --name dravoip-g0a-ua-a --memory=16g --memory-swap=16g" +
		" --network dravoip-g0a --ip 10.77.10.21 -v /x/ua-a/out:/out img pjsua-wrapper"
	if got := strings.Join(slices.Concat(*calls...), " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
}

func TestStartArgsAsCaller(t *testing.T) {
	for _, tc := range []struct{ runtime, want string }{
		{"podman", " --log-driver k8s-file --network none"},
		{"docker", fmt.Sprintf(" --network none --hostname dravoip --add-host dravoip:127.0.0.1 --user %d:%d", os.Getuid(), os.Getgid())},
	} {
		rt, calls := fakeRuntime("", "", nil)
		rt.Name = tc.runtime
		if err := rt.Start(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", AsCaller: true}); err != nil {
			t.Fatal(err)
		}
		want := "run -d --pull=never --name dravoip-x --memory=16g --memory-swap=16g" + tc.want + " img"
		if got := strings.Join((*calls)[0], " "); got != want {
			t.Errorf("%s argv\n got %s\nwant %s", tc.runtime, got, want)
		}
	}
}

func TestStartArgsHostName(t *testing.T) {
	hosts := " --hostname dravoip --add-host dravoip:127.0.0.1"
	for _, tc := range []struct {
		runtime string
		spec    containers.Spec
		want    string
	}{
		{"podman", containers.Spec{}, " --log-driver k8s-file --network none"},
		{"docker", containers.Spec{}, " --network none" + hosts},
		{"docker", containers.Spec{Network: "dravoip-g0a"}, " --network dravoip-g0a"},
		{"docker", containers.Spec{NetnsOf: "dravoip-y"}, " --network container:dravoip-y"},
		{"podman", containers.Spec{Netns: "dravoip-lab-uanat"}, " --log-driver k8s-file --network ns:/run/netns/dravoip-lab-uanat"},
		{"docker", containers.Spec{HostNetwork: true}, " --network host"},
	} {
		rt, calls := fakeRuntime("", "", nil)
		rt.Name = tc.runtime
		tc.spec.Name, tc.spec.Image = "dravoip-x", "img"
		if err := rt.Start(t.Context(), tc.spec); err != nil {
			t.Fatal(err)
		}
		want := "run -d --pull=never --name dravoip-x --memory=16g --memory-swap=16g" + tc.want + " img"
		if got := strings.Join((*calls)[0], " "); got != want {
			t.Errorf("%s argv\n got %s\nwant %s", tc.runtime, got, want)
		}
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
		"foreign netns":    func(s *containers.Spec) { s.Network, s.Netns = "", "uanat" },
		"netns, network":   func(s *containers.Spec) { s.Netns = "dravoip-lab-uanat" },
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

func TestRunArgsHostNetwork(t *testing.T) {
	rt, calls := fakeRuntime("", "", nil)
	s := containers.Spec{Name: "dravoip-g0b-ua-a", Image: "img", HostNetwork: true, Args: []string{"a"}}
	if err := rt.Start(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	want := "run -d --pull=never --name dravoip-g0b-ua-a --memory=16g --memory-swap=16g --log-driver k8s-file --network host img a"
	if got := strings.Join((*calls)[0], " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
}

func TestHostNetworkConflicts(t *testing.T) {
	for name, change := range map[string]func(*containers.Spec){
		"network": func(s *containers.Spec) { s.Network = "dravoip-g0a" },
		"netns":   func(s *containers.Spec) { s.NetnsOf = "dravoip-g0a-relay-1" },
		"named":   func(s *containers.Spec) { s.Netns = "dravoip-lab-uanat" },
		"ip":      func(s *containers.Spec) { s.IP = netip.MustParseAddr("10.77.0.21") },
		"keep-id": func(s *containers.Spec) { s.KeepID = true },
	} {
		rt, calls := fakeRuntime("", "", nil)
		s := containers.Spec{Name: "dravoip-x", Image: "img", HostNetwork: true}
		change(&s)
		if err := rt.Start(t.Context(), s); err == nil || !strings.Contains(err.Error(), "host network") || len(*calls) != 0 {
			t.Errorf("%s: Start = %v, podman calls %q; want a host network error and no call", name, err, *calls)
		}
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
	want := "run --rm --pull=never --name dravoip-x --memory=16g --memory-swap=16g --log-driver k8s-file --network none img -c"
	if got := strings.Join((*calls)[0], " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
}

// The command gets a secret argument; an error names what stands for it.
func TestSecrets(t *testing.T) {
	s := containers.Spec{Name: "dravoip-x", Image: "img", Args: []string{"-u", "key=***"}, Secrets: map[string]string{"key=***": "key=hunter2"}}
	rt, calls := fakeRuntime("", "", &containers.ExitError{Code: 125})
	var attached []string
	rt.Attach = func(ctx context.Context, args ...string) *exec.Cmd {
		attached = args
		return exec.CommandContext(ctx, "false")
	}
	errs := map[string]error{"Start": rt.Start(t.Context(), s)}
	_, _, wait, err := rt.RunAttached(t.Context(), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	errs["RunAttached"] = wait()
	for name, argv := range map[string][]string{"Start": (*calls)[0], "RunAttached": attached} {
		if !slices.Equal(argv[len(argv)-3:], []string{"img", "-u", "key=hunter2"}) {
			t.Errorf("%s ran %q, want it to end in img -u key=hunter2", name, argv)
		}
		if err := errs[name]; err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "img -u key=***") {
			t.Errorf("%s error = %v, want one with img -u key=***", name, err)
		}
	}
}

func TestRun(t *testing.T) {
	rt, calls := fakeRuntime("out ", "err", nil)
	out, err := rt.Run(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", Args: []string{"-c"}})
	if err != nil || string(out) != "out err" {
		t.Errorf("Run = %q, %v; want stdout then stderr", out, err)
	}
	want := "run --pull=never --name dravoip-x --memory=16g --memory-swap=16g --log-driver k8s-file --network none img -c"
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
	// The child leaves the call's group with setsid, so the group kill does
	// not reach it, and holds the pipes. It writes its pid once it has left;
	// the context is canceled only then, and cleanup ends the child.
	pgid := filepath.Join(t.TempDir(), "pgid")
	t.Setenv("PGID_FILE", pgid)
	t.Cleanup(func() {
		if b, err := os.ReadFile(pgid); err == nil {
			if id, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && id > 1 {
				_ = syscall.Kill(id, syscall.SIGKILL)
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
			time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
		}
	}()
	_, _, err = rt.Cmd(ctx, "-c", `setsid sh -c 'echo $$ > "$PGID_FILE"; exec sleep 30' & exec sleep 30`)
	at := canceled.Load()
	if at == 0 {
		t.Fatalf("the fake did not start its child within 10s: %v", err)
	}
	took := time.Since(time.Unix(0, at))
	// An error well before WaitDelay would mean the child did not hold the
	// output.
	if err == nil || took < containers.WaitDelay-200*time.Millisecond || took > containers.WaitDelay+2*time.Second {
		t.Errorf("canceled Cmd = %v after %v, want an error after about %v", err, took, containers.WaitDelay)
	}
}

func TestDefaultCmdKillsGroup(t *testing.T) {
	t.Setenv("CONTAINER_RUNTIME", "")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Name = "sh"
	// The shell leads its own group and writes its pid, the group's, once
	// its child runs; the context ends 40 ms after that.
	pgid := filepath.Join(t.TempDir(), "pgid")
	t.Setenv("PGID_FILE", pgid)
	readPgid := func() int {
		b, err := os.ReadFile(pgid)
		if err != nil || !strings.HasSuffix(string(b), "\n") {
			return 0
		}
		id, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return id
	}
	t.Cleanup(func() {
		if id := readPgid(); id > 1 {
			_ = syscall.Kill(-id, syscall.SIGKILL)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var canceled atomic.Int64 // unix ns
	go func() {
		defer cancel()
		for range 1000 {
			if readPgid() > 1 {
				time.Sleep(40 * time.Millisecond) //nolint:forbidigo // lets the background sleep start
				canceled.Store(time.Now().UnixNano())
				return
			}
			time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
		}
	}()
	_, _, err = rt.Cmd(ctx, "-c", `sleep 120 & echo $$ > "$PGID_FILE"; wait`)
	at := canceled.Load()
	if at == 0 {
		t.Fatalf("the fake did not start its child within 10s: %v", err)
	}
	if took := time.Since(time.Unix(0, at)); err == nil || took > 500*time.Millisecond {
		t.Errorf("canceled Cmd = %v after %v, want an error at once", err, took)
	}
	if left := proctest.WaitGroup(t, readPgid(), 20*time.Second); len(left) > 0 {
		t.Errorf("group %d still runs %q: the child outlived the call", readPgid(), left)
	}
}

func TestDefaultCmdTermsGroup(t *testing.T) {
	t.Setenv("CONTAINER_RUNTIME", "")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Name = "sh"
	// As podman guards a container's creation against SIGTERM, the fake
	// takes SIGTERM to finish its work, here a mark; SIGKILL leaves none.
	dir := t.TempDir()
	pgid, mark := filepath.Join(dir, "pgid"), filepath.Join(dir, "mark")
	t.Setenv("PGID_FILE", pgid)
	t.Setenv("MARK_FILE", mark)
	readPgid := func() int {
		b, err := os.ReadFile(pgid)
		if err != nil || !strings.HasSuffix(string(b), "\n") {
			return 0
		}
		id, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return id
	}
	t.Cleanup(func() {
		if id := readPgid(); id > 1 {
			_ = syscall.Kill(-id, syscall.SIGKILL)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer cancel()
		for range 1000 {
			if readPgid() > 1 {
				return
			}
			time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
		}
	}()
	start := time.Now()
	_, _, err = rt.Cmd(ctx, "-c", `trap 'echo done > "$MARK_FILE"; exit 0' TERM; sleep 30 & echo $$ > "$PGID_FILE"; wait`)
	if b, _ := os.ReadFile(mark); string(b) != "done\n" || time.Since(start) > 5*time.Second {
		t.Errorf("canceled Cmd = %v after %v, mark %q; want the group's SIGTERM handled", err, time.Since(start), b)
	}
}

func TestCancelGroupGone(t *testing.T) {
	// A call that ended just as its context did: no group to signal.
	c := exec.Command("true")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if err := containers.CancelGroup(c.Process.Pid); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("CancelGroup of a reaped group = %v, want os.ErrProcessDone", err)
	}
}

func TestWaitDelayFor(t *testing.T) {
	// podman run gets longer: killed while it creates a container, it can
	// leave one that only storage knows.
	for args, want := range map[string]time.Duration{"run -d x": containers.RunWaitDelay, "run --pull=never x": containers.RunWaitDelay,
		"logs x": containers.WaitDelay, "rm -f x": containers.WaitDelay, "": containers.WaitDelay} {
		if got := containers.WaitDelayFor(strings.Fields(args)); got != want {
			t.Errorf("WaitDelayFor(%q) = %v, want %v", args, got, want)
		}
	}
}

func TestDefaultCmdRunWaitsLonger(t *testing.T) {
	t.Setenv("CONTAINER_RUNTIME", "")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	// A podman whose child leaves its group and holds the output.
	dir := t.TempDir()
	child := filepath.Join(dir, "child")
	rt.Name = filepath.Join(dir, "podman")
	if err := os.WriteFile(rt.Name, []byte("#!/bin/sh\nsetsid sh -c 'echo $$ > \"$CHILD_FILE\"; exec sleep 30' &\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHILD_FILE", child)
	pid := func() int {
		b, err := os.ReadFile(child)
		if err != nil || !strings.HasSuffix(string(b), "\n") {
			return 0
		}
		id, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return id
	}
	t.Cleanup(func() {
		if id := pid(); id > 1 {
			_ = syscall.Kill(id, syscall.SIGKILL)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := rt.Cmd(ctx, "run", "-d", "x")
		done <- err
	}()
	for i := 0; pid() <= 1; i++ {
		if i == 1000 {
			t.Fatal("the fake did not start its child within 10s")
		}
		time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	cancel()
	// Past WaitDelay, a podman run is still waited for.
	select {
	case err := <-done:
		t.Fatalf("podman run returned %v within %v of its cancel", err, containers.WaitDelay+time.Second)
	case <-time.After(containers.WaitDelay + time.Second):
	}
	_ = syscall.Kill(pid(), syscall.SIGKILL)
	select {
	case err := <-done:
		if err == nil {
			t.Error("a canceled podman run returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("podman run still waits after its child ended")
	}
}
