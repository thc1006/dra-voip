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
	"math/rand/v2"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
)

// fragment splits the IPv4 packet ip, which has a 20-byte header, into
// fragments of at most mtu bytes with IP id id.
func fragment(ip []byte, mtu int, id uint16) [][]byte {
	data := ip[20:]
	step := (mtu - 20) &^ 7
	var out [][]byte
	for off := 0; off < len(data); off += step {
		end := min(off+step, len(data))
		f := append(slices.Clone(ip[:20]), data[off:end]...)
		binary.BigEndian.PutUint16(f[2:], uint16(len(f)))
		binary.BigEndian.PutUint16(f[4:], id)
		fo := uint16(off / 8)
		if end < len(data) {
			fo |= 0x2000 // MF
		}
		binary.BigEndian.PutUint16(f[6:], fo)
		out = append(out, f)
	}
	return out
}

// fragPkts frames the fragments of a UDP datagram carrying payload, 1 ms
// apart from base, padding short Ethernet frames to 60 bytes.
func fragPkts(t *testing.T, lt layers.LinkType, payload []byte, mtu int, base time.Time) []pkt {
	t.Helper()
	var out []pkt
	for i, f := range fragment(udp4(t, 25001, 5060, payload), mtu, 0x1234) {
		d := frame(lt, etherIPv4, f)
		if lt == layers.LinkTypeEthernet && len(d) < 60 {
			d = append(d, make([]byte, 60-len(d))...)
		}
		ci := gopacket.CaptureInfo{Timestamp: base.Add(time.Duration(i) * time.Millisecond), CaptureLength: len(d), Length: len(d)}
		out = append(out, pkt{ci, d})
	}
	return out
}

// bigReply is a 7385-byte payload, about the size of RTPengine's reply to a
// delete in a G0a smoke call. MTU 1500 splits it into 5 fragments.
func bigReply() []byte {
	b := make([]byte, 7385)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

func readFrags(t *testing.T, pkts []pkt) ([]UDP, Stats) {
	t.Helper()
	got, st, err := ReadUDP(writePcap(t, layers.LinkTypeEthernet, 65535, pkts))
	if err != nil {
		t.Fatal(err)
	}
	return got, st
}

func TestReassembleFive(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, base)
	if len(pkts) != 5 {
		t.Fatalf("%d fragments, want 5", len(pkts))
	}
	got, st := readFrags(t, pkts)
	if len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) {
		t.Fatalf("got %d datagrams", len(got))
	}
	if !got[0].At.Equal(base.Add(4 * time.Millisecond)) {
		t.Errorf("At = %v, want the last fragment's time", got[0].At)
	}
	if !got[0].Reassembled {
		t.Error("Reassembled = false, want true")
	}
	if got[0].Src.String() != "10.77.10.11:25001" || got[0].Dst.String() != "10.77.10.21:5060" {
		t.Errorf("%v to %v", got[0].Src, got[0].Dst)
	}
	if st.Fragments != 5 || st.Reassembled != 1 || st.FragmentsDropped != 0 || st.UDP != 1 {
		t.Errorf("stats %+v", st)
	}
}

func TestReassembleOutOfOrder(t *testing.T) {
	base := time.Unix(1764806400, 0).UTC()
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, base)
	r := rand.New(rand.NewPCG(1, 2))
	r.Shuffle(len(pkts), func(i, j int) { pkts[i], pkts[j] = pkts[j], pkts[i] })
	got, st := readFrags(t, pkts)
	if len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) || !got[0].At.Equal(pkts[4].ci.Timestamp) {
		t.Fatalf("got %d datagrams", len(got))
	}
	if st.Fragments != 5 || st.Reassembled != 1 || st.FragmentsDropped != 0 {
		t.Errorf("stats %+v", st)
	}
}

func TestReassembleMissing(t *testing.T) {
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, time.Unix(1, 0))
	got, st := readFrags(t, slices.Delete(pkts, 2, 3))
	if len(got) != 0 || st.Fragments != 4 || st.FragmentsDropped != 4 || st.Reassembled != 0 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
}

func TestReassembleNoLast(t *testing.T) {
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, time.Unix(1, 0))
	got, st := readFrags(t, pkts[:4])
	if len(got) != 0 || st.Fragments != 4 || st.FragmentsDropped != 4 || st.Reassembled != 0 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
}

// piece is the fragment of the IPv4 packet ip holding data bytes [off, end),
// framed for Ethernet and seen at at.
func piece(ip []byte, off, end int, mf bool, at time.Time) pkt {
	f := append(slices.Clone(ip[:20]), ip[20+off:20+end]...)
	binary.BigEndian.PutUint16(f[2:], uint16(len(f)))
	binary.BigEndian.PutUint16(f[4:], 0x1234)
	fo := uint16(off / 8)
	if mf {
		fo |= 0x2000
	}
	binary.BigEndian.PutUint16(f[6:], fo)
	d := frame(layers.LinkTypeEthernet, etherIPv4, f)
	return pkt{gopacket.CaptureInfo{Timestamp: at, CaptureLength: len(d), Length: len(d)}, d}
}

