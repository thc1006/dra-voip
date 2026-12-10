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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestCaptureIfaces(t *testing.T) {
	want := []string{"lab-media", "lm-cp", "lm-worker-a", "lm-worker-b", "lm-ua-1", "lm-ua-2"}
	if got := CaptureIfaces(lab.G0b()); !slices.Equal(got, want) {
		t.Errorf("CaptureIfaces = %q, want %q", got, want)
	}
}

func TestHostTcpdumpCommand(t *testing.T) {
	fakeSudo(t, "", 0) // a command that starts never reaches the real sudo
	td := HostTcpdump(t.TempDir())
	if td.Ready != g0a.ReadyListening || td.Interrupt != nil {
		t.Errorf("HostTcpdump is not ReadyListening with no Interrupt: %+v", td)
	}
	c := td.Command("lm-ua-1")
	want := []string{"sudo", "-n", "--", "tcpdump", "-i", "lm-ua-1", "--immediate-mode", "-s", "0", "-U", "-w", "-"}
	if c.Err != nil || !slices.Equal(c.Args, want) {
		t.Errorf("command %q, %v; want %q", c.Args, c.Err, want)
	}
	for _, iface := range []string{"eth0", "lm-other", "lg-x; kill 1"} {
		c := td.Command(iface)
		if err := c.Start(); err == nil {
			_ = c.Process.Kill()
			_ = c.Wait()
			t.Errorf("%s: command %q starts", iface, c.Args)
		}
	}
}

