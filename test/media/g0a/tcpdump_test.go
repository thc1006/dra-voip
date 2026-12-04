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

package g0a

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// listening is tcpdump's ready line. Real tcpdump has its signal handlers set
// by then, so every fake installs its trap before it.
const listening = `echo "tcpdump: listening on fake0, link-type EN10MB (Ethernet), snapshot length 262144 bytes" >&2;`

// fakeTcpdump runs script with sh in place of tcpdump; the bridge is $1.
func fakeTcpdump(script string) Tcpdump {
	return Tcpdump{
		Command:   func(bridge string) *exec.Cmd { return exec.Command("sh", "-c", script, "sh", bridge) },
		Interrupt: func(pid int) error { return syscall.Kill(pid, syscall.SIGINT) },
	}
}

func captureDir(t *testing.T) string {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// gone fails unless pid is gone within a second; an orphan waits for init
// to reap it.
func gone(t *testing.T, pid int) {
	t.Helper()
	var err error
	for range 100 {
		if err = syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("kill(%d, 0) = %v, want ESRCH", pid, err)
}

func TestCaptureStop(t *testing.T) {
	dir := captureDir(t)
	td := fakeTcpdump(`trap 'echo "3 packets captured" >&2; echo "0 packets dropped by kernel" >&2; exit 0' INT
		echo "pid $$" >&2; printf abc;` + listening + `
		while :; do printf abc; sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !res.DropsKnown || res.KernelDrops != 0 {
		t.Errorf("Stop = %+v", res)
	}
	b, err := os.ReadFile(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil || len(b) == 0 || !bytes.Equal(b, bytes.Repeat([]byte("abc"), len(b)/3)) {
		t.Errorf("bridge.pcap = %q, %v", b, err)
	}
	stderr, err := os.ReadFile(filepath.Join(dir, "capture/tcpdump.stderr"))
	if err != nil || !strings.Contains(string(stderr), "listening on fake0") || !strings.Contains(string(stderr), "0 packets dropped by kernel") {
		t.Errorf("tcpdump.stderr = %q, %v", stderr, err)
	}
	gone(t, c.PID())
}

func TestCaptureDropsUnknown(t *testing.T) {
	td := fakeTcpdump(`trap 'exit 0' INT; echo "pid $$" >&2;` + listening + `while :; do sleep 0.01; done`)
	c, err := td.Start(t.Context(), "fake0", captureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err != nil || res.DropsKnown {
		t.Errorf("Stop = %+v, %v; want drops unknown", res, err)
	}
}
