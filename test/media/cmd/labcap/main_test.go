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

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// TestMain puts a sudo, tcpdump and ip that refuse to run first on PATH,
// so that no test reaches the real ones.
func TestMain(m *testing.M) {
	// TestSignals' child gets them with its parent's PATH, and a signal
	// ends it before it could remove a directory of its own.
	if os.Getenv(signalHelper) != "" {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "labcap-test")
	for _, name := range []string{"sudo", "tcpdump", "ip"} {
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$0 refused in a test\" >&2\nexit 1\n"), 0o755)
		}
	}
	if err == nil {
		err = os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// fakeTcpdump listens on its interface, lm-ua-2 300 ms late, and ends
// with exit status code on SIGINT; on the interface fail it exits with 1
// before it listens, and when the test ends. With mkdir set, each makes
// that directory first.
func fakeTcpdump(fail, code, mkdir string) g0a.Tcpdump {
	script := `trap 'echo "3 packets captured" >&2; exit $3' INT
[ -z "$4" ] || mkdir -p "$4"
[ "$1" != "$2" ] || exit 1
[ "$1" != lm-ua-2 ] || sleep 0.3
printf pcap; echo "listening on $1" >&2
while kill -0 $PPID 2>/dev/null; do sleep 0.01; done`
	return g0a.Tcpdump{Ready: g0a.ReadyListening, Command: func(iface string) *exec.Cmd {
		return exec.Command("sh", "-c", script, "sh", iface, fail, code, mkdir)
	}}
}

// stats answers ip -s -j link show lab-media, and fails t when asked
// with a done context, as a real command would not run.
func stats(t *testing.T) func(context.Context, ...string) ([]byte, error) {
	return func(ctx context.Context, _ ...string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			t.Errorf("link statistics read with a done context: %v", err)
		}
		return []byte(`[{"ifname":"lab-media","stats64":{"tx":{"dropped":0}}}]`), nil
	}
}

// captureFiles are the stderr, record and exit file of each capture, by
// interface, as G0b names them under capture/.
func captureFiles() map[string][3]string {
	files := map[string][3]string{"lab-media": {"tcpdump.stderr", "bridge.json", "tcpdump.exit"}}
	for _, vm := range lab.G0b().Names() {
		base := "tap-lm-" + vm
		files["lm-"+vm] = [3]string{base + ".stderr", base + ".json", base + ".exit"}
	}
	return files
}

// waitReady waits up to 10 s for dir/capture/ready.
func waitReady(t *testing.T, dir string) {
	t.Helper()
	ready := filepath.Join(dir, "capture", "ready")
	tick, deadline := time.NewTicker(10*time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for _, err := os.Stat(ready); err != nil; _, err = os.Stat(ready) {
		select {
		case <-deadline:
			t.Fatal("no capture/ready after 10 s")
		case <-tick.C:
		}
	}
}

func TestCapture(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- capture(ctx, fakeTcpdump("", "0", ""), stats(t), lab.G0b(), dir) }()
	waitReady(t, dir)
	files := captureFiles()
	for iface, f := range files {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f[0])); !strings.Contains(string(b), "listening on "+iface) {
			t.Errorf("at ready, %s = %q, %v; want it listening", f[0], b, err)
		}
	}
	t0 := time.Now()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("capture() = %v", err)
	}
	for _, f := range files {
		var r g0a.CaptureRecord
		b, err := os.ReadFile(filepath.Join(dir, "capture", f[1]))
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if err != nil || r.End.IsZero() || !r.Stop.Signaled || r.SignalAt.Before(t0) {
			t.Errorf("%s = %+v, %v; want a capture stopped by SIGINT after %v", f[1], r, err, t0)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f[2])); string(b) != "0\n" {
			t.Errorf("%s = %q, %v; want 0", f[2], b, err)
		}
	}
	for _, f := range g0a.LinkStatsFiles {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("no link statistics: %v", err)
		}
	}
}