// pieces cuts ip's data into consecutive fragments at the given offsets; the
// one that reaches the end has no MF.
func pieces(ip []byte, at time.Time, cuts ...int) []pkt {
	var out []pkt
	for i := 1; i < len(cuts); i++ {
		out = append(out, piece(ip, cuts[i-1], cuts[i], cuts[i] < len(ip)-20, at))
	}
	return out
}

func TestReassembleConflict(t *testing.T) {
	ip := udp4(t, 25001, 5060, bigReply())
	end, at := len(ip)-20, time.Unix(1, 0)
	for _, differ := range []bool{true, false} {
		// [1472, 2960) overlaps [0, 1480) by 8 bytes; Linux gives up the
		// datagram even when those bytes agree.
		over := piece(ip, 1472, 2960, true, at)
		if differ {
			over.data[14+20] ^= 0xff
		}
		pkts := slices.Insert(pieces(ip, at, 0, 1480, 2960, end), 1, over)
		got, st := readFrags(t, pkts)
		if len(got) != 0 || st.Fragments != 4 || st.FragmentsDropped != 4 {
			t.Errorf("overlap, bytes differ %v: %d datagrams, %+v", differ, len(got), st)
		}
	}

	// A copy inside an earlier fragment is ignored, whatever its bytes.
	inside := piece(ip, 1480, 2000, true, at)
	inside.data[14+20] ^= 0xff
	pkts := pieces(ip, at, 0, 1480, 2960, end)
	pkts = slices.Insert(pkts, 2, inside, pkts[1])
	if got, st := readFrags(t, pkts); len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) || st.FragmentsDropped != 0 {
		t.Errorf("duplicates: %d datagrams, %+v", len(got), st)
	}
}

// Linux cuts a fragment with MF to a multiple of 8 bytes, so [0, 17) then
// [16, 24) do not overlap, and byte 16 of the first is never used.
func TestReassembleUnaligned(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGHIJKLMNOP"))
	at := time.Unix(1, 0)
	first := piece(ip, 0, 17, true, at)
	first.data[14+20+16] ^= 0xff
	for name, order := range map[string][]pkt{
		"in order": {first, piece(ip, 16, 24, false, at)},
		"reversed": {piece(ip, 16, 24, false, at), first},
	} {
		got, st := readFrags(t, order)
		if len(got) != 1 || string(got[0].Payload) != "ABCDEFGHIJKLMNOP" || st.FragmentsDropped != 0 {
			t.Errorf("%s: %d datagrams, %+v", name, len(got), st)
		}
	}

	// Under 8 bytes with MF, a fragment is empty: given up alone, before it
	// can overlap [1480, 2960).
	big := udp4(t, 25001, 5060, bigReply())
	pkts := append([]pkt{piece(big, 1480, 1487, true, at)}, pieces(big, at, 0, 1480, 2960, len(big)-20)...)
	if got, st := readFrags(t, pkts); len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) || st.FragmentsDropped != 1 {
		t.Errorf("short: %d datagrams, %+v", len(got), st)
	}
}

func TestReassembleGiveUp(t *testing.T) {
	ip := udp4(t, 25001, 5060, bigReply())
	end, at := len(ip)-20, time.Unix(1, 0)
	// 20 + 65520 bytes is over the 64 KiB an IPv4 packet can hold.
	big := append(slices.Clone(ip[:20]), make([]byte, 65520)...)
	bigCuts := []int{65520}
	for off := 65520 - 1480; off > 0; off -= 1480 {
		bigCuts = append([]int{off}, bigCuts...)
	}
	for _, tc := range []struct {
		name string
		pkts []pkt
	}{
		{"empty fragment", []pkt{piece(ip, 0, 1480, true, at), piece(ip, 1480, 1480, true, at), piece(ip, 1480, end, false, at)}},
		{"two ends", []pkt{piece(ip, 2960, 4440, false, at), piece(ip, 4440, end, false, at), piece(ip, 0, 1480, true, at), piece(ip, 1480, 2960, true, at)}},
		{"end before data", []pkt{piece(ip, 2960, 4440, true, at), piece(ip, 1480, 2960, false, at), piece(ip, 0, 1480, true, at)}},
		{"past the end", []pkt{piece(ip, 2960, 4440, false, at), piece(ip, 4440, 5920, true, at), piece(ip, 0, 1480, true, at), piece(ip, 1480, 2960, true, at)}},
		// A copy of [1480, 2960) without MF ends the datagram at 2960.
		{"duplicate last", append([]pkt{piece(ip, 0, 1480, true, at), piece(ip, 1480, 2960, true, at), piece(ip, 1480, 2960, false, at)},
			pieces(ip, at, 2960, 4440, 5920, end)...)},
		{"over 64 KiB", pieces(big, at, append([]int{0}, bigCuts...)...)},
	} {
		got, st := readFrags(t, tc.pkts)
		if len(got) != 0 || st.FragmentsDropped != len(tc.pkts) {
			t.Errorf("%s: %d datagrams, %+v", tc.name, len(got), st)
		}
		feed(t, tc.pkts)
	}
}

