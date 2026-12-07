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

package inject

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
)

var (
	relay1 = netip.MustParseAddrPort("10.77.10.11:20004")
	uaB    = netip.MustParseAddrPort("10.77.10.22:4000")
)

// sum16 is the ones' complement sum of b, folded.
func sum16(b []byte) uint32 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s > 0xffff {
		s = s>>16 + s&0xffff
	}
	return s
}

func TestDatagram(t *testing.T) {
	rtp := []byte{0x80, 0, 0, 1, 0, 0, 0, 2, 0, 0, 0, 3, 0xff, 0x7f, 0x55}
	d := Datagram(relay1, uaB, rtp)
	p := gopacket.NewPacket(d, layers.LayerTypeIPv4, gopacket.Default)
	ip, _ := p.Layer(layers.LayerTypeIPv4).(*layers.IPv4)
	udp, _ := p.Layer(layers.LayerTypeUDP).(*layers.UDP)
	if ip == nil || udp == nil {
		t.Fatalf("not IPv4 and UDP: %v", p)
	}
	if ip.SrcIP.String() != "10.77.10.11" || ip.DstIP.String() != "10.77.10.22" || ip.TTL != 64 || ip.Length != uint16(len(d)) || ip.IHL != 5 {
		t.Errorf("IPv4 header %+v", ip)
	}
	if udp.SrcPort != 20004 || udp.DstPort != 4000 || udp.Length != uint16(8+len(rtp)) || string(udp.Payload) != string(rtp) {
		t.Errorf("UDP header %+v", udp)
	}
	if s := sum16(d[:20]); s != 0xffff {
		t.Errorf("IPv4 header sums to %#x, want 0xffff", s)
	}
	// The UDP checksum covers the pseudo-header: addresses, protocol, length.
	pseudo := append(append(d[12:20:20], 0, 17), d[24:26]...)
	if s := sum16(append(pseudo, d[20:]...)); s != 0xffff || udp.Checksum == 0 {
		t.Errorf("UDP sums to %#x with checksum %#x, want 0xffff", s, udp.Checksum)
	}
}
