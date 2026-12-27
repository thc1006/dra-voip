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

package capture

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
)

const (
	etherIPv4 = 0x0800
	etherARP  = 0x0806
)

// ipv4 builds an IPv4 packet carrying proto and payload.
func ipv4(t *testing.T, proto layers.IPProtocol, flags layers.IPv4Flag, payload []byte) []byte {
	t.Helper()
	ip := &layers.IPv4{
		Version: 4, IHL: 5, TTL: 64, Protocol: proto, Flags: flags,
		SrcIP: []byte{10, 77, 10, 11}, DstIP: []byte{10, 77, 10, 21},
	}
	buf := gopacket.NewSerializeBuffer()
	opts := gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}
	if err := gopacket.SerializeLayers(buf, opts, ip, gopacket.Payload(payload)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func udp4(t *testing.T, sport, dport uint16, payload []byte) []byte {
	t.Helper()
	u := &layers.UDP{SrcPort: layers.UDPPort(sport), DstPort: layers.UDPPort(dport)}
	ip := &layers.IPv4{
		Version: 4, IHL: 5, TTL: 64, Protocol: layers.IPProtocolUDP,
		SrcIP: []byte{10, 77, 10, 11}, DstIP: []byte{10, 77, 10, 21},
	}
	if err := u.SetNetworkLayerForChecksum(ip); err != nil {
		t.Fatal(err)
	}
	buf := gopacket.NewSerializeBuffer()
	opts := gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}
	if err := gopacket.SerializeLayers(buf, opts, ip, u, gopacket.Payload(payload)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// frame prepends the link header for lt. SLL and SLL2 have no SerializeTo.
func frame(lt layers.LinkType, ethertype uint16, l3 []byte) []byte {
	var h []byte
	switch lt {
	case layers.LinkTypeEthernet:
		h = make([]byte, 14)
		copy(h[0:6], []byte{2, 0, 0, 0, 0, 2})
		copy(h[6:12], []byte{2, 0, 0, 0, 0, 1})
		binary.BigEndian.PutUint16(h[12:], ethertype)
	case layers.LinkTypeLinuxSLL:
		h = make([]byte, 16)
		binary.BigEndian.PutUint16(h[2:], 1) // ARPHRD_ETHER
		binary.BigEndian.PutUint16(h[4:], 6)
		copy(h[6:12], []byte{2, 0, 0, 0, 0, 1})
		binary.BigEndian.PutUint16(h[14:], ethertype)
	case layers.LinkTypeLinuxSLL2:
		h = make([]byte, 20)
		binary.BigEndian.PutUint16(h[0:], ethertype)
		binary.BigEndian.PutUint32(h[4:], 3) // interface index
		binary.BigEndian.PutUint16(h[8:], 1) // ARPHRD_ETHER
		h[11] = 6
		copy(h[12:18], []byte{2, 0, 0, 0, 0, 1})
	}
	return append(h, l3...)
}

type pkt struct {
	ci   gopacket.CaptureInfo
	data []byte
}

// packets returns 3 UDP and 1 ARP frames for lt.
func packets(t *testing.T, lt layers.LinkType, base time.Time) []pkt {
	t.Helper()
	var out []pkt
	add := func(i int, et uint16, l3 []byte) {
		d := frame(lt, et, l3)
		out = append(out, pkt{gopacket.CaptureInfo{
			Timestamp: base.Add(time.Duration(i) * 20 * time.Millisecond), CaptureLength: len(d), Length: len(d),
		}, d})
	}
	add(0, etherIPv4, udp4(t, 5060, 5060, []byte("INVITE")))
	add(1, etherARP, make([]byte, 28))
	add(2, etherIPv4, udp4(t, 20000, 20002, []byte{0x80, 0, 0, 1}))
	add(3, etherIPv4, udp4(t, 20002, 20000, []byte{0x80, 0, 0, 2, 9}))
	return out
}

func writePcap(t *testing.T, lt layers.LinkType, snaplen uint32, pkts []pkt) string {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(snaplen, lt); err != nil {
		t.Fatal(err)
	}
	for _, p := range pkts {
		if err := w.WritePacket(p.ci, p.data); err != nil {
			t.Fatal(err)
		}
	}
	return save(t, "cap.pcap", b.Bytes())
}

func writePcapng(t *testing.T, lt layers.LinkType, pkts []pkt) string {
	t.Helper()
	var b bytes.Buffer
	w, err := pcapgo.NewNgWriter(&b, lt)
	if err != nil {
		t.Fatal(err)
	}
	ifcs := 1
	for _, p := range pkts {
		// Interfaces of lt up to the highest index a packet names.
		for ; ifcs <= p.ci.InterfaceIndex; ifcs++ {
			if _, err := w.AddInterface(pcapgo.NgInterface{LinkType: lt}); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.WritePacket(p.ci, p.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return save(t, "cap.pcapng", b.Bytes())
}

func save(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadLinkTypes(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	cases := []struct {
		name           string
		lt             layers.LinkType
		ng             bool
		want           string
		ifIndex, capIf int
	}{
		{"ethernet pcap", layers.LinkTypeEthernet, false, "Ethernet", -1, -1},
		{"sll pcap", layers.LinkTypeLinuxSLL, false, "Linux SLL", -1, -1},
		{"sll2 pcap", layers.LinkTypeLinuxSLL2, false, "Linux SLL2", 3, -1},
		{"sll2 pcapng", layers.LinkTypeLinuxSLL2, true, "Linux SLL2", 3, 0},
		{"ethernet pcapng", layers.LinkTypeEthernet, true, "Ethernet", -1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkts := packets(t, tc.lt, base)
			var path string
			if tc.ng {
				path = writePcapng(t, tc.lt, pkts)
			} else {
				path = writePcap(t, tc.lt, 262144, pkts)
			}
			got, st, err := ReadUDP(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 3 {
				t.Fatalf("got %d UDP packets, want 3", len(got))
			}
			if st.UDP != 3 || st.SkippedNonUDP != 1 || st.Frames != 4 || st.Fragments != 0 {
				t.Errorf("stats = %+v", st)
			}
			if st.LinkType != tc.want {
				t.Errorf("LinkType = %q, want %q", st.LinkType, tc.want)
			}
			u := got[1]
			if u.Src != netip.MustParseAddrPort("10.77.10.11:20000") || u.Dst != netip.MustParseAddrPort("10.77.10.21:20002") {
				t.Errorf("addrs = %v -> %v", u.Src, u.Dst)
			}
			if !bytes.Equal(u.Payload, []byte{0x80, 0, 0, 1}) {
				t.Errorf("payload = %x", u.Payload)
			}
			for i, u := range got {
				if u.IfIndex != tc.ifIndex || u.CaptureInterface != tc.capIf {
					t.Errorf("packet %d IfIndex, CaptureInterface = %d, %d; want %d, %d", i, u.IfIndex, u.CaptureInterface, tc.ifIndex, tc.capIf)
				}
			}
			if want := base.Add(40 * time.Millisecond); !u.At.Equal(want) {
				t.Errorf("At = %v, want %v", u.At, want)
			}
			if string(got[0].Payload) != "INVITE" || len(got[2].Payload) != 5 {
				t.Errorf("payloads = %q, %x", got[0].Payload, got[2].Payload)
			}
		})
	}
}

func TestEthernetPadding(t *testing.T) {
	// Short frames are padded to 60 bytes on the wire; the payload must not include it.
	d := frame(layers.LinkTypeEthernet, etherIPv4, udp4(t, 1, 2, []byte{7}))
	d = append(d, make([]byte, 60-len(d))...)
	ci := gopacket.CaptureInfo{Timestamp: time.Unix(1, 0), CaptureLength: len(d), Length: len(d)}
	path := writePcap(t, layers.LinkTypeEthernet, 65535, []pkt{{ci, d}})
	got, _, err := ReadUDP(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !bytes.Equal(got[0].Payload, []byte{7}) {
		t.Fatalf("got %+v", got)
	}
}

func TestUnsupportedLinkType(t *testing.T) {
	d := make([]byte, 40)
	ci := gopacket.CaptureInfo{Timestamp: time.Unix(1, 0), CaptureLength: len(d), Length: len(d)}
	for _, ng := range []bool{false, true} {
		var path string
		if ng {
			path = writePcapng(t, layers.LinkTypeIEEE802_11, []pkt{{ci, d}})
		} else {
			path = writePcap(t, layers.LinkTypeIEEE802_11, 65535, []pkt{{ci, d}})
		}
		got, _, err := ReadUDP(path)
		if err == nil {
			t.Errorf("ng=%v: want error, got %d packets", ng, len(got))
		}
	}
}

func TestFragment(t *testing.T) {
	frag := frame(layers.LinkTypeEthernet, etherIPv4, ipv4(t, layers.IPProtocolUDP, layers.IPv4MoreFragments, make([]byte, 16)))
	pkts := packets(t, layers.LinkTypeEthernet, time.Unix(1, 0))
	pkts = append(pkts, pkt{gopacket.CaptureInfo{Timestamp: time.Unix(2, 0), CaptureLength: len(frag), Length: len(frag)}, frag})
	got, st, err := ReadUDP(writePcap(t, layers.LinkTypeEthernet, 65535, pkts))
	if err != nil {
		t.Fatal(err)
	}
	if st.Fragments != 1 || st.FragmentsDropped != 1 {
		t.Errorf("Fragments = %d, FragmentsDropped = %d, want 1 and 1", st.Fragments, st.FragmentsDropped)
	}
	if len(got) != 3 {
		t.Errorf("got %d UDP packets, want 3", len(got))
	}
	for i, u := range got {
		if u.Reassembled {
			t.Errorf("packet %d: Reassembled = true, want false", i)
		}
	}
}

func TestSnaplen(t *testing.T) {
	path := writePcap(t, layers.LinkTypeEthernet, 1234, packets(t, layers.LinkTypeEthernet, time.Unix(1, 0)))
	_, st, err := ReadUDP(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Snaplen != 1234 {
		t.Errorf("Snaplen = %d, want 1234", st.Snaplen)
	}
}

func TestNotACapture(t *testing.T) {
	if _, _, err := ReadUDP(save(t, "x", []byte("not a capture file at all"))); err == nil {
		t.Error("want error")
	}
	if _, _, err := ReadUDP(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("want error for missing file")
	}
}

func ci(d []byte) gopacket.CaptureInfo {
	return gopacket.CaptureInfo{Timestamp: time.Unix(5, 0), CaptureLength: len(d), Length: len(d)}
}

func TestTruncated(t *testing.T) {
	good := packets(t, layers.LinkTypeEthernet, time.Unix(1, 0))
	// Cut by the snaplen: 14 + 20 + 8 + 12 of 100 payload bytes captured.
	full := frame(layers.LinkTypeEthernet, etherIPv4, udp4(t, 20000, 20002, make([]byte, 100)))
	cut := full[:54]
	cutCI := gopacket.CaptureInfo{Timestamp: time.Unix(5, 0), CaptureLength: len(cut), Length: len(full)}
	// Whole frame captured but the UDP length claims more.
	lie := frame(layers.LinkTypeEthernet, etherIPv4, udp4(t, 20000, 20002, make([]byte, 10)))
	binary.BigEndian.PutUint16(lie[14+20+4:], 100)
	pkts := append(good, pkt{cutCI, cut}, pkt{ci(lie), lie})
	got, st, err := ReadUDP(writePcap(t, layers.LinkTypeEthernet, 54, pkts))
	if err != nil {
		t.Fatal(err)
	}
	if st.Truncated != 2 || len(got) != 3 || st.UDP != 3 {
		t.Errorf("Truncated = %d, returned %d, UDP = %d; want 2, 3, 3", st.Truncated, len(got), st.UDP)
	}
}

func TestUDPLengthBelowHeader(t *testing.T) {
	bad := frame(layers.LinkTypeEthernet, etherIPv4, udp4(t, 1, 2, []byte{1, 2, 3, 4}))
	binary.BigEndian.PutUint16(bad[14+20+4:], 4)
	got, st, err := ReadUDP(writePcap(t, layers.LinkTypeEthernet, 65535, []pkt{{ci(bad), bad}}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 || st.SkippedNonUDP != 1 || st.Truncated != 0 {
		t.Errorf("got %d packets, stats %+v", len(got), st)
	}
}

func TestVLANTag(t *testing.T) {
	l3 := udp4(t, 20000, 20002, []byte{9, 9})
	d := frame(layers.LinkTypeEthernet, 0x8100, append([]byte{0, 5, 0x08, 0x00}, l3...))
	got, _, err := ReadUDP(writePcap(t, layers.LinkTypeEthernet, 65535, []pkt{{ci(d), d}}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !bytes.Equal(got[0].Payload, []byte{9, 9}) || got[0].Dst.Port() != 20002 {
		t.Fatalf("got %+v", got)
	}
}

// libpcap puts the VLAN tags back into a Linux cooked v1 frame, after its
// protocol field.
func TestVLANTagSLL(t *testing.T) {
	l3 := udp4(t, 20000, 20002, []byte{9, 9})
	for name, tags := range map[string][]byte{
		"none":           nil,
		"802.1Q":         {0, 5, 0x08, 0x00},
		"802.1ad+802.1Q": {0, 7, 0x81, 0x00, 0, 5, 0x08, 0x00},
	} {
		et := uint16(0x0800)
		if tags != nil {
			et = 0x8100
			if len(tags) > 4 {
				et = 0x88a8
			}
		}
		d := frame(layers.LinkTypeLinuxSLL, et, append(slices.Clone(tags), l3...))
		got, st, err := ReadUDP(writePcap(t, layers.LinkTypeLinuxSLL, 65535, []pkt{{ci(d), d}}))
		if err != nil || len(got) != 1 || !bytes.Equal(got[0].Payload, []byte{9, 9}) {
			t.Errorf("%s: %d datagrams, %+v, %v", name, len(got), st, err)
		}
	}
	// Cooked v2 frames carry no tags, so 0x8100 there is not stripped.
	d := frame(layers.LinkTypeLinuxSLL2, 0x8100, append([]byte{0, 5, 0x08, 0x00}, l3...))
	if got, st, err := ReadUDP(writePcap(t, layers.LinkTypeLinuxSLL2, 65535, []pkt{{ci(d), d}})); err != nil || len(got) != 0 || st.SkippedNonUDP != 1 {
		t.Errorf("cooked v2: %d datagrams, %+v, %v", len(got), st, err)
	}
	// A frame cut inside a tag is truncated, not skipped.
	d = frame(layers.LinkTypeLinuxSLL, 0x8100, []byte{0, 5})
	c := ci(d)
	c.Length += 30
	if _, st, err := ReadUDP(writePcap(t, layers.LinkTypeLinuxSLL, 18, []pkt{{c, d}})); err != nil || st.Truncated != 1 {
		t.Errorf("cut in a tag: %+v, %v", st, err)
	}
}

func TestPcapngUnknownVersion(t *testing.T) {
	pkts := packets(t, layers.LinkTypeEthernet, time.Unix(1, 0))
	first, err := os.ReadFile(writePcapng(t, layers.LinkTypeEthernet, pkts))
	if err != nil {
		t.Fatal(err)
	}
	second := bytes.Clone(first)
	// Section header: type, length, byte-order magic, then major version.
	binary.LittleEndian.PutUint16(second[12:], 9)
	// The packets of a skipped second section would vanish without a word.
	got, _, err := ReadUDP(save(t, "v9.pcapng", append(first, second...)))
	if err == nil {
		t.Fatalf("want error, got %d packets", len(got))
	}
}

// Each section numbers its interfaces from 0, so the packets of two
// sections would join one leg and the fragments of one datagram.
func TestPcapngTwoSections(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	frags := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, base)
	var file []byte
	for _, pkts := range [][]pkt{
		append(packets(t, layers.LinkTypeEthernet, base), frags[:2]...),
		append(packets(t, layers.LinkTypeEthernet, base), frags[2:]...),
	} {
		b, err := os.ReadFile(writePcapng(t, layers.LinkTypeEthernet, pkts))
		if err != nil {
			t.Fatal(err)
		}
		file = append(file, b...)
	}
	got, st, err := ReadUDP(save(t, "two.pcapng", file))
	if err == nil {
		var ifs []int
		for _, u := range got {
			ifs = append(ifs, u.CaptureInterface)
		}
		t.Fatalf("want error, got %d datagrams on interfaces %v, %d reassembled", len(got), ifs, st.Reassembled)
	}
	if !strings.Contains(err.Error(), "more than one pcapng section") {
		t.Errorf("error %q does not name the sections", err)
	}
}

// ngBlock frames a pcapng block of type typ around body.
func ngBlock(typ uint32, body []byte) []byte {
	body = append(slices.Clone(body), make([]byte, -len(body)&3)...)
	b := binary.LittleEndian.AppendUint32(nil, typ)
	b = binary.LittleEndian.AppendUint32(b, uint32(12+len(body)))
	b = append(b, body...)
	return binary.LittleEndian.AppendUint32(b, uint32(12+len(body)))
}

// A Simple Packet Block has no timestamp, and gopacket gives it the zero
// time; a packet at the Unix epoch is not refused.
func TestPcapngSimplePacket(t *testing.T) {
	d := frame(layers.LinkTypeEthernet, etherIPv4, udp4(t, 20000, 20002, []byte{9, 9}))
	file := slices.Concat(
		ngBlock(0x0a0d0d0a, []byte{0x4d, 0x3c, 0x2b, 0x1a, 1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}),
		ngBlock(1, []byte{1, 0, 0, 0, 0, 0, 0, 0}),
		ngBlock(6, slices.Concat(make([]byte, 12), binary.LittleEndian.AppendUint32(nil, uint32(len(d))),
			binary.LittleEndian.AppendUint32(nil, uint32(len(d))), d)))
	if got, _, err := ReadUDP(save(t, "epb.pcapng", file)); err != nil || len(got) != 1 || !got[0].At.Equal(time.Unix(0, 0)) {
		t.Fatalf("epoch: %+v, %v", got, err)
	}
	file = append(file, ngBlock(3, slices.Concat(binary.LittleEndian.AppendUint32(nil, uint32(len(d))), d))...)
	got, _, err := ReadUDP(save(t, "spb.pcapng", file))
	if err == nil || !strings.Contains(err.Error(), "Simple Packet Block") {
		t.Errorf("got %d datagrams, %v; want an error naming the Simple Packet Block", len(got), err)
	}
}

func TestMixedLinkTypesPcapng(t *testing.T) {
	var b bytes.Buffer
	w, err := pcapgo.NewNgWriter(&b, layers.LinkTypeEthernet)
	if err != nil {
		t.Fatal(err)
	}
	intf := pcapgo.DefaultNgInterface
	intf.Name, intf.LinkType = "intf1", layers.LinkTypeLinuxSLL2
	if _, err := w.AddInterface(intf); err != nil {
		t.Fatal(err)
	}
	for i, lt := range []layers.LinkType{layers.LinkTypeEthernet, layers.LinkTypeLinuxSLL2} {
		for _, p := range packets(t, lt, time.Unix(1, 0)) {
			p.ci.InterfaceIndex = i
			if err := w.WritePacket(p.ci, p.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got, st, err := ReadUDP(save(t, "mixed.pcapng", b.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || st.UDP != 6 || st.SkippedNonUDP != 2 || st.LinkType != "Ethernet" {
		t.Fatalf("got %d packets, stats %+v", len(got), st)
	}
	for i, u := range got {
		// The first three are Ethernet, the last three SLL2 with ifindex 3.
		wantIf := -1
		if i >= 3 {
			wantIf = 3
		}
		if u.CaptureInterface != i/3 || u.IfIndex != wantIf {
			t.Errorf("packet %d CaptureInterface, IfIndex = %d, %d; want %d, %d", i, u.CaptureInterface, u.IfIndex, i/3, wantIf)
		}
	}
}

// Frames of a loopback interface are counted by the cooked header.
func TestLoopback(t *testing.T) {
	for lt, at := range map[layers.LinkType]int{layers.LinkTypeEthernet: 8, layers.LinkTypeLinuxSLL: 2, layers.LinkTypeLinuxSLL2: 8} {
		pkts := packets(t, lt, time.Unix(1, 0))
		binary.BigEndian.PutUint16(pkts[1].data[at:], 772) // ARPHRD_LOOPBACK
		want := []int{1}
		if lt == layers.LinkTypeEthernet {
			want = nil
		}
		if _, st, err := ReadUDP(writePcap(t, lt, 65535, pkts)); err != nil || !slices.Equal(st.Loopback, want) {
			t.Errorf("%v: loopback frames %d, %v; want %d", lt, st.Loopback, err, want)
		}
	}
}

func TestSLL2IfIndexPcapng(t *testing.T) {
	// A capture on "any" has one pcapng interface; the SLL2 header names the real one.
	pkts := packets(t, layers.LinkTypeLinuxSLL2, time.Unix(1, 0))
	for i, ifindex := range []uint32{7, 0, 9, 2} {
		binary.BigEndian.PutUint32(pkts[i].data[4:], ifindex)
	}
	got, _, err := ReadUDP(writePcapng(t, layers.LinkTypeLinuxSLL2, pkts))
	if err != nil {
		t.Fatal(err)
	}
	var ifs []int
	for _, u := range got {
		if u.CaptureInterface != 0 {
			t.Errorf("CaptureInterface = %d, want 0", u.CaptureInterface)
		}
		ifs = append(ifs, u.IfIndex)
	}
	// Packet 1 is the ARP frame.
	if want := []int{7, 9, 2}; !slices.Equal(ifs, want) {
		t.Errorf("IfIndex = %v, want %v", ifs, want)
	}
}

// call returns the frames of a short call: the four frames of packets, then
// 10 RTP packets.
func call(t *testing.T) []pkt {
	t.Helper()
	base := time.Unix(1764806400, 0).UTC()
	out := packets(t, layers.LinkTypeEthernet, base)
	for i := range 10 {
		d := frame(layers.LinkTypeEthernet, etherIPv4, udp4(t, 20000, 20002, make([]byte, 12+160)))
		out = append(out, pkt{gopacket.CaptureInfo{
			Timestamp: base.Add(time.Second + time.Duration(i)*20*time.Millisecond), CaptureLength: len(d), Length: len(d),
		}, d})
	}
	return out
}

// TestIncompleteTail cuts a capture at every byte after its file header, as a
// killed tcpdump can leave it: the complete records still count.
func TestIncompleteTail(t *testing.T) {
	pkts := call(t)
	for _, ng := range []bool{false, true} {
		var b bytes.Buffer
		// ends[i] is the file length after i records.
		var ends []int
		if ng {
			w, err := pcapgo.NewNgWriter(&b, layers.LinkTypeEthernet)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			ends = append(ends, b.Len())
			for _, p := range pkts {
				if err := w.WritePacket(p.ci, p.data); err != nil {
					t.Fatal(err)
				}
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				ends = append(ends, b.Len())
			}
		} else {
			w := pcapgo.NewWriter(&b)
			if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
				t.Fatal(err)
			}
			ends = append(ends, b.Len())
			for _, p := range pkts {
				if err := w.WritePacket(p.ci, p.data); err != nil {
					t.Fatal(err)
				}
				ends = append(ends, b.Len())
			}
		}
		full := b.Bytes()
		dir := t.TempDir()
		records := 0
		for n := ends[0]; n <= len(full); n++ {
			for records+1 < len(ends) && ends[records+1] <= n {
				records++
			}
			path := filepath.Join(dir, "cut")
			if err := os.WriteFile(path, full[:n], 0o600); err != nil {
				t.Fatal(err)
			}
			got, st, err := ReadUDP(path)
			if err != nil {
				t.Fatalf("ng=%v cut at %d of %d: %v", ng, n, len(full), err)
			}
			// records counts whole records; packet 1 is the ARP frame.
			wantUDP := records
			if records >= 2 {
				wantUDP--
			}
			wantTail := n != ends[records]
			if st.Frames != records || len(got) != wantUDP || st.IncompleteTail != wantTail {
				t.Fatalf("ng=%v cut at %d of %d: %d frames, %d UDP, IncompleteTail %v; want %d, %d, %v",
					ng, n, len(full), st.Frames, len(got), st.IncompleteTail, records, wantUDP, wantTail)
			}
		}
	}
}

func TestPcapRecordLongerThanSnaplen(t *testing.T) {
	// Not a cut tail: a record the reader refuses stays an error.
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	hdr := make([]byte, 16)
	binary.LittleEndian.PutUint32(hdr[8:], 1<<30)
	binary.LittleEndian.PutUint32(hdr[12:], 1<<30)
	if _, _, err := ReadUDP(save(t, "big.pcap", append(b.Bytes(), hdr...))); err == nil {
		t.Error("want error")
	}
}

func TestSnaplenInsideHeaders(t *testing.T) {
	for _, lt := range []layers.LinkType{layers.LinkTypeEthernet, layers.LinkTypeLinuxSLL, layers.LinkTypeLinuxSLL2} {
		t.Run(lt.String(), func(t *testing.T) {
			full := frame(lt, etherIPv4, udp4(t, 20000, 20002, make([]byte, 100)))
			hl := len(full) - (20 + 8 + 100)
			arp := frame(lt, etherARP, make([]byte, 28))
			var pkts []pkt
			add := func(d []byte, orig int) {
				pkts = append(pkts, pkt{gopacket.CaptureInfo{
					Timestamp: time.Unix(5, 0), CaptureLength: len(d), Length: orig,
				}, d})
			}
			add(full[:hl-2], len(full))  // inside the link header
			add(full[:hl+10], len(full)) // inside the IPv4 header
			add(arp[:hl+5], len(arp))    // cut, but readable as not IPv4
			add(full[:hl-2], hl-2)       // whole frame, just too short: malformed, not cut
			add(full[:hl+10], hl+10)     // whole frame with an IPv4 header cut short
			got, st, err := ReadUDP(writePcap(t, lt, 65535, pkts))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 0 || st.Truncated != 2 || st.SkippedNonUDP != 3 {
				t.Errorf("returned %d, Truncated = %d, SkippedNonUDP = %d; want 0, 2, 3", len(got), st.Truncated, st.SkippedNonUDP)
			}
		})
	}
}

func TestSnaplenHeaderBoundaries(t *testing.T) {
	for _, lt := range []layers.LinkType{layers.LinkTypeEthernet, layers.LinkTypeLinuxSLL, layers.LinkTypeLinuxSLL2} {
		t.Run(lt.String(), func(t *testing.T) {
			full := frame(lt, etherIPv4, udp4(t, 20000, 20002, make([]byte, 100)))
			hl := len(full) - (20 + 8 + 100)
			ihl6 := slices.Clone(full)
			ihl6[hl] = 0x46 // IHL 6 needs 24 header bytes
			v6 := slices.Clone(full)
			v6[hl] = 0x65 // IPv4 ethertype, version nibble 6
			for _, tc := range []struct {
				name      string
				data      []byte
				n         int // bytes captured
				truncated int
			}{
				{"link header ends the capture", full, hl, 1},
				{"IHL 6 cut at 22 header bytes", ihl6, hl + 22, 1},
				{"version 6 cut inside 20 bytes", v6, hl + 10, 0},
			} {
				cut := tc.data[:tc.n]
				p := pkt{gopacket.CaptureInfo{Timestamp: time.Unix(5, 0), CaptureLength: len(cut), Length: len(full)}, cut}
				got, st, err := ReadUDP(writePcap(t, lt, 65535, []pkt{p}))
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 0 || st.Truncated != tc.truncated || st.SkippedNonUDP != 1-tc.truncated {
					t.Errorf("%s: returned %d, Truncated = %d, SkippedNonUDP = %d", tc.name, len(got), st.Truncated, st.SkippedNonUDP)
				}
			}
		})
	}
}

// FuzzReadUDP checks that ReadUDP counts each datagram it returns, and each
// reassembled one, in its stats.
func FuzzReadUDP(f *testing.F) {
	path := filepath.Join(f.TempDir(), "cap")
	f.Fuzz(func(t *testing.T, b []byte) {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		got, st, err := ReadUDP(path)
		if err != nil {
			return
		}
		reassembled := 0
		for _, u := range got {
			if u.Reassembled {
				reassembled++
			}
		}
		if st.UDP != len(got) || st.Reassembled != reassembled {
			t.Errorf("%d datagrams, %d reassembled; stats %+v", len(got), reassembled, st)
		}
	})
}