// A fragment inside earlier ones is a duplicate only if they form one run,
// as Linux keeps them: [0, 8) then [8, 16) do, [8, 16) then [0, 8) do not.
// Past the highest end, only the run that reaches it is checked.
func TestReassembleRuns(t *testing.T) {
	ip32 := udp4(t, 25001, 5060, []byte("ABCDEFGHIJKLMNOPQRSTUVWX"))
	ip24 := udp4(t, 25001, 5060, []byte("ABCDEFGHIJKLMNOP"))
	at := time.Unix(1, 0)
	type frag struct {
		off, end int
		mf       bool
	}
	for _, c := range []struct {
		name         string
		ip           []byte
		frags        []frag
		whole, drops int
	}{
		{"in order", ip32, []frag{{0, 8, true}, {8, 16, true}, {0, 16, true}, {16, 32, false}}, 1, 0},
		{"reversed", ip32, []frag{{8, 16, true}, {0, 8, true}, {0, 16, true}, {16, 32, false}}, 0, 4},
		// [8, 16) fills a gap, so [16, 32) overlaps the run [16, 24).
		{"after a gap", ip32, []frag{{0, 8, true}, {16, 24, true}, {8, 16, true}, {16, 32, false}}, 0, 4},
		// [0, 8) is a run of its own below the end, and [0, 16) overlaps it.
		{"across a run below the end", ip24, []frag{{16, 24, false}, {0, 8, true}, {0, 16, true}}, 0, 3},
		// Each run is looked at, not only the first.
		{"across the second run", ip24, []frag{{0, 8, true}, {16, 24, false}, {8, 24, false}}, 0, 3},
	} {
		var pkts []pkt
		for _, f := range c.frags {
			pkts = append(pkts, piece(c.ip, f.off, f.end, f.mf, at))
		}
		got, st := readFrags(t, pkts)
		if len(got) != c.whole || st.FragmentsDropped != c.drops {
			t.Errorf("%s: %d datagrams, %+v", c.name, len(got), st)
		}
		feed(t, pkts)
	}
}

// Linux drops a datagram whose fragments mix ECN codepoint 0, not ECN
// capable, with another; other mixes are fine, a duplicate does not count.
func TestReassembleECN(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGHIJKLMNOP"))
	at := time.Unix(1, 0)
	tos := func(p pkt, ecn byte) pkt {
		p.data[14+1] = ecn
		return p
	}
	for _, c := range []struct {
		name         string
		ecn          [3]byte // codepoints of [0, 16), a copy of it, and [16, 24)
		whole, drops int
	}{
		{"0 then 2", [3]byte{0, 0, 2}, 0, 3},
		{"0 then 3", [3]byte{0, 0, 3}, 0, 3},
		{"1 then 0", [3]byte{1, 1, 0}, 0, 3},
		{"2 then 3", [3]byte{2, 2, 3}, 1, 0},
		{"1 then 2", [3]byte{1, 1, 2}, 1, 0},
		{"duplicate 2", [3]byte{0, 2, 0}, 1, 0},
	} {
		pkts := []pkt{tos(piece(ip, 0, 16, true, at), c.ecn[0]), tos(piece(ip, 0, 16, true, at), c.ecn[1]),
			tos(piece(ip, 16, 24, false, at), c.ecn[2])}
		got, st := readFrags(t, pkts)
		if len(got) != c.whole || st.FragmentsDropped != c.drops {
			t.Errorf("%s: %d datagrams, %+v", c.name, len(got), st)
		}
		feed(t, pkts)
	}
}

// withIP returns a copy of the Ethernet frame p with IP id id, changed by f
// if not nil.
func withIP(p pkt, id uint16, f func(ip []byte)) pkt {
	d := slices.Clone(p.data)
	binary.BigEndian.PutUint16(d[14+4:], id)
	if f != nil {
		f(d[14:])
	}
	return pkt{p.ci, d}
}

// Linux starts a datagram over when more than 64 fragments from its source
// arrived at its receiving host since its last one. By default each address
// is a host of its own.
func TestReassembleMaxDist(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGH"))
	at := time.Unix(1, 0)
	head, tail := piece(ip, 0, 8, true, at), piece(ip, 8, 16, false, at)
	otherSrc := func(ip []byte) { ip[12] = 192 }
	otherDst := func(ip []byte) { ip[16] = 192 }
	oneHost := [][]netip.Addr{{netip.MustParseAddr("10.77.10.21"), netip.MustParseAddr("192.77.10.21")}}
	for _, c := range []struct {
		name  string
		n     int
		f     func([]byte)
		hosts [][]netip.Addr
		whole int
	}{
		{"64 from the source", 64, nil, nil, 0},
		{"63 from the source", 63, nil, nil, 1},
		{"64 from another source", 64, otherSrc, nil, 1},
		{"64 to another host", 64, otherDst, nil, 1},
		{"64 to another address of the host", 64, otherDst, oneHost, 0},
		{"64 to the host, other hosts declared", 64, nil, [][]netip.Addr{{netip.MustParseAddr("192.77.10.21")}}, 0},
	} {
		pkts := []pkt{head}
		for i := range c.n {
			pkts = append(pkts, withIP(head, uint16(i+1), c.f))
		}
		pkts = append(pkts, tail)
		got, st, err := ReadUDPHosts(writePcap(t, layers.LinkTypeEthernet, 65535, pkts), c.hosts)
		if err != nil || len(got) != c.whole || st.FragmentsDropped != len(pkts)-2*c.whole {
			t.Errorf("%s: %d datagrams, %+v, %v", c.name, len(got), st, err)
		}
		feed(t, pkts)
	}
}

