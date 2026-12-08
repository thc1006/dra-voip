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

package judge_test

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// rr is the start of an RTCP receiver report: its second byte is 201.
var rr = []byte{0x81, 201, 0, 7, 0, 0, 0, 7}

func datagram(ms int, src, dst string, payload []byte) capture.UDP {
	return capture.UDP{At: msAt(ms), Src: ap(src), Dst: ap(dst), Payload: payload}
}

// rtcpOf returns the source and destination of each datagram taken as
// RTCP of the call with legs l.
func rtcpOf(l judge.Legs, udps []capture.UDP) []string {
	var out []string
	for _, u := range judge.RTCPDatagrams(l, udps) {
		out = append(out, u.Src.String()+" "+u.Dst.String())
	}
	return out
}

// TestRTCPAttribution takes RTCP to or from a negotiated RTCP endpoint,
// and RTCP-looking datagrams between two of the call's parties at other
// ports: ua-b's port 4001 though its a=rtcp says 4003, and ua-a's RTCP
// muxed on its RTP port.
func TestRTCPAttribution(t *testing.T) {
	legs := callLegs
	legs.Callee.RTCP = ap("10.77.10.22:4003")
	udps := []capture.UDP{
		datagram(1000, "10.77.10.21:4001", "10.77.10.11:20145", rr),
		datagram(1001, "10.77.10.11:20171", "10.77.10.22:4001", rr),
		datagram(1002, "10.77.10.21:4000", "10.77.10.11:20144", rr),
		datagram(1003, "10.77.10.21:4000", "10.77.10.11:20144", []byte{0x80, 0}),
		datagram(1004, "10.77.10.21:5060", "10.77.10.10:5060", []byte("INVITE")),
	}
	want := []string{"10.77.10.21:4001 10.77.10.11:20145", "10.77.10.11:20171 10.77.10.22:4001", "10.77.10.21:4000 10.77.10.11:20144"}
	if got := rtcpOf(legs, udps); !slices.Equal(got, want) {
		t.Errorf("rtcp %q, want %q", got, want)
	}
}

// TestRTCPOtherCall leaves out a second call's RTCP on the same relay,
// but takes ua-a's RTCP sent to that call's relay port, and that port's
// RTCP sent to ua-a.
func TestRTCPOtherCall(t *testing.T) {
	udps := []capture.UDP{
		datagram(1000, "10.77.10.23:4001", "10.77.10.11:20201", rr),
		datagram(1001, "10.77.10.11:20231", "10.77.10.24:4001", rr),
		datagram(1002, "10.77.10.21:4001", "10.77.10.11:20201", rr),
		datagram(1003, "10.77.10.11:20231", "10.77.10.21:4001", rr),
	}
	want := []string{"10.77.10.21:4001 10.77.10.11:20201", "10.77.10.11:20231 10.77.10.21:4001"}
	if got := rtcpOf(callLegs, udps); !slices.Equal(got, want) {
		t.Errorf("rtcp %q, want %q", got, want)
	}
}

// TestRTCPIgnoresDNS leaves out a query to the gateway whose transaction
// ID's low byte is 0xC8: only one end of it is a party of the call.
func TestRTCPIgnoresDNS(t *testing.T) {
	dns := datagram(1000, "10.77.10.21:41000", "10.77.10.1:53", []byte{0x12, 0xc8, 1, 0})
	if got := rtcpOf(callLegs, []capture.UDP{dns}); got != nil {
		t.Errorf("rtcp %q, want none", got)
	}
}

// TestRTCPIgnoresICMPQuote reads a capture holding the relay's ICMP port
// unreachable, which quotes ua-a's RTCP header, next to the RTCP itself:
// only the datagram is RTCP.
func TestRTCPIgnoresICMPQuote(t *testing.T) {
	ip := func(src, dst string, proto layers.IPProtocol) *layers.IPv4 {
		return &layers.IPv4{Version: 4, IHL: 5, TTL: 64, Protocol: proto, SrcIP: net.ParseIP(src), DstIP: net.ParseIP(dst)}
	}
	eth := &layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 1}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 2}, EthernetType: layers.EthernetTypeIPv4}
	opts := gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}
	inner := ip("10.77.10.21", "10.77.10.11", layers.IPProtocolUDP)
	u := &layers.UDP{SrcPort: 4001, DstPort: 20145}
	if err := u.SetNetworkLayerForChecksum(inner); err != nil {
		t.Fatal(err)
	}
	rtcpFrame := gopacket.NewSerializeBuffer()
	if err := gopacket.SerializeLayers(rtcpFrame, opts, eth, inner, u, gopacket.Payload(rr)); err != nil {
		t.Fatal(err)
	}
	quoted := rtcpFrame.Bytes()[14 : 14+20+8+8]
	icmpFrame := gopacket.NewSerializeBuffer()
	if err := gopacket.SerializeLayers(icmpFrame, opts, eth, ip("10.77.10.11", "10.77.10.21", layers.IPProtocolICMPv4),
		&layers.ICMPv4{TypeCode: layers.CreateICMPv4TypeCode(3, 3)}, gopacket.Payload(quoted)); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(262144, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for i, f := range [][]byte{rtcpFrame.Bytes(), icmpFrame.Bytes()} {
		if err := w.WritePacket(gopacket.CaptureInfo{Timestamp: msAt(1000 + i), CaptureLength: len(f), Length: len(f)}, f); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "bridge.pcap")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	udps, _, err := capture.ReadUDP(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.77.10.21:4001 10.77.10.11:20145"}
	if got := rtcpOf(callLegs, udps); !slices.Equal(got, want) {
		t.Errorf("rtcp %q, want %q", got, want)
	}
}

// TestRTCPPayloadTypeRange takes a datagram between two parties as RTCP
// only when its second byte is 192 to 223: RTP's marker bit on PCMU
// makes it 128.
func TestRTCPPayloadTypeRange(t *testing.T) {
	var udps []capture.UDP
	for i, b := range []byte{128, 191, 192, 223, 224} {
		udps = append(udps, datagram(1000+i, "10.77.10.21:4000", "10.77.10.11:20144", []byte{0x80, b, 0, 1}))
	}
	var got []byte
	for _, u := range judge.RTCPDatagrams(callLegs, udps) {
		got = append(got, u.Payload[1])
	}
	if want := []byte{192, 223}; !slices.Equal(got, want) {
		t.Errorf("second bytes taken %v, want %v", got, want)
	}
}
