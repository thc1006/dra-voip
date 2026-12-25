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

// Package pcaptest writes captures for tests.
package pcaptest

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// transport is a UDP or TCP layer, whose checksum covers the IPv4 header.
type transport interface {
	gopacket.SerializableLayer
	SetNetworkLayerForChecksum(gopacket.NetworkLayer) error
}

// WriteUDP writes udps to file as a pcap of Ethernet frames, each an IPv4
// UDP datagram stamped with its At.
func WriteUDP(t testing.TB, file string, udps []capture.UDP) {
	t.Helper()
	write(t, file, len(udps), func(i int) (time.Time, *layers.IPv4, transport, []byte) {
		u := udps[i]
		return u.At, &layers.IPv4{Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()},
			&layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}, u.Payload
	})
}

// WriteTCP writes segs to file as WriteUDP does its datagrams.
func WriteTCP(t testing.TB, file string, segs []capture.TCP) {
	t.Helper()
	write(t, file, len(segs), func(i int) (time.Time, *layers.IPv4, transport, []byte) {
		s := segs[i]
		return s.At, &layers.IPv4{Protocol: layers.IPProtocolTCP, SrcIP: s.Src.Addr().AsSlice(), DstIP: s.Dst.Addr().AsSlice()},
			&layers.TCP{SrcPort: layers.TCPPort(s.Src.Port()), DstPort: layers.TCPPort(s.Dst.Port()), Seq: s.Seq, Ack: s.Ack,
				SYN: s.SYN, ACK: s.ACK, FIN: s.FIN, RST: s.RST, Window: 65535}, s.Payload
	})
}

// write writes the n packets that packet returns to file.
func write(t testing.TB, file string, n int, packet func(int) (time.Time, *layers.IPv4, transport, []byte)) {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		at, ip, l4, payload := packet(i)
		ip.Version, ip.TTL = 4, 64
		eth := &layers.Ethernet{SrcMAC: make([]byte, 6), DstMAC: make([]byte, 6), EthernetType: layers.EthernetTypeIPv4}
		if err := l4.SetNetworkLayerForChecksum(ip); err != nil {
			t.Fatal(err)
		}
		buf := gopacket.NewSerializeBuffer()
		opts := gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}
		if err := gopacket.SerializeLayers(buf, opts, eth, ip, l4, gopacket.Payload(payload)); err != nil {
			t.Fatal(err)
		}
		ci := gopacket.CaptureInfo{Timestamp: at, CaptureLength: len(buf.Bytes()), Length: len(buf.Bytes())}
		if err := w.WritePacket(ci, buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// SnapLast returns the little-endian pcap b with its last frame 5 bytes
// short, as a snaplen leaves it.
func SnapLast(b []byte) []byte {
	last := 0
	for at := 24; at < len(b); at += 16 + int(binary.LittleEndian.Uint32(b[at+8:])) {
		last = at
	}
	b = bytes.Clone(b[:len(b)-5])
	binary.LittleEndian.PutUint32(b[last+8:], uint32(len(b)-last-16))
	return b
}