func TestReadUDPHostsInvalid(t *testing.T) {
	path := writePcap(t, layers.LinkTypeEthernet, 65535, nil)
	a, b := netip.MustParseAddr("10.77.10.21"), netip.MustParseAddr("10.77.10.22")
	for _, c := range []struct {
		hosts [][]netip.Addr
		want  string
	}{
		{[][]netip.Addr{{a, b}, {b}}, "address 10.77.10.22 given for two hosts"},
		{[][]netip.Addr{{a, b}, {a}}, "address 10.77.10.21 given for two hosts"},
		{[][]netip.Addr{{a, b, a}}, "address 10.77.10.21 given twice"},
		{[][]netip.Addr{{a, netip.MustParseAddr("fd00::1")}}, "host address fd00::1 is not IPv4"},
	} {
		if _, _, err := ReadUDPHosts(path, c.hosts); err == nil || err.Error() != c.want {
			t.Errorf("%v: %v, want %q", c.hosts, err, c.want)
		}
	}
	if _, _, err := ReadUDPHosts(path, [][]netip.Addr{{a, b}, {}}); err != nil {
		t.Errorf("valid hosts: %v", err)
	}
}

// Linux counts toward the distance what the host got on all its ordinary
// interfaces. A pcapng file of two interfaces has the head and tail of a
// datagram to 10.77.10.21 on the first and, between them, 64 heads from the
// same source to 10.77.10.22 on the second.
func TestReassembleMaxDistTwoInterfaces(t *testing.T) {
	ip := udp4(t, 40000, 40002, []byte("TARGET_PAYLOAD_!"))
	at := time.Unix(1, 0)
	pkts := []pkt{piece(ip, 0, 16, true, at)}
	for i := range 64 {
		p := withIP(piece(ip, 0, 8, true, at), uint16(1000+i), func(ip []byte) { ip[19] = 22 })
		p.ci.InterfaceIndex = 1
		pkts = append(pkts, p)
	}
	pkts = append(pkts, piece(ip, 16, 24, false, at))
	path := writePcapng(t, layers.LinkTypeEthernet, pkts)
	host := [][]netip.Addr{{netip.MustParseAddr("10.77.10.21"), netip.MustParseAddr("10.77.10.22")}}
	got, st, err := ReadUDPHosts(path, host)
	if err != nil || len(got) != 0 || st.Fragments != 66 || st.FragmentsDropped != 66 {
		t.Errorf("one host: %d datagrams, %+v, %v", len(got), st, err)
	}
	got, st, err = ReadUDP(path)
	if err != nil || len(got) != 1 || string(got[0].Payload) != "TARGET_PAYLOAD_!" || st.FragmentsDropped != 64 {
		t.Errorf("two hosts: %d datagrams, %+v, %v", len(got), st, err)
	}
}

// A capture on "any" sees a fragment on each interface it crosses, but the
// host got it once. A capture that drains its interfaces in turn writes the
// copies of one interface after those of the other.
func TestReassembleMaxDistCopies(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGH"))
	at := time.Unix(1, 0)
	head := piece(ip, 0, 8, true, at)
	// sll2 frames p for SLL2 on ifindex, the IP header and 4 bytes of data
	// only if cut.
	sll2 := func(p pkt, ifindex uint32, cut bool) pkt {
		d := frame(layers.LinkTypeLinuxSLL2, etherIPv4, p.data[14:])
		binary.BigEndian.PutUint32(d[4:], ifindex)
		ci := gopacket.CaptureInfo{Timestamp: at, CaptureLength: len(d), Length: len(d)}
		if cut {
			d = d[:20+20+4]
			ci.CaptureLength = len(d)
		}
		return pkt{ci, d}
	}
	for _, c := range []struct {
		n, cut, whole int
		inTurn        bool
	}{{63, 0, 2, false}, {64, 0, 0, false}, {63, 1, 2, false}, {64, 1, 0, false}, {63, 0, 2, true}, {64, 0, 0, true}} {
		seq := []pkt{head}
		for i := range c.n {
			seq = append(seq, withIP(head, uint16(i+1), nil))
		}
		seq = append(seq, piece(ip, 8, 16, false, at))
		var pkts []pkt
		if c.inTurn {
			for _, ifindex := range []uint32{2, 3} {
				for i, p := range seq {
					pkts = append(pkts, sll2(p, ifindex, i > 0 && i <= c.cut))
				}
			}
		} else {
			for i, p := range seq {
				pkts = append(pkts, sll2(p, 2, i > 0 && i <= c.cut), sll2(p, 3, i > 0 && i <= c.cut))
			}
		}
		got, st, err := ReadUDP(writePcap(t, layers.LinkTypeLinuxSLL2, 65535, pkts))
		if err != nil || len(got) != c.whole || st.Truncated != 2*c.cut || st.FragmentsDropped != len(pkts)-2*c.whole-2*c.cut {
			t.Errorf("%d others, %d cut, in turn %v: %d datagrams, %+v, %v", c.n, c.cut, c.inTurn, len(got), st, err)
		}
	}
	// The host got the head, 40 others and the tail, then 70 others and the
	// tail again, which starts a datagram that never completes. Drained in
	// turn, the first copy of the tail on ifindex 3 has the first count.
	tail := piece(ip, 8, 16, false, at)
	seq := []pkt{head}
	for i := range 40 {
		seq = append(seq, withIP(head, uint16(i+1), nil))
	}
	seq = append(seq, tail)
	for i := range 70 {
		seq = append(seq, withIP(head, uint16(i+100), nil))
	}
	seq = append(seq, tail)
	var pkts []pkt
	for _, ifindex := range []uint32{2, 3} {
		for _, p := range seq {
			pkts = append(pkts, sll2(p, ifindex, false))
		}
	}
	got, st, err := ReadUDP(writePcap(t, layers.LinkTypeLinuxSLL2, 65535, pkts))
	if err != nil || len(got) != 2 || st.FragmentsDropped != len(pkts)-4 {
		t.Errorf("tail resent, in turn: %d datagrams, %+v, %v", len(got), st, err)
	}
}

