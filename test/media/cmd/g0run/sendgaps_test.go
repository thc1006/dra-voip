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
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
)

// run2 runs g0run with args and returns its exit code, stdout and stderr.
func run2(args ...string) (code int, stdout, stderr string) {
	var o, e strings.Builder
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

// rtpCapture is a pcap of RTP from 10.77.10.21 to relay-1 at each of ms,
// milliseconds after the epoch, and one to its NG port at 9 s.
func rtpCapture(t *testing.T, ms ...int) []byte {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	frame := func(at time.Time, port layers.UDPPort) {
		buf := gopacket.NewSerializeBuffer()
		err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true},
			&layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 21}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 11}, EthernetType: layers.EthernetTypeIPv4},
			&layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: net.IPv4(10, 77, 10, 21), DstIP: net.IPv4(10, 77, 10, 11)},
			&layers.UDP{SrcPort: 4000, DstPort: port}, gopacket.Payload([]byte{0x80, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1}))
		if err == nil {
			n := len(buf.Bytes())
			err = w.WritePacket(gopacket.CaptureInfo{Timestamp: at, Length: n, CaptureLength: n}, buf.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range ms {
		frame(time.UnixMilli(int64(m)), 20000)
	}
	frame(time.Unix(9, 0), 25001)
	return b.Bytes()
}

func TestSendGaps(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "capture/bridge.pcap"), rtpCapture(t, 0, 20, 5020), 0o644); err != nil {
		t.Fatal(err)
	}
	const want = `{"relay":"relay-1","gaps":[` +
		`{"src":"10.77.10.21","kind":"all","packets":3,"from":"1970-01-01T00:00:00.02Z","to":"1970-01-01T00:00:05.02Z","first":"1970-01-01T00:00:00Z","last":"1970-01-01T00:00:05.02Z","longestMs":5000},` +
		`{"src":"10.77.10.21","kind":"rtp","packets":3,"from":"1970-01-01T00:00:00.02Z","to":"1970-01-01T00:00:05.02Z","first":"1970-01-01T00:00:00Z","last":"1970-01-01T00:00:05.02Z","longestMs":5000}]}` + "\n"
	if code, stdout, stderr := run2("send-gaps", "-dir", dir); code != 0 || stdout != want || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, want)
	}
	if code, stdout, stderr := run2("send-gaps", "-dir", t.TempDir()); code != 1 || stdout != "" || !strings.HasPrefix(stderr, "g0run send-gaps: ") {
		t.Errorf("no capture: exit %d, stdout %q, stderr %q; want 1 and the error", code, stdout, stderr)
	}
	for _, args := range [][]string{{"send-gaps"}, {"send-gaps", "-dir", dir, "extra"}} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage: g0run send-gaps -dir DIR") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
}
