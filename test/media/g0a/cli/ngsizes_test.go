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

package cli

import (
	"bytes"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

func TestNGSizesUsage(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		reason string
	}{
		{[]string{"ng-sizes"}, "no -dir"},
		{[]string{"ng-sizes", "-dir"}, "flag needs an argument: -dir"},
		{[]string{"ng-sizes", "-dir="}, "no -dir"},
		{[]string{"ng-sizes", "-dir", "run", "extra"}, `unexpected ["extra"]`},
		{[]string{"ng-sizes", "-out", "run"}, "flag provided but not defined: -out"},
	} {
		code, stdout, stderr := run2(tc.args...)
		if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "g0run: "+tc.reason+"\n") ||
			!strings.Contains(stderr, "g0run ng-sizes -dir DIR") {
			t.Errorf("g0run %q: exit %d, stdout %q, stderr %q; want 2, %s and the usage", tc.args, code, stdout, stderr, tc.reason)
		}
	}
	// A mistyped command must not read as if m01 were the only one.
	if code, _, stderr := run2("ng-size", "-dir", "run"); code != 2 || !strings.HasPrefix(stderr, "g0run: no m01, portblock, variant, analyze or ng-sizes\n") {
		t.Errorf("g0run ng-size: exit %d, stderr %q; want 2 and no m01, portblock, variant, analyze or ng-sizes", code, stderr)
	}
}

func TestNGSizesMissingRun(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	code, stdout, stderr := run2("ng-sizes", "-dir", dir)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "g0run ng-sizes: ") {
		t.Errorf("exit %d, stdout %q, stderr %q; want 1 and the error", code, stdout, stderr)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s: %v; want it still missing", dir, err)
	}
}

// pingCapture is a pcap of one NG ping from Kamailio to relay-1 at 123 s
// after the epoch.
func pingCapture(t *testing.T, payload string) []byte {
	t.Helper()
	frame := gopacket.NewSerializeBuffer()
	err := gopacket.SerializeLayers(frame, gopacket.SerializeOptions{FixLengths: true},
		&layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 5}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 11}, EthernetType: layers.EthernetTypeIPv4},
		&layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: net.IPv4(10, 77, 10, 5), DstIP: net.IPv4(10, 77, 10, 11)},
		&layers.UDP{SrcPort: 34567, DstPort: 25001}, gopacket.Payload(payload))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	n := len(frame.Bytes())
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	if err := w.WritePacket(gopacket.CaptureInfo{Timestamp: time.Unix(123, 0), Length: n, CaptureLength: n}, frame.Bytes()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestNGSizes(t *testing.T) {
	// m01 would stop at either of these; ng-sizes needs neither.
	called := fakePodman(t, "")
	t.Setenv(g0a.MinAvailableVar, "60000")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"bridge.pcap": pingCapture(t, "x d7:command4:pinge"),
		"tcpdump.stderr": []byte("pid 42\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 65535 bytes\n" +
			"1 packet captured\n1 packet received by filter\n0 packets dropped by kernel\n"),
		"tcpdump.exit": []byte("0\n"),
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, "capture", name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	const want = `{"ngRequests":[{"at":"1970-01-01T00:02:03Z","relay":"relay-1","command":"ping","bytes":19}],"ngCommands":1,"maxBytes":19}` + "\n"
	if code, stdout, stderr := run2("ng-sizes", "-dir", dir); code != 0 || stdout != want || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, want)
	}
	var stderr strings.Builder
	if code := Run([]string{"ng-sizes", "-dir", dir}, brokenWriter{}, &stderr); code != 1 || !strings.Contains(stderr.String(), "broken pipe") {
		t.Errorf("exit %d, stderr %q; want 1 and the write error", code, stderr.String())
	}

	if _, err := os.Stat(called); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("podman was called: %v", err)
	}
	for d, n := range map[string]int{dir: 1, filepath.Join(dir, "capture"): len(files)} {
		if entries, err := os.ReadDir(d); err != nil || len(entries) != n {
			t.Errorf("%s holds %v (%v); want only the inputs", d, entries, err)
		}
	}
	for name, want := range files {
		if got, err := os.ReadFile(filepath.Join(dir, "capture", name)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s changed: %v", name, err)
		}
	}
}