// A peer outlives the copies count keeps while a datagram of it is in
// progress: between sweeps, the head's copy ages out before the datagram.
func TestReassemblePeerKeptForDatagram(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGH"))
	head := piece(ip, 0, 8, true, time.Unix(0, 5e8))
	w := withIP(head, 2, func(ip []byte) { ip[15]++ }) // another source
	w.ci.Timestamp = time.Unix(30, 4e8)
	y := withIP(head, 3, nil)
	y.ci.Timestamp = time.Unix(30, 6e8)
	feed(t, []pkt{head, w, y})
}

// A host got a fragment as often as the interface that saw it most, within
// fragTimeout; a copy gets the count of the first.
func TestReassembleCount(t *testing.T) {
	re := newReassembler()
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGH"))
	at := time.Unix(1, 0)
	for i, c := range []struct {
		ifIndex int
		at      time.Time
		want    int
	}{
		{2, at, 1}, {3, at, 1}, {3, at, 2}, {2, at, 2}, {2, at, 3},
		// Then a copy and, past fragTimeout, a fragment anew for a peer
		// that starts over.
		{4, at.Add(fragTimeout), 1}, {4, at.Add(fragTimeout + 1), 1},
	} {
		if got := re.count(ip, re.key(ip, c.ifIndex, -1), c.at); got != c.want {
			t.Errorf("fragment %d on %d: count %d, want %d", i, c.ifIndex, got, c.want)
		}
	}
	// At most maxHeld fragments are kept.
	re = newReassembler()
	re.maxHeld = 2
	a, b, d := withIP(piece(ip, 0, 8, true, at), 1, nil), withIP(piece(ip, 0, 8, true, at), 2, nil), withIP(piece(ip, 0, 8, true, at), 3, nil)
	for i, c := range []struct {
		p       pkt
		ifIndex int
		want    int
	}{{a, 2, 1}, {b, 2, 2}, {a, 3, 1}, {d, 2, 3}, {a, 4, 4}} {
		ip := c.p.data[14:]
		if got := re.count(ip, re.key(ip, c.ifIndex, -1), at); got != c.want {
			t.Errorf("bounded, fragment %d: count %d, want %d", i, got, c.want)
		}
	}
	// A fragment cut short counts with no datagram in progress, so its copy
	// does not.
	re = newReassembler()
	re.cut(a.data[14:], at, 2, -1)
	if got := re.count(a.data[14:], re.key(a.data[14:], 3, -1), at); got != 1 {
		t.Errorf("copy of a fragment cut short: count %d, want 1", got)
	}
}

// Fragments that differ in offset, length or destination are not copies.
// The same fragment on two interfaces of a pcapng file is a copy, and it
// counts again when one interface sees it a second time.
func TestReassembleCountNotCopies(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGH"))
	at := time.Unix(1, 0)
	head := piece(ip, 0, 8, true, at).data[14:]
	for name, other := range map[string][]byte{
		"offset": piece(ip, 8, 16, true, at).data[14:],
		"length": piece(ip, 0, 16, true, at).data[14:],
		"dst":    withIP(piece(ip, 0, 8, true, at), 0x1234, func(ip []byte) { ip[19]++ }).data[14:],
	} {
		re := newReassembler()
		re.count(head, re.key(head, 2, -1), at)
		re.count(other, re.key(other, 3, -1), at)
		if len(re.copies) != 2 {
			t.Errorf("%s: taken for a copy", name)
		}
	}
	re := newReassembler()
	for i, want := range []int{1, 1, 2} {
		if got := re.count(head, re.key(head, -1, min(i, 1)), at); got != want {
			t.Errorf("pcapng interface %d, fragment %d: count %d, want %d", min(i, 1), i, got, want)
		}
	}
}