func TestCaptureStartFails(t *testing.T) {
	dir := t.TempDir()
	// The ready file of an earlier run in the same directory.
	if err := os.MkdirAll(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "capture", "ready"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := capture(t.Context(), fakeTcpdump("lm-ua-2", "0", ""), stats(t), lab.G0b(), dir)
	if err == nil || !strings.Contains(err.Error(), "lm-ua-2") {
		t.Errorf("capture() = %v, want the failure on lm-ua-2", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "capture", "ready")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("capture/ready after a failed start: %v", err)
	}
	// The captures started before it are stopped.
	for iface, f := range captureFiles() {
		if iface == "lm-ua-2" {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f[2])); string(b) != "0\n" {
			t.Errorf("%s = %q, %v; want 0", f[2], b, err)
		}
	}
}

func TestCaptureStopFails(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- capture(ctx, fakeTcpdump("", "3", ""), stats(t), lab.G0b(), dir) }()
	waitReady(t, dir)
	cancel()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "exited with 3") {
		t.Errorf("capture() of tcpdumps that exit with 3 = %v, want that error", err)
	}
}

func TestCaptureReadyFails(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "capture", "ready")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- capture(ctx, fakeTcpdump("", "0", ready), stats(t), lab.G0b(), dir) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatalf("capture() with capture/ready a directory = %v only after its context ended at 10 s; want it to return without waiting", <-done)
	}
	if err == nil || !strings.Contains(err.Error(), "ready") {
		t.Errorf("capture() with capture/ready a directory = %v, want the error writing it", err)
	}
	for _, f := range captureFiles() {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f[2])); string(b) != "0\n" {
			t.Errorf("%s = %q, %v; want 0", f[2], b, err)
		}
	}
}

// signalHelper makes the test binary TestSignals' child.
const signalHelper = "LABCAP_SIGNAL_HELPER"

// TestSignals runs the test binary again as labcap with a fake capture,
// and checks that each signal ends the capture's context and labcap exits 0.
func TestSignals(t *testing.T) {
	if os.Getenv(signalHelper) != "" {
		os.Args = []string{"labcap", "-state", "s", "-out", "o"}
		os.Exit(mainWith(func(ctx context.Context, _, _ string) error {
			fmt.Println("capturing")
			<-ctx.Done()
			fmt.Println("stopped")
			return nil
		}))
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSignals$")
		cmd.Env = append(os.Environ(), signalHelper+"=1")
		cmd.Stderr = os.Stderr
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(out)
		if line, err := r.ReadString('\n'); line != "capturing\n" {
			t.Fatalf("%v: labcap wrote %q, %v; want capturing", sig, line, err)
		}
		if err := cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		rest, _ := io.ReadAll(r)
		if err := cmd.Wait(); err != nil || string(rest) != "stopped\n" {
			t.Errorf("%v: labcap ended with %v after %q, want exit 0 after stopped", sig, err, rest)
		}
	}
}

func TestRun(t *testing.T) {
	for _, capErr := range []error{nil, errors.New("no tap")} {
		var got []string
		capt := func(_ context.Context, state, out string) error {
			got = append(got, state, out)
			return capErr
		}
		want := 0
		if capErr != nil {
			want = 1
		}
		if code := run(t.Context(), []string{"-state", "s", "-out", "o"}, io.Discard, capt); code != want || !slices.Equal(got, []string{"s", "o"}) {
			t.Errorf("with capture error %v: run() = %d, captured %q; want %d, [s o]", capErr, code, got, want)
		}
	}
}

func TestRunUsage(t *testing.T) {
	capt := func(context.Context, string, string) error {
		t.Error("capture started on a usage error")
		return nil
	}
	for _, args := range [][]string{nil, {"-state", "s"}, {"-out", "o"}, {"-state", "s", "-out", "o", "x"}, {"-x"}} {
		if got := run(t.Context(), args, io.Discard, capt); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
}
