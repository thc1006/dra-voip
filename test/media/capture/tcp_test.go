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
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
)

// tcp4 builds an IPv4 packet with the TCP segment tcp and payload.
func tcp4(t *testing.T, tcp *layers.TCP, payload []byte) []byte {
	t.Helper()
	ip := &layers.IPv4{
		Version: 4, IHL: 5, TTL: 64, Protocol: layers.IPProtocolTCP, Flags: layers.IPv4DontFragment,
		SrcIP: []byte{127, 0, 0, 1}, DstIP: []byte{127, 0, 0, 1},
	}
	if err := tcp.SetNetworkLayerForChecksum(ip); err != nil {
		t.Fatal(err)
	}
	buf := gopacket.NewSerializeBuffer()
	opts := gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}
	if err := gopacket.SerializeLayers(buf, opts, ip, tcp, gopacket.Payload(payload)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReadTCP(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	want := []TCP{
		{At: base, Src: netip.MustParseAddrPort("127.0.0.1:40000"), Dst: netip.MustParseAddrPort("127.0.0.1:2223"), Seq: 7, SYN: true},
		{At: base.Add(time.Millisecond), Src: netip.MustParseAddrPort("127.0.0.1:40000"), Dst: netip.MustParseAddrPort("127.0.0.1:2223"),
			Seq: 8, Ack: 101, ACK: true, Payload: []byte("e1-1 d7:command4:pinge")},
		{At: base.Add(2 * time.Millisecond), Src: netip.MustParseAddrPort("127.0.0.1:2223"), Dst: netip.MustParseAddrPort("127.0.0.1:40000"),
			Seq: 101, RST: true},
	}
	for _, lt := range []layers.LinkType{layers.LinkTypeEthernet, layers.LinkTypeLinuxSLL, layers.LinkTypeLinuxSLL2} {
		t.Run(lt.String(), func(t *testing.T) {
			var pkts []pkt
			add := func(at time.Time, et uint16, l3 []byte) {
				d := frame(lt, et, l3)
				pkts = append(pkts, pkt{gopacket.CaptureInfo{Timestamp: at, CaptureLength: len(d), Length: len(d)}, d})
			}
			for i, s := range want {
				tcp := &layers.TCP{SrcPort: layers.TCPPort(s.Src.Port()), DstPort: layers.TCPPort(s.Dst.Port()),
					Seq: s.Seq, Ack: s.Ack, SYN: s.SYN, ACK: s.ACK, RST: s.RST, Window: 65535}
				add(s.At, etherIPv4, tcp4(t, tcp, s.Payload))
				// Frames that are not TCP are skipped.
				if i == 0 {
					add(s.At, etherIPv4, udp4(t, 5060, 5060, []byte("INVITE")))
					add(s.At, etherARP, make([]byte, 28))
				}
			}
			path := writePcap(t, lt, 262144, pkts)
			got, incomplete, err := ReadTCP(path)
			if err != nil || incomplete {
				t.Fatalf("ReadTCP = %v, %v", incomplete, err)
			}
			if !slices.EqualFunc(got, want, func(a, b TCP) bool {
				return a.At.Equal(b.At) && a.Src == b.Src && a.Dst == b.Dst && a.Seq == b.Seq && a.Ack == b.Ack &&
					a.SYN == b.SYN && a.ACK == b.ACK && a.FIN == b.FIN && a.RST == b.RST && bytes.Equal(a.Payload, b.Payload)
			}) {
				t.Errorf("segments\n%+v\nwant\n%+v", got, want)
			}

			// A file cut inside the last record returns the segments before it.
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got, incomplete, err = ReadTCP(save(t, "cut.pcap", b[:len(b)-3]))
			if err != nil || !incomplete || len(got) != 2 {
				t.Errorf("cut file: %d segments, incomplete %v, %v; want 2, true", len(got), incomplete, err)
			}
		})
	}
}

// A segment that the snaplen cut is an error, beside those before and
// after it, also in a file that ends inside a record.
func TestReadTCPSnaplen(t *testing.T) {
	d := frame(layers.LinkTypeEthernet, etherIPv4, tcp4(t, &layers.TCP{SrcPort: 40000, DstPort: 2223, ACK: true}, []byte("e1-1 d7:command4:pinge")))
	whole := gopacket.CaptureInfo{Timestamp: time.Unix(1764806400, 0), CaptureLength: len(d), Length: len(d)}
	cut := whole
	cut.CaptureLength -= 4
	path := writePcap(t, layers.LinkTypeEthernet, uint32(len(d)), []pkt{{whole, d}, {cut, d[:len(d)-4]}, {whole, d}})
	for _, ends := range []bool{false, true} { // inside the last record
		want := 2
		if ends {
			fi, err := os.Stat(path)
			if err == nil {
				err = os.Truncate(path, fi.Size()-3)
			}
			if err != nil {
				t.Fatal(err)
			}
			want = 1
		}
		segs, incomplete, err := ReadTCP(path)
		if err == nil || !strings.Contains(err.Error(), "cut by the snaplen") || incomplete != ends || len(segs) != want {
			t.Errorf("ReadTCP = %d segments, incomplete %v, %v; want %d, %v and cut by the snaplen", len(segs), incomplete, err, want, ends)
		}
	}
}

// A capture that starts on an established connection, as one of the
// gate's long-lived NG connection does, reads without its SYN.
func TestReadTCPMidStream(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	gate, rtp := netip.MustParseAddrPort("127.0.0.1:40000"), netip.MustParseAddrPort("127.0.0.1:2223")
	want := []TCP{
		// The first segment starts inside a message whose start the capture missed.
		{At: base, Src: gate, Dst: rtp, Seq: 3000000017, Ack: 91000, ACK: true, Payload: []byte("4:pinge")},
		{At: base.Add(time.Millisecond), Src: rtp, Dst: gate, Seq: 91000, Ack: 3000000024, ACK: true, Payload: []byte("e1-9 d6:result4:ponge")},
		{At: base.Add(2 * time.Millisecond), Src: gate, Dst: rtp, Seq: 3000000024, Ack: 91021, ACK: true},
	}
	var pkts []pkt
	for _, s := range want {
		tcp := &layers.TCP{SrcPort: layers.TCPPort(s.Src.Port()), DstPort: layers.TCPPort(s.Dst.Port()), Seq: s.Seq, Ack: s.Ack, ACK: true, Window: 65535}
		d := frame(layers.LinkTypeEthernet, etherIPv4, tcp4(t, tcp, s.Payload))
		pkts = append(pkts, pkt{gopacket.CaptureInfo{Timestamp: s.At, CaptureLength: len(d), Length: len(d)}, d})
	}
	got, incomplete, err := ReadTCP(writePcap(t, layers.LinkTypeEthernet, 262144, pkts))
	if err != nil || incomplete || len(got) != len(want) {
		t.Fatalf("ReadTCP = %d segments, %v, %v; want %d", len(got), incomplete, err, len(want))
	}
	for i, s := range got {
		if s.Src != want[i].Src || s.Seq != want[i].Seq || s.Ack != want[i].Ack || s.SYN || !s.ACK || !bytes.Equal(s.Payload, want[i].Payload) {
			t.Errorf("segment %d = %+v, want %+v", i, s, want[i])
		}
	}
}

// ReadTCP returns segments as captured: a retransmission twice, a late
// segment where it came, and each flag as set.
func TestReadTCPAsCaptured(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	var pkts []pkt
	for i, s := range []struct {
		seq     uint32
		fin     bool
		payload string
	}{{100, false, "ab"}, {104, false, "ef"}, {102, false, "cd"}, {102, false, "cd"}, {106, true, ""}} {
		d := frame(layers.LinkTypeEthernet, etherIPv4, tcp4(t, &layers.TCP{SrcPort: 40000, DstPort: 2223, Seq: s.seq, ACK: true, FIN: s.fin}, []byte(s.payload)))
		pkts = append(pkts, pkt{gopacket.CaptureInfo{Timestamp: base.Add(time.Duration(i) * time.Millisecond), CaptureLength: len(d), Length: len(d)}, d})
	}
	got, _, err := ReadTCP(writePcap(t, layers.LinkTypeEthernet, 262144, pkts))
	if err != nil || len(got) != 5 {
		t.Fatalf("ReadTCP = %d segments, %v; want 5", len(got), err)
	}
	var seqs []uint32
	for _, s := range got {
		seqs = append(seqs, s.Seq)
	}
	if !slices.Equal(seqs, []uint32{100, 104, 102, 102, 106}) || !got[4].FIN || got[3].FIN {
		t.Errorf("sequence numbers %v, FIN %v %v; want them as captured", seqs, got[3].FIN, got[4].FIN)
	}
}

func TestReadTCPRefuses(t *testing.T) {
	seg := tcp4(t, &layers.TCP{SrcPort: 40000, DstPort: 2223, ACK: true}, []byte("ping"))
	// A TCP data offset of 4 words is shorter than the header.
	bad := slices.Clone(seg)
	bad[20+12] = 4 << 4
	for _, tc := range []struct {
		name string
		lt   layers.LinkType
		d    []byte
		want string
	}{
		{"unsupported link type", layers.LinkTypeNull, append([]byte{2, 0, 0, 0}, seg...), "unsupported link type"},
		{"data offset under 5", layers.LinkTypeEthernet, frame(layers.LinkTypeEthernet, etherIPv4, bad), "segment at"},
	} {
		ci := gopacket.CaptureInfo{Timestamp: time.Unix(1764806400, 0), CaptureLength: len(tc.d), Length: len(tc.d)}
		if _, _, err := ReadTCP(writePcap(t, tc.lt, 262144, []pkt{{ci, tc.d}})); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: ReadTCP = %v, want %q", tc.name, err, tc.want)
		}
	}
}