// feed decodes pkts with one reassembler, checking its counts after each.
func feed(t *testing.T, pkts []pkt) *reassembler {
	t.Helper()
	re := newReassembler()
	for _, p := range pkts {
		decode(nil, &Stats{}, re, layers.LinkTypeEthernet, p.ci, p.data, -1)
		checkCounts(t, re)
	}
	return re
}

// checkCounts checks what re holds against its datagrams in progress and the
// fragments that count keeps, and that it keeps a peer exactly while either
// needs it.
func checkCounts(t *testing.T, re *reassembler) {
	t.Helper()
	held, heldBytes := 0, 0
	n := map[fragKey]int{}
	for k, g := range re.groups {
		n[k.peer()]++
		b := len(g.header)
		for _, q := range g.pieces {
			b += len(q.data)
		}
		if g.bytes != b {
			t.Fatalf("datagram %+v counts %d bytes, has %d", k, g.bytes, b)
		}
		held += len(g.pieces)
		heldBytes += b
	}
	if re.held != held || re.heldBytes != heldBytes {
		t.Fatalf("held %d fragments, %d bytes; have %d, %d", re.held, re.heldBytes, held, heldBytes)
	}
	c := map[fragKey]int{}
	for _, cp := range re.copies {
		c[cp.peer]++
	}
	if len(re.order) != len(re.copies) {
		t.Fatalf("%d fragments in order, %d kept", len(re.order), len(re.copies))
	}
	for k, pr := range re.peers {
		if pr.groups != n[k] || pr.copies != c[k] || pr.groups+pr.copies == 0 {
			t.Fatalf("peer %+v counts %d datagrams and %d fragments, has %d and %d", k, pr.groups, pr.copies, n[k], c[k])
		}
	}
	want := len(n)
	for k := range c {
		if n[k] == 0 {
			want++
		}
	}
	if len(re.peers) != want {
		t.Fatalf("%d peers for %d", len(re.peers), want)
	}
}

func TestReassembleExpired(t *testing.T) {
	// An incomplete datagram, then another with the same IP id 96 s later.
	old := udp4(t, 25001, 5060, bytes.Repeat([]byte{1}, 4000))
	ip := udp4(t, 25001, 5060, bigReply())
	pkts := append(pieces(old, time.Unix(1, 0), 0, 1480, 2960), pieces(ip, time.Unix(97, 0), 0, 1480, 2960, len(ip)-20)...)
	got, st := readFrags(t, pkts)
	if len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) || st.FragmentsDropped != 2 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
	feed(t, pkts)

	// Between sweeps, the datagram's own age decides: the fragment at 31 s,
	// 30 s after the old one, sweeps and puts the next sweep at 32 s.
	other := withIP(pkts[0], 1, nil)
	other.ci.Timestamp = time.Unix(31, 0)
	pkts = slices.Concat(pieces(old, time.Unix(1, 0), 0, 1480, 2960), []pkt{other},
		pieces(ip, time.Unix(31, 5e8), 0, 1480, 2960, len(ip)-20))
	got, st = readFrags(t, pkts)
	if len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) || st.FragmentsDropped != 3 {
		t.Errorf("between looks: %d datagrams, %+v", len(got), st)
	}
	feed(t, pkts)
}

// unique returns the first fragments of n datagrams with distinct keys, each
// with 8 data bytes, seen every gap from at.
func unique(t *testing.T, n int, at time.Time, gap time.Duration) []pkt {
	head := piece(udp4(t, 25001, 5060, []byte("ABCDEFGH")), 0, 8, true, at)
	out := make([]pkt, n)
	for i := range out {
		out[i] = withIP(head, uint16(i), func(ip []byte) { ip[13] = byte(i >> 16) })
		out[i].ci.Timestamp = at.Add(time.Duration(i) * gap)
	}
	return out
}

// Datagrams that never complete are given up 30 s on as capture time
// passes, not only when their key comes again.
func TestReassembleExpiresAll(t *testing.T) {
	pkts := unique(t, 20000, time.Unix(1, 0), 50*time.Millisecond)
	re := newReassembler()
	most := 0
	for _, p := range pkts {
		decode(nil, &Stats{}, re, layers.LinkTypeEthernet, p.ci, p.data, -1)
		most = max(most, len(re.groups))
	}
	checkCounts(t, re)
	// 20 a second for 30 s, and for up to 1 s between sweeps.
	if most > 31*20+1 {
		t.Errorf("%d datagrams in progress at once, want at most %d", most, 31*20+1)
	}
	if _, st := readFrags(t, pkts); st.FragmentsDropped != len(pkts) {
		t.Errorf("%+v", st)
	}
}

// Fragments of datagrams in progress are bounded; past the bound the read
// fails rather than grow.
func TestReassembleLimit(t *testing.T) {
	at := time.Unix(1, 0)
	if _, st := readFrags(t, unique(t, 65536, at, 0)); st.FragmentsDropped != 65536 {
		t.Errorf("at the limit: %+v", st)
	}
	over := unique(t, 65537, at, 0)
	want := "incomplete IPv4 datagrams hold 65537 fragments and 1835036 bytes, over the limit of 65536 fragments or 67108864 bytes"
	for name, path := range map[string]string{
		"pcap":   writePcap(t, layers.LinkTypeEthernet, 65535, over),
		"pcapng": writePcapng(t, layers.LinkTypeEthernet, over),
	} {
		if _, _, err := ReadUDP(path); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}

	// 28 bytes a datagram here.
	re := newReassembler()
	re.maxBytes = 3 * 28
	for i, p := range unique(t, 4, at, 0) {
		decode(nil, &Stats{}, re, layers.LinkTypeEthernet, p.ci, p.data, -1)
		if (re.err != nil) != (i == 3) {
			t.Errorf("bytes, after %d datagrams: %v", i+1, re.err)
		}
	}
}

