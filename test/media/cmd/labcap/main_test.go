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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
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

// stats answers sudo tcpdump --version and ip -s -j link show lab-media,
// and fails t when asked with a done context, as a real command would not
// run.
func stats(t *testing.T) func(context.Context, ...string) ([]byte, error) {
	return func(ctx context.Context, argv ...string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			t.Errorf("link statistics read with a done context: %v", err)
		}
		if slices.Equal(argv, []string{"sudo", "-n", "--", "tcpdump", "--version"}) {
			return []byte("tcpdump version 4.99.5\n"), nil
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
	if b, err := os.ReadFile(filepath.Join(dir, "capture", "tcpdump-version.txt")); string(b) != "tcpdump version 4.99.5\n" {
		t.Errorf("tcpdump-version.txt = %q, %v; want what tcpdump --version printed", b, err)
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
		os.Exit(mainWith(func(ctx context.Context, _ options) error {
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
	noTap := errors.New("no tap")
	for _, tc := range []struct {
		args   string
		capErr error
		code   int
		want   options // zero when nothing is captured
	}{
		{"-state s -out o", nil, 0, options{state: "s", out: "o"}},
		{"-state s -out o", noTap, 1, options{state: "s", out: "o"}},
		{"-state s -out o -relays f -ssh k", nil, 0, options{"s", "o", "f", "k", "", 0}},
		{"-state s -out o -relays f -ssh k -netem ua-a,ua-b", nil, 0, options{"s", "o", "f", "k", "ua-a,ua-b", 0}},
		{"-state s -out o -relays f -ssh k -netem ua-a,ua-b -netem-rtp 4100", nil, 0, options{"s", "o", "f", "k", "ua-a,ua-b", 4100}},
		{"-state s -out o -relays f -ssh k -netem ua-a -netem-rtp 69636", nil, 2, options{}},
		{"-state s -out o -relays f -ssh k -netem ua-a -netem-rtp 0", nil, 2, options{}},
		{"-state s -out o -relays f -ssh k -netem-rtp 4100", nil, 2, options{}},
		{"-state s -out o -netem ua-a", nil, 2, options{}},
		{"-state s -out o -relays f", nil, 2, options{}},
		{"-state s -out o -ssh k", nil, 2, options{}},
		{"-state s", nil, 2, options{}},
	} {
		var got options
		capt := func(_ context.Context, o options) error {
			got = o
			return tc.capErr
		}
		if code := run(t.Context(), strings.Fields(tc.args), io.Discard, capt); code != tc.code || got != tc.want {
			t.Errorf("run(%s) with capture error %v = %d, captured %+v; want %d, %+v", tc.args, tc.capErr, code, got, tc.code, tc.want)
		}
	}
}

// The netem is on before the first capture and taken off after the last,
// also when a capture fails. Without -netem there is none.
func TestLabCaptureNetem(t *testing.T) {
	old := startNetem
	t.Cleanup(func() { startNetem = old })
	file := writeBlocks(t, block("b-1", "10.77.0.11", 16400, 1024, 26400))
	for _, tc := range []struct {
		netem          string
		rtp            uint16
		startErr, want string
		start          string
	}{
		{"ua-a,ua-b", 0, "", "refused in a test", "start [ua-a ua-b] [] captured false"}, // by TestMain's tcpdump
		{"ua-a,ua-b", 4100, "", "refused in a test", "start [ua-a ua-b] [4100] captured false"},
		{"ua-a,ua-b", 0, "no module", "no module", "start [ua-a ua-b] [] captured false"},
		{"", 0, "", "refused in a test", ""},
	} {
		var calls []string
		out := t.TempDir()
		captured := func() bool {
			_, err := os.Stat(filepath.Join(out, "capture"))
			return err == nil
		}
		startNetem = func(_ context.Context, d g0b.Deps, dir, _ string, uas []string, more ...uint16) (func(context.Context) error, error) {
			calls = append(calls, fmt.Sprintf("start %v %v captured %v", uas, more, captured()))
			if dir != out || d.SSH.Key != "k/id_ed25519" || d.StateDir != "s" || d.Sleep(t.Context(), 0) != nil {
				t.Errorf("netem started in %s with %+v", dir, d)
			}
			if tc.startErr != "" {
				return nil, errors.New(tc.startErr)
			}
			return func(ctx context.Context) error {
				calls = append(calls, fmt.Sprintf("stop captured %v", captured()))
				return errors.Join(ctx.Err(), errors.New("htb stays"))
			}, nil
		}
		err := labCapture(t.Context(), options{"s", out, file, "k", tc.netem, tc.rtp})
		var want []string
		if tc.netem != "" {
			want = []string{tc.start}
		}
		stops := tc.netem != "" && tc.startErr == ""
		if stops {
			want = append(want, "stop captured true")
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "htb stays") != stops || !slices.Equal(calls, want) {
			t.Errorf("-netem %q, start error %q: labCapture() = %v after %q; want %q after %q", tc.netem, tc.startErr, err, calls, tc.want, want)
		}
	}
}

// writeBlocks writes a list of an EndpointOwnership with blocks and
// returns its file.
func writeBlocks(t *testing.T, blocks ...v1alpha1.BlockEntry) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "eos.json")
	b, err := json.Marshal(v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: blocks}}}})
	if err == nil {
		err = os.WriteFile(file, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func block(name, ip string, gate int32, media int64, backend int32) v1alpha1.BlockEntry {
	b := v1alpha1.BlockEntry{Name: name, AdvertisedIP: ip, MediaFirst: media, MediaLast: media + 3}
	b.GateIngress.Port, b.RelayBackend.Port = gate, backend
	return b
}

// TestLabCaptureRelays runs labcap's own capture with stand-ins for sudo,
// ip and ssh, up to the check of the filter on the VM of the two blocks,
// which fails here: the taps started before it are stopped.
func TestLabCaptureRelays(t *testing.T) {
	bin, dir, keys := t.TempDir(), t.TempDir(), t.TempDir()
	log := filepath.Join(bin, "ssh.log")
	for name, script := range map[string]string{
		"sudo": `case "$*" in *--version*) echo "tcpdump version 4.99.5"; exit ;; esac
trap 'echo "0 packets captured" >&2; exit 0' INT
printf pcap; echo "listening on tap" >&2
while kill -0 $PPID 2>/dev/null; do sleep 0.01; done`,
		"ip": `echo '[{"ifname":"lab-media","stats64":{"tx":{"dropped":0}}}]'`,
		"ssh": `echo "$*" >>"` + log + `"
case "$*" in
*--version*) echo "tcpdump version 4.99.5"; echo "libpcap version 1.10.5" ;;
*) echo "bad filter" >&2; exit 1 ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(keys, "id_ed25519"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	file := writeBlocks(t, block("b-1", "10.77.0.11", 16400, 1024, 26400), block("b-2", "10.77.0.11", 16401, 1028, 26401))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	err := labCapture(ctx, options{t.TempDir(), dir, file, keys, "", 0})
	if err == nil || !strings.Contains(err.Error(), "capture on worker-a") || !strings.Contains(err.Error(), "bad filter") {
		t.Errorf("labCapture() = %v, want the filter check's failure on worker-a", err)
	}
	b, err := os.ReadFile(log)
	calls := strings.Split(strings.TrimSpace(string(b)), "\n")
	if err != nil || len(calls) != 2 {
		t.Fatalf("ssh ran with %q, %v; want the version, then the filter", calls, err)
	}
	for _, want := range []string{filepath.Join(keys, "id_ed25519"), filepath.Join(keys, "known_hosts"), "dravoip@", "tcp port 26400", "udp portrange 1024-1027", "udp port 16400",
		"tcp port 26401", "udp portrange 1028-1031", "udp port 16401"} {
		if !strings.Contains(calls[1], want) {
			t.Errorf("the filter's check ran %q, want %q in it", calls[1], want)
		}
	}
	for _, f := range captureFiles() {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f[2])); string(b) != "0\n" {
			t.Errorf("%s = %q, %v; want 0", f[2], b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "capture", "ready")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("capture/ready without the relays' capture: %v", err)
	}
}

// TestCaptureMore checks that a further capture listens before ready and
// is stopped with the others, also when one after it cannot start.
func TestCaptureMore(t *testing.T) {
	for _, fail := range []bool{false, true} {
		dir, dir2 := t.TempDir(), t.TempDir()
		if err := os.Mkdir(filepath.Join(dir2, "capture"), 0o755); err != nil {
			t.Fatal(err)
		}
		more := []start{func(ctx context.Context) (*g0b.Captures, error) {
			if _, err := os.Stat(filepath.Join(dir, "capture", "ready")); err == nil {
				t.Error("ready before the further capture")
			}
			return g0b.StartCaptures(ctx, fakeTcpdump("", "0", ""), stats(t), lab.G0b(), dir2)
		}}
		if fail {
			more = append(more, func(context.Context) (*g0b.Captures, error) { return nil, errors.New("no relay") })
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- capture(ctx, fakeTcpdump("", "0", ""), stats(t), lab.G0b(), dir, more...) }()
		if !fail {
			waitReady(t, dir)
			cancel()
		}
		if err := <-done; fail != (err != nil && strings.Contains(err.Error(), "no relay")) {
			t.Errorf("with a failing start %v: capture() = %v", fail, err)
		}
		for _, d := range []string{dir, dir2} {
			for _, f := range captureFiles() {
				if b, err := os.ReadFile(filepath.Join(d, "capture", f[2])); string(b) != "0\n" {
					t.Errorf("with a failing start %v: %s = %q, %v; want 0", fail, f[2], b, err)
				}
			}
		}
	}
}
