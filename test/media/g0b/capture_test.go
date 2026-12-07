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
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	fakeSudo(t) // a command that starts never reaches the real sudo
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
// counts and exit. It logs its argv to the returned file.
func fakeSudo(t *testing.T) string {
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + log + `"
trap 'echo "3 packets captured" >&2; echo "0 packets dropped by kernel" >&2; exit 0' INT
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
	return log
}

func TestHostCaptureFirstLineIsListening(t *testing.T) {
	log := fakeSudo(t)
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