func TestReassembleKeys(t *testing.T) {
	// Same addresses, protocol and IP id, but seen on two interfaces.
	a := fragPkts(t, layers.LinkTypeLinuxSLL2, bigReply(), 1500, time.Unix(1, 0))
	b := fragPkts(t, layers.LinkTypeLinuxSLL2, bytes.Repeat([]byte{9}, 3000), 1500, time.Unix(2, 0))
	for _, p := range b {
		binary.BigEndian.PutUint32(p.data[4:], 4)
	}
	pkts := []pkt{a[0], b[0], a[1], b[1], a[2], b[2], a[3], a[4]}
	got, st, err := ReadUDP(writePcap(t, layers.LinkTypeLinuxSLL2, 65535, pkts))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || st.Reassembled != 2 || st.FragmentsDropped != 0 {
		t.Fatalf("%d datagrams, %+v", len(got), st)
	}
	if got[0].IfIndex != 4 || !bytes.Equal(got[0].Payload, bytes.Repeat([]byte{9}, 3000)) ||
		got[1].IfIndex != 3 || !bytes.Equal(got[1].Payload, bigReply()) {
		t.Errorf("datagrams mixed up across interfaces")
	}
}

func TestReassembleTruncated(t *testing.T) {
	pkts := fragPkts(t, layers.LinkTypeEthernet, bigReply(), 1500, time.Unix(1, 0))
	pkts[1].data = pkts[1].data[:200]
	pkts[1].ci.CaptureLength = 200
	got, st := readFrags(t, pkts)
	// The cut fragment counts as truncated, the four kept ones as dropped.
	if len(got) != 0 || st.Fragments != 5 || st.Truncated != 1 || st.FragmentsDropped != 4 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
}

func TestReassemblePadding(t *testing.T) {
	// With the UDP header the datagram is 1488 bytes, so the last fragment
	// carries 8 and its frame is padded to 60 bytes.
	payload := bigReply()[:1480]
	pkts := fragPkts(t, layers.LinkTypeEthernet, payload, 1500, time.Unix(1, 0))
	last := pkts[len(pkts)-1]
	if len(last.data) != 60 {
		t.Fatalf("last frame is %d bytes, want a padded 60", len(last.data))
	}
	// Padding bytes are unspecified; a copy with other padding, seen before
	// the datagram completes, must still agree with the first.
	other := pkt{last.ci, slices.Clone(last.data)}
	for i := 14 + 28; i < 60; i++ {
		other.data[i] = 0xaa
	}
	got, st := readFrags(t, []pkt{other, last, pkts[0]})
	if len(got) != 1 || !bytes.Equal(got[0].Payload, payload) || st.Reassembled != 1 || st.FragmentsDropped != 0 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
	// The UDP length hides the padding in the payload, so look at the end
	// the last fragment sets.
	re := newReassembler()
	decode(nil, &Stats{}, re, layers.LinkTypeEthernet, last.ci, last.data, -1)
	for _, g := range re.groups {
		if g.total != 1488 {
			t.Errorf("last fragment ends at %d, want 1488", g.total)
		}
	}
}

func TestReassembleFirstHeaderOptions(t *testing.T) {
	ip := udp4(t, 25001, 5060, bigReply())
	at := time.Unix(1, 0)
	pkts := pieces(ip, at, 0, 1480, 2960, len(ip)-20)
	// Only the first fragment carries an option, 4 bytes long.
	f := pkts[0].data
	opt := slices.Concat(f[:14+20], []byte{1, 1, 1, 0}, f[14+20:])
	opt[14] = 0x46
	binary.BigEndian.PutUint16(opt[14+2:], uint16(len(opt)-14))
	pkts[0] = pkt{gopacket.CaptureInfo{Timestamp: at, CaptureLength: len(opt), Length: len(opt)}, opt}
	for name, order := range map[string][]pkt{"in order": pkts, "first last": {pkts[1], pkts[2], pkts[0]}} {
		if got, st := readFrags(t, order); len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) {
			t.Errorf("%s: %d datagrams, %+v", name, len(got), st)
		}
	}
}