// fakeSudo puts a sudo on PATH that runs a tcpdump stand-in: it writes
// before it listens, as tcpdump writes the pcap header, its first line is
// tcpdump's listening line, with no pid, and SIGINT makes it print its
// counts and exit with code. On interface fail it exits at once instead.
// It logs its argv to the returned file, its pid to pids and, on SIGINT,
// to pids.int.
func fakeSudo(t *testing.T, fail string, code int) (log, pids string) {
	dir := t.TempDir()
	log, pids = filepath.Join(dir, "argv"), filepath.Join(dir, "pids")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + log + `"
echo $$ >> "` + pids + `"
if [ "$5" = "` + fail + `" ]; then echo "tcpdump: $5: No such device exists" >&2; exit 1; fi
trap 'echo $$ >> "` + pids + `.int"; echo "3 packets captured" >&2; echo "0 packets dropped by kernel" >&2; exit ` + strconv.Itoa(code) + `' INT
printf abc
echo "tcpdump: listening on $5, link-type EN10MB (Ethernet), snapshot length 262144 bytes" >&2
while :; do printf abc; sleep 0.01; done
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if p := HostTcpdump(t.TempDir()).Command("lm-ua-1").Path; filepath.Dir(p) != dir {
		t.Fatalf("the capture command is %s, not the fake sudo in %s", p, dir)
	}
	return log, pids
}

func TestHostCaptureFirstLineIsListening(t *testing.T) {
	log, _ := fakeSudo(t, "", 0)
	dir := t.TempDir()
	pcap, stderr := filepath.Join(dir, "tap-lm-ua-1.pcap"), filepath.Join(dir, "tap-lm-ua-1.stderr")
	c, err := HostTcpdump(t.TempDir()).StartFiles(t.Context(), "lm-ua-1", pcap, stderr)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Stop()
	if err != nil || res.ExitCode != 0 || !res.DropsKnown {
		t.Errorf("Stop = %+v, %v", res, err)
	}
	if b, err := os.ReadFile(pcap); err != nil || len(b) == 0 {
		t.Errorf("%s: %d bytes, %v", pcap, len(b), err)
	}
	b, err := os.ReadFile(log)
	if err != nil || strings.TrimSpace(string(b)) != "-n -- tcpdump -i lm-ua-1 --immediate-mode -s 0 -U -w -" {
		t.Errorf("sudo ran %q, %v", b, err)
	}
	if strings.Contains(string(b), "kill") {
		t.Errorf("a kill went through sudo: %q", b)
	}
}

// bridgeStats answers ip -s -j link show lab-media with tx_dropped 12,
// then 15.
func bridgeStats(t *testing.T) func(context.Context, ...string) ([]byte, error) {
	n := 12
	return func(_ context.Context, argv ...string) ([]byte, error) {
		if got := strings.Join(argv, " "); got != "ip -s -j link show lab-media" {
			return nil, fmt.Errorf("host ran %q", got)
		}
		out := fmt.Sprintf(`[{"ifname":"lab-media","stats64":{"tx":{"dropped":%d}}}]`, n)
		n += 3
		return []byte(out), nil
	}
}

func TestCaptureLinkStatsReadFails(t *testing.T) {
	fakeSudo(t, "", 0)
	dir := captureDir(t)
	fail := func(context.Context, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }
	cs, err := StartCaptures(t.Context(), HostTcpdump(t.TempDir()), fail, lab.G0b(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, f := range g0a.LinkStatsFiles {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if want := `{"error":"ip -s -j link show lab-media: exit status 1"}`; string(b) != want {
			t.Errorf("%s = %q, %v; want %s", f, b, err, want)
		}
	}
}

// captureDir is a run directory with the capture directory Prepare makes.
func captureDir(t *testing.T) string {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHostTcpdumpExitCode(t *testing.T) {
	fakeSudo(t, "", 3)
	dir := captureDir(t)
	cs, err := StartCaptures(t.Context(), HostTcpdump(t.TempDir()), bridgeStats(t), lab.G0b(), dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.Stop(t.Context())
	if err == nil || len(res) != 6 {
		t.Errorf("Stop = %+v, %v; want six results and the exit codes as an error", res, err)
	}
	for _, f := range []string{"tcpdump.exit", "tap-lm-cp.exit", "tap-lm-ua-2.exit"} {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f)); string(b) != "3\n" {
			t.Errorf("%s = %q, %v; want 3 and a newline", f, b, err)
		}
	}
	for _, f := range []string{"bridge.pcap", "tcpdump.stderr", "tap-lm-worker-a.pcap", "tap-lm-worker-a.stderr"} {
		if fi, err := os.Stat(filepath.Join(dir, "capture", f)); err != nil || fi.Size() == 0 {
			t.Errorf("%s: %v", f, err)
		}
	}
	// Each capture's times and command line, for run.json.
	for _, iface := range CaptureIfaces(lab.G0b()) {
		var cr g0a.CaptureRecord
		_, _, _, record := captureFiles(dir, iface)
		b, err := os.ReadFile(record)
		if err == nil {
			err = json.Unmarshal(b, &cr)
		}
		if err != nil || cr.Start.IsZero() || cr.SignalAt.Before(cr.Start) || cr.End.Before(cr.SignalAt) || cr.Stop.ExitCode != 3 ||
			!slices.Contains(cr.Argv, "--immediate-mode") || !slices.Contains(cr.Argv, iface) {
			t.Errorf("%s: %+v, %v", record, cr, err)
		}
	}
}

func TestCaptureSixthFails(t *testing.T) {
	_, pids := fakeSudo(t, "lm-ua-2", 0)
	dir := captureDir(t)
	if _, err := StartCaptures(t.Context(), HostTcpdump(t.TempDir()), bridgeStats(t), lab.G0b(), dir); err == nil || !strings.Contains(err.Error(), "lm-ua-2") {
		t.Fatalf("StartCaptures = %v, want the failure on lm-ua-2", err)
	}
	for _, f := range []string{"tcpdump.exit", "tap-lm-cp.exit", "tap-lm-worker-a.exit", "tap-lm-worker-b.exit", "tap-lm-ua-1.exit"} {
		if b, err := os.ReadFile(filepath.Join(dir, "capture", f)); string(b) != "0\n" {
			t.Errorf("%s = %q, %v", f, b, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "capture", "tap-lm-ua-2.stderr")); !strings.Contains(string(b), "No such device") {
		t.Errorf("the failed capture's stderr = %q, %v", b, err)
	}
	// Stopped by SIGINT, which sudo passes on, not by a kill it would not.
	if b, err := os.ReadFile(pids + ".int"); err != nil || len(strings.Fields(string(b))) != 5 {
		t.Errorf("captures that got SIGINT: %q, %v; want the five started", b, err)
	}
	b, err := os.ReadFile(pids)
	if err != nil || len(strings.Fields(string(b))) != 6 {
		t.Fatalf("pids %q, %v", b, err)
	}
	for _, p := range strings.Fields(string(b)) {
		pid, _ := strconv.Atoi(p)
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("capture process %d left: %v", pid, err)
		}
	}
}
