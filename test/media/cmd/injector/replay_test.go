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
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/srtp"
)

func TestCaptured(t *testing.T) {
	ua, relay, other := netip.MustParseAddrPort("10.77.10.21:4000"), netip.MustParseAddrPort("10.77.10.11:20000"), netip.MustParseAddrPort("10.77.10.22:4000")
	rtcp := []byte{0x80, 200, 0, 6, 1, 2, 3, 4, 5, 6, 7, 8}
	c, err := srtp.New(bytes.Repeat([]byte{1}, srtp.KeyLen))
	if err != nil {
		t.Fatal(err)
	}
	// A pcap file of the SRTP from ua to relay, one RTCP packet and one SRTP
	// packet of another flow among them.
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(262144, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	var sent [][]byte
	write := func(src, dst netip.AddrPort, p []byte) {
		eth := append([]byte{2, 0, 0, 0, 0, 2, 2, 0, 0, 0, 0, 1, 0x08, 0x00}, inject.Datagram(src, dst, p)...)
		ci := gopacket.CaptureInfo{Timestamp: time.Unix(1765700000, 0), CaptureLength: len(eth), Length: len(eth)}
		if err := w.WritePacket(ci, eth); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		p := inject.Packet(false, uint16(i), uint32(i*160), 7, []byte{byte(i)})
		prot, err := c.Protect(p, 0)
		if err != nil {
			t.Fatal(err)
		}
		write(ua, relay, prot)
		sent = append(sent, p)
		if i == 1 {
			write(ua, relay, rtcp)
			write(other, relay, prot)
		}
	}
	path := filepath.Join(t.TempDir(), "bridge.pcap")
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	udps, _, err := capture.ReadUDP(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := captured(udps, ua, relay, 1, 3)
	if err != nil || len(got) != 3 {
		t.Fatalf("captured = %d packets, %v; want 3", len(got), err)
	}
	for i, p := range got {
		if rtp, err := c.Unprotect(p, 0); err != nil || !bytes.Equal(rtp, sent[1+i]) {
			t.Errorf("packet %d decrypts to %x, %v; want %x", i, rtp, err, sent[1+i])
		}
	}
	if got, err := captured(udps, ua, relay, 3, 3); err == nil {
		t.Errorf("captured past the end = %d packets, want an error", len(got))
	}
}

func TestReplayUsage(t *testing.T) {
	ok := []string{"replay", "-pcap", "x.pcap", "-from", "10.77.10.21:4000", "-to", "10.77.10.11:20000", "-first", "0", "-count", "1"}
	for _, bad := range [][]string{
		{"-pcap", ""}, {"-from", "x"}, {"-to", "[fd00::1]:1"}, {"-first", "-1"}, {"-count", "0"}, {"extra"},
	} {
		args := append(append([]string{}, ok...), bad...)
		if code := run(t.Context(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("injector %q: exit status %d, want 2", args, code)
		}
	}
	// A capture file that is not there fails before any send.
	if code := run(t.Context(), ok, &strings.Builder{}, &strings.Builder{}); code != 1 {
		t.Errorf("injector %q: exit status %d, want 1", ok, code)
	}
}