func TestReassembleKeyFields(t *testing.T) {
	at := time.Unix(1, 0)
	udp := udp4(t, 25001, 5060, bigReply())
	// Same addresses and IP id, but not UDP.
	icmp := ipv4(t, layers.IPProtocolICMPv4, 0, bytes.Repeat([]byte{9}, 3000))
	u, o := pieces(udp, at, 0, 1480, 2960, len(udp)-20), pieces(icmp, at, 0, 1480, 2960, len(icmp)-20)
	got, st := readFrags(t, []pkt{u[0], o[0], u[1], o[1], o[2], u[2]})
	if len(got) != 1 || !bytes.Equal(got[0].Payload, bigReply()) || st.SkippedNonUDP != 1 || st.FragmentsDropped != 0 {
		t.Errorf("protocols: %d datagrams, %+v", len(got), st)
	}

	// The same datagram key on two pcapng interfaces.
	other := udp4(t, 25001, 5060, bytes.Repeat([]byte{9}, 3000))
	v := pieces(other, at, 0, 1480, 2960, len(other)-20)
	var b bytes.Buffer
	w, err := pcapgo.NewNgWriter(&b, layers.LinkTypeEthernet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.AddInterface(pcapgo.NgInterface{LinkType: layers.LinkTypeEthernet}); err != nil {
		t.Fatal(err)
	}
	for i := range v {
		v[i].ci.InterfaceIndex = 1
	}
	for _, p := range []pkt{u[0], v[0], u[1], v[1], v[2], u[2]} {
		if err := w.WritePacket(p.ci, p.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	got, st, err = ReadUDP(save(t, "cap.pcapng", b.Bytes()))
	if err != nil || len(got) != 2 || got[0].CaptureInterface != 1 || !bytes.Equal(got[0].Payload, other[28:]) ||
		got[1].CaptureInterface != 0 || !bytes.Equal(got[1].Payload, bigReply()) {
		t.Errorf("interfaces: %d datagrams, %+v, %v", len(got), st, err)
	}
}

// Linux starts the queue over with the fragment that came too far behind,
// so it is kept: only the first head and the 64 others are lost.
func TestReassembleMaxDistKeepsNew(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGH"))
	at := time.Unix(1, 0)
	head := piece(ip, 0, 8, true, at)
	pkts := []pkt{head}
	for i := range 64 {
		pkts = append(pkts, withIP(head, uint16(i+1), nil))
	}
	pkts = append(pkts, head, piece(ip, 8, 16, false, at))
	got, st := readFrags(t, pkts)
	if len(got) != 1 || string(got[0].Payload) != "ABCDEFGH" || st.FragmentsDropped != 65 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
}

// The distance runs from the datagram's last fragment, not its first: 40
// others between each of three fragments are not too many.
func TestReassembleMaxDistFromLast(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGHIJKLMNOP"))
	at := time.Unix(1, 0)
	a := piece(ip, 0, 8, true, at)
	pkts := []pkt{a}
	for i := range 40 {
		pkts = append(pkts, withIP(a, uint16(i+1), nil))
	}
	pkts = append(pkts, piece(ip, 8, 16, true, at))
	for i := range 40 {
		pkts = append(pkts, withIP(a, uint16(i+100), nil))
	}
	pkts = append(pkts, piece(ip, 16, 24, false, at))
	if got, st := readFrags(t, pkts); len(got) != 1 || st.FragmentsDropped != 80 {
		t.Errorf("%d datagrams, %+v", len(got), st)
	}
}

// cutShort returns p as a capture with a short snap length keeps it: the IP
// header and 4 bytes of data.
func cutShort(p pkt) pkt {
	d := slices.Clone(p.data[:14+20+4])
	ci := p.ci
	ci.CaptureLength = len(d)
	return pkt{ci, d}
}

// The receiver had a fragment the capture cut short whole: it counts
// toward the distance, and for its own datagram it is the last one seen.
func TestReassembleMaxDistCutShort(t *testing.T) {
	ip := udp4(t, 25001, 5060, []byte("ABCDEFGH"))
	at := time.Unix(1, 0)
	head, tail := piece(ip, 0, 8, true, at), piece(ip, 8, 16, false, at)
	// Another datagram with the same key.
	next := udp4(t, 25001, 5060, []byte("abcdefgh"))
	others := func(n, from int) []pkt {
		var out []pkt
		for i := range n {
			out = append(out, withIP(head, uint16(from+i), nil))
		}
		return out
	}
	for _, c := range []struct {
		name         string
		pkts         []pkt
		whole, drops int
	}{
		{"one of 64 others cut", slices.Concat([]pkt{head}, others(63, 1), []pkt{cutShort(withIP(head, 64, nil)), tail}), 0, 65},
		{"a copy of the head cut", slices.Concat([]pkt{head}, others(40, 1), []pkt{cutShort(head)}, others(40, 100), []pkt{tail}), 1, 80},
		// 64 behind is not too far.
		{"a copy of the head cut, 63 between", slices.Concat([]pkt{head}, others(63, 1), []pkt{cutShort(head)}, others(40, 100), []pkt{tail}), 1, 103},
		// Its cut head starts the next datagram over, so the old head does
		// not join its tail.
		{"too far, cut", slices.Concat([]pkt{head}, others(64, 1), []pkt{cutShort(piece(next, 0, 8, true, at)), piece(next, 8, 16, false, at)}), 0, 66},
	} {
		got, st := readFrags(t, c.pkts)
		if len(got) != c.whole || st.Truncated != 1 || st.FragmentsDropped != c.drops {
			t.Errorf("%s: %d datagrams, %+v", c.name, len(got), st)
		}
	}
}
