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
	"bytes"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	mediacapture "github.com/thc1006/dra-voip/test/media/capture"
)

// run2 runs g0run with args and returns its exit code, stdout and stderr.
func run2(args ...string) (code int, stdout, stderr string) {
	var o, e strings.Builder
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

// rtpCapture is a pcap of RTP from 10.77.10.21 to relay-1 at each of at,
// after the epoch, and one to its NG port at 9 s.
func rtpCapture(t *testing.T, at ...time.Duration) []byte {
	t.Helper()
	src, rtp := netip.MustParseAddrPort("10.77.10.21:4000"), []byte{0x80, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1}
	var udps []mediacapture.UDP
	for _, d := range at {
		udps = append(udps, mediacapture.UDP{At: time.Unix(0, 0).Add(d), Src: src, Dst: netip.MustParseAddrPort("10.77.10.11:20000"), Payload: rtp})
	}
	udps = append(udps, mediacapture.UDP{At: time.Unix(9, 0), Src: src, Dst: netip.MustParseAddrPort("10.77.10.11:25001"), Payload: rtp})
	return pcapOf(t, udps)
}

// pcapOf is a pcap of udps in Ethernet frames.
func pcapOf(t *testing.T, udps []mediacapture.UDP) []byte {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		buf := gopacket.NewSerializeBuffer()
		err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true},
			&layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 21}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 11}, EthernetType: layers.EthernetTypeIPv4},
			&layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()},
			&layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}, gopacket.Payload(u.Payload))
		if err == nil {
			n := len(buf.Bytes())
			err = w.WritePacket(gopacket.CaptureInfo{Timestamp: u.At, Length: n, CaptureLength: n}, buf.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

// writeCapture writes pcap and the end of its tcpdump to run directory
// dir, with frames captured and dropped lost in the kernel.
func writeCapture(t *testing.T, dir string, pcap []byte, frames, dropped int) {
	t.Helper()
	stderr := fmt.Sprintf("pid 42\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 65535 bytes\n"+
		"%d packets captured\n%d packets received by filter\n%d packets dropped by kernel\n", frames, frames+dropped, dropped)
	files := map[string][]byte{"bridge.pcap": pcap, "tcpdump.stderr": []byte(stderr), "tcpdump.exit": []byte("0\n")}
	if err := os.MkdirAll(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, "capture", name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSendGaps(t *testing.T) {
	dir := t.TempDir()
	pcap := rtpCapture(t, 0, 20*time.Millisecond, 5020500*time.Microsecond)
	writeCapture(t, dir, pcap, 4, 0)
	const want = `{"relay":"relay-1","gaps":[` +
		`{"src":"10.77.10.21","kind":"all","packets":3,"from":"1970-01-01T00:00:00.02Z","to":"1970-01-01T00:00:05.0205Z","first":"1970-01-01T00:00:00Z","last":"1970-01-01T00:00:05.0205Z","longestMs":5000.5},` +
		`{"src":"10.77.10.21","kind":"rtp","packets":3,"from":"1970-01-01T00:00:00.02Z","to":"1970-01-01T00:00:05.0205Z","first":"1970-01-01T00:00:00Z","last":"1970-01-01T00:00:05.0205Z","longestMs":5000.5}]}` + "\n"
	if code, stdout, stderr := run2("send-gaps", "-dir", dir); code != 0 || stdout != want || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, want)
	}
	if code, stdout, stderr := run2("send-gaps", "-dir", t.TempDir()); code != 1 || stdout != "" || !strings.HasPrefix(stderr, "g0run send-gaps: ") {
		t.Errorf("no capture: exit %d, stdout %q, stderr %q; want 1 and the error", code, stdout, stderr)
	}
	for _, tc := range []struct {
		name, err       string
		pcap            []byte
		frames, dropped int
	}{
		{"cut inside a record", "bridge.pcap ends inside a record", pcap[:len(pcap)-10], 4, 0},
		{"kernel drops", "tcpdump kernel drop count is 3", pcap, 4, 3},
		{"a record lost at the end", "tcpdump captured 5 frames, bridge.pcap holds 4", pcap, 5, 0},
	} {
		bad := t.TempDir()
		writeCapture(t, bad, tc.pcap, tc.frames, tc.dropped)
		if code, stdout, stderr := run2("send-gaps", "-dir", bad); code != 1 || stdout != "" || !strings.Contains(stderr, tc.err) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1 and %q", tc.name, code, stdout, stderr, tc.err)
		}
	}
	// On the lab relay-1 is another host.
	udps := reuseUDPs("10.77.0.")
	writeCapture(t, dir, pcapOf(t, udps), len(udps), 0)
	code, stdout, stderr := run2("send-gaps", "-dir", dir, "-g2", pairG2(t))
	if code != 0 || strings.Count(stdout, `"kind":"rtp","packets":2`) != 1 || !strings.Contains(stdout, `"src":"10.77.0.22"`) {
		t.Errorf("a lab run: exit %d, stdout %q, stderr %q; want ua-b's 2 packets", code, stdout, stderr)
	}
	if code, _, stderr := run2("send-gaps", "-dir", dir, "-g2", dir); code != 1 || !strings.Contains(stderr, "the G2 path") {
		t.Errorf("no chart in -g2: exit %d, stderr %q; want 1 and why", code, stderr)
	}
	for _, args := range [][]string{{"send-gaps"}, {"send-gaps", "-dir", dir, "extra"}} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage: g0run send-gaps -dir DIR") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
}
