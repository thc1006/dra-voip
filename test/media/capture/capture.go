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

// Package capture reads IPv4 UDP datagrams out of pcap and pcapng files.
package capture

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
)

// UDP is one IPv4 UDP datagram.
type UDP struct {
	// At is the capture time; for a reassembled datagram, that of the
	// fragment that completed it.
	At       time.Time
	Src, Dst netip.AddrPort
	Payload  []byte
	// IfIndex is the kernel ifindex from the SLL2 header, or -1 when the link
	// type carries none.
	IfIndex int
	// CaptureInterface is the pcapng interface index, or -1 for pcap.
	CaptureInterface int
	// Reassembled is set for a datagram put together from IP fragments.
	Reassembled bool
}

// Stats describes what one read saw: a call to ReadUDP, ReadUDPHosts or
// ReadUDPFrom, or a Follower's Read.
type Stats struct {
	// LinkType names the first link type seen; pcapng may mix several.
	LinkType string
	// Snaplen is the file header's (pcap) or that of the first packet's
	// interface (pcapng); 0 means no limit.
	Snaplen uint32
	Frames  int
	// Loopback has the places, from 0, of a loopback interface's frames in a
	// capture on any, whose link type names the interface's type.
	Loopback []int
	UDP      int
	// SkippedNonUDP counts frames, and reassembled packets, that are not
	// IPv4 UDP or whose UDP header is malformed.
	SkippedNonUDP int
	// Fragments counts the IPv4 fragments seen. Those of a datagram are
	// reassembled, then decoded like a frame.
	Fragments int
	// Reassembled counts the UDP datagrams returned from fragments.
	Reassembled int
	// FragmentsDropped counts the fragments of datagrams that were not put
	// together: incomplete at the end of the read (a Follower keeps them
	// instead), given up as the Linux receiver would (see reassembler), or
	// with a total length under the header's. A fragment cut short counts as
	// Truncated instead.
	FragmentsDropped int
	// Truncated counts frames cut short by the snaplen, inside a header or the
	// UDP payload, and whole frames or reassembled packets whose IPv4 total
	// length or UDP length claims more than they hold; they are not returned.
	Truncated int
	// IncompleteTail is set when the file ends inside a record, as a killed
	// tcpdump leaves it. The records before it are returned; a caller must
	// not rely on what the capture did not see.
	IncompleteTail bool
}

// Lost says how the capture may have lost a datagram, or returns nil. A
// file that lost whole records at its end shows none.
func (s Stats) Lost() error {
	switch {
	case s.IncompleteTail:
		return errors.New("ends inside a record")
	case s.Truncated > 0:
		return fmt.Errorf("has %d frames cut short", s.Truncated)
	case s.FragmentsDropped > 0:
		return fmt.Errorf("has %d fragments not put together", s.FragmentsDropped)
	}
	return nil
}

var pcapngMagic = []byte{0x0a, 0x0d, 0x0d, 0x0a}

// Bounds on one read. A G0 call of 30 minutes with four RTP legs at 50
// packets a second each is about 360000 datagrams, some 85 MB of pcap;
// these leave more than ten times that, and MaxDatagrams such datagrams
// take about 1.3 GB.
const (
	MaxCaptureBytes = 2 << 30
	MaxDatagrams    = 4 << 20
)

// The bounds in force, which tests lower.
var (
	maxCaptureBytes int64 = MaxCaptureBytes
	maxDatagrams          = MaxDatagrams
)

func checkCaptureSize(n int64) error {
	if n > maxCaptureBytes {
		return fmt.Errorf("capture file is %d bytes, over the limit of %d", n, maxCaptureBytes)
	}
	return nil
}

func checkDatagrams(out []UDP) error {
	if len(out) > maxDatagrams {
		return fmt.Errorf("capture holds more than %d UDP datagrams", maxDatagrams)
	}
	return nil
}

// ReadUDP returns the IPv4 UDP datagrams in a pcap or pcapng file.
// It fails on a link type it cannot decode rather than return nothing, on a
// pcapng file of more than one section or with a packet at the zero time, as
// in a Simple Packet Block, and when incomplete IPv4 datagrams hold more
// than 65536 fragments or 64 MiB at once, and on a file over MaxCaptureBytes
// or with more than MaxDatagrams UDP datagrams.
// A file cut inside a record is not an error; see Stats.IncompleteTail.
// Each destination address is taken for a receiving host of its own; see
// ReadUDPHosts.
func ReadUDP(path string) ([]UDP, Stats, error) {
	return ReadUDPHosts(path, nil)
}

// ReadUDPHosts is ReadUDP for a capture that sees receiving hosts with more
// than one address: hosts lists the addresses of each such host. Linux
// counts ipfrag_max_dist per source in each receiving host, whichever of
// its ordinary interfaces a fragment came in on; both readers do too.
// Copies of a fragment on several interfaces of a capture, such as one on
// "any", count once if their frames tell the interfaces apart, by a cooked
// v2 ifindex or a pcapng interface, and they are read within 65536
// fragments of the first and before any fragment more than 30 s after it.
// Both treat each interface as an ordinary one, not under an L3 master
// device such as a VRF, and assume nothing on the path defragments before
// the capture point. They count fragments in the order read and keep time
// by their stamps. For a capture that writes its interfaces in turn, or one
// on "any" in cooked v1, libpcap's default (tcpdump asks for v2 since
// 4.99), the datagrams returned can differ from those Linux delivered.
func ReadUDPHosts(path string, hosts [][]netip.Addr) ([]UDP, Stats, error) {
	re := newReassembler()
	if err := re.setHosts(hosts); err != nil {
		return nil, Stats{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, Stats{}, err
	}
	defer func() { _ = f.Close() }() // read-only
	fi, err := f.Stat()
	if err != nil {
		return nil, Stats{}, err
	}
	if err := checkCaptureSize(fi.Size()); err != nil {
		return nil, Stats{}, fmt.Errorf("%s: %w", path, err)
	}
	br := bufio.NewReader(f)
	magic, err := br.Peek(4)
	if err != nil {
		return nil, Stats{}, fmt.Errorf("%s: not a capture file: %w", path, err)
	}
	var out []UDP
	var st Stats
	if bytes.Equal(magic, pcapngMagic) {
		out, st, err = readNg(br, re)
	} else {
		out, st, err = readPcap(br, re)
	}
	if err != nil {
		return nil, Stats{}, fmt.Errorf("%s: %w", path, err)
	}
	return out, st, nil
}

func readPcap(r io.Reader, re *reassembler) ([]UDP, Stats, error) {
	pr, err := pcapgo.NewReader(r)
	if err != nil {
		return nil, Stats{}, err
	}
	lt := pr.LinkType()
	if err := checkLinkType(lt); err != nil {
		return nil, Stats{}, err
	}
	st := Stats{LinkType: lt.String(), Snaplen: pr.Snaplen()}
	out, _, err := readRecords(pr, &st, re)
	if err != nil {
		return nil, Stats{}, err
	}
	st.FragmentsDropped += re.unreturned()
	return out, st, nil
}

// readRecords decodes pcap records to the end of the file with re and
// returns the number of bytes in the complete ones. Fragments re still holds
// are the caller's to count.
func readRecords(pr *pcapgo.Reader, st *Stats, re *reassembler) ([]UDP, int64, error) {
	var out []UDP
	var n int64
	for {
		data, ci, err := pr.ReadPacketData()
		// A record header with no data after it also reads as io.EOF.
		if errors.Is(err, io.EOF) && ci.CaptureLength == 0 {
			return out, n, nil
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			st.IncompleteTail = true
			return out, n, nil
		}
		if err != nil {
			return nil, 0, err
		}
		n += 16 + int64(ci.CaptureLength)
		out = decode(out, st, re, pr.LinkType(), ci, data, -1)
		if re.err != nil {
			return nil, 0, re.err
		}
		if err := checkDatagrams(out); err != nil {
			return nil, 0, err
		}
	}
}

func readNg(r io.Reader, re *reassembler) ([]UDP, Stats, error) {
	sections := 1
	nr, err := pcapgo.NewNgReader(r, pcapgo.NgReaderOptions{
		// Mixed mode hands over each packet's own link type; the default drops,
		// without a word, the packets of an interface whose link type differs
		// from the first interface's.
		WantMixedLinkType: true,
		// Called as each section after the first begins.
		SectionEndCallback: func([]pcapgo.NgInterface, pcapgo.NgSectionInfo) { sections++ },
	})
	if err != nil {
		return nil, Stats{}, err
	}
	var st Stats
	var out []UDP
	for {
		data, ci, err := nr.ReadPacketData()
		// Neither UDP nor the reassembler carries the section, so packets and
		// fragments of two sections would mix.
		if sections > 1 {
			return nil, Stats{}, errors.New("more than one pcapng section; interface numbers restart in each")
		}
		if errors.Is(err, io.EOF) {
			st.FragmentsDropped += re.unreturned()
			return out, st, nil
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			st.IncompleteTail = true
			st.FragmentsDropped += re.unreturned()
			return out, st, nil
		}
		if err != nil {
			return nil, Stats{}, err
		}
		// gopacket gives the zero time to a Simple Packet Block, which has no
		// timestamp; an Enhanced Packet Block gets it only when its seconds,
		// worked out in unsigned arithmetic, wrap to a negative int64, as with
		// a negative if_tsoffset.
		if ci.Timestamp.IsZero() {
			return nil, Stats{}, errors.New("pcapng packet at the zero time (gopacket gives one to a Simple Packet Block)")
		}
		lt, ok := ci.AncillaryData[0].(layers.LinkType)
		if !ok {
			return nil, Stats{}, errors.New("pcapng packet without a link type")
		}
		if err := checkLinkType(lt); err != nil {
			return nil, Stats{}, err
		}
		if st.LinkType == "" {
			st.LinkType = lt.String()
			if ifc, err := nr.Interface(ci.InterfaceIndex); err == nil {
				st.Snaplen = ifc.SnapLength
			}
		}
		out = decode(out, &st, re, lt, ci, data, ci.InterfaceIndex)
		if re.err != nil {
			return nil, Stats{}, re.err
		}
		if err := checkDatagrams(out); err != nil {
			return nil, Stats{}, err
		}
	}
}

func checkLinkType(lt layers.LinkType) error {
	switch lt {
	case layers.LinkTypeEthernet, layers.LinkTypeLinuxSLL, layers.LinkTypeLinuxSLL2:
		return nil
	}
	return fmt.Errorf("unsupported link type %v (%d)", lt, uint32(lt))
}

func decode(out []UDP, st *Stats, re *reassembler, lt layers.LinkType, ci gopacket.CaptureInfo, data []byte, capIf int) []UDP {
	if loopback(lt, data) {
		st.Loopback = append(st.Loopback, st.Frames)
	}
	st.Frames++
	cut := ci.CaptureLength < ci.Length
	ip, ifindex, ok, short := ipv4Payload(lt, data)
	if short && cut {
		st.Truncated++
		return out
	}
	if !ok {
		st.SkippedNonUDP++
		return out
	}
	if len(ip) < 20 {
		if cut && (len(ip) == 0 || ip[0]>>4 == 4) {
			st.Truncated++
		} else {
			st.SkippedNonUDP++
		}
		return out
	}
	if ip[0]>>4 != 4 {
		st.SkippedNonUDP++
		return out
	}
	ihl := int(ip[0]&0x0f) * 4
	if ihl < 20 || len(ip) < ihl {
		if ihl >= 20 && cut {
			st.Truncated++
		} else {
			st.SkippedNonUDP++
		}
		return out
	}
	// MF set or a non-zero offset.
	if binary.BigEndian.Uint16(ip[6:8])&0x3fff != 0 {
		st.Fragments++
		tl := int(binary.BigEndian.Uint16(ip[2:4]))
		switch {
		case tl > len(ip):
			st.Truncated++
			re.cut(ip, ci.Timestamp, ifindex, capIf)
		case tl < ihl:
			st.FragmentsDropped++
		default:
			// Cut to the total length, not the frame: Ethernet pads short frames.
			if whole := re.add(ip[:tl], ihl, ci.Timestamp, ifindex, capIf); whole != nil {
				n := len(out)
				// The header is the first fragment's, which may carry options the others lack.
				out = decodeIPv4(out, st, whole, int(whole[0]&0x0f)*4, ci.Timestamp, ifindex, capIf)
				if len(out) > n {
					out[n].Reassembled = true
					st.Reassembled++
				}
			}
		}
		return out
	}
	return decodeIPv4(out, st, ip, ihl, ci.Timestamp, ifindex, capIf)
}

// decodeIPv4 decodes an unfragmented IPv4 packet with a valid header.
func decodeIPv4(out []UDP, st *Stats, ip []byte, ihl int, at time.Time, ifindex, capIf int) []UDP {
	if ip[9] != uint8(layers.IPProtocolUDP) {
		st.SkippedNonUDP++
		return out
	}
	// A zero total length is taken for segmentation offload; the UDP length
	// decides then.
	if tl := int(binary.BigEndian.Uint16(ip[2:4])); tl != 0 {
		if tl < ihl+8 {
			st.SkippedNonUDP++
			return out
		}
		if tl > len(ip) {
			st.Truncated++
			return out
		}
		// Drop link-layer padding.
		ip = ip[:tl]
	}
	u := ip[ihl:]
	if len(u) < 8 {
		st.Truncated++
		return out
	}
	ul := int(binary.BigEndian.Uint16(u[4:6]))
	if ul < 8 {
		st.SkippedNonUDP++
		return out
	}
	payload := u[8:]
	if ul-8 > len(payload) {
		st.Truncated++
		return out
	}
	payload = payload[:ul-8]
	st.UDP++
	return append(out, UDP{
		At:               at,
		Src:              netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip[12:16])), binary.BigEndian.Uint16(u[0:2])),
		Dst:              netip.AddrPortFrom(netip.AddrFrom4([4]byte(ip[16:20])), binary.BigEndian.Uint16(u[2:4])),
		Payload:          bytes.Clone(payload),
		IfIndex:          ifindex,
		CaptureInterface: capIf,
	})
}

// loopback reports whether the cooked header of d has ARPHRD_LOOPBACK.
func loopback(lt layers.LinkType, d []byte) bool {
	switch {
	case lt == layers.LinkTypeLinuxSLL && len(d) >= 4:
		return binary.BigEndian.Uint16(d[2:]) == 772
	case lt == layers.LinkTypeLinuxSLL2 && len(d) >= 10:
		return binary.BigEndian.Uint16(d[8:]) == 772
	}
	return false
}

// ipv4Payload strips the link header and returns the bytes after it when the
// frame carries IPv4, with the SLL2 ifindex or -1. short is set when d ends
// inside the link header.
func ipv4Payload(lt layers.LinkType, d []byte) (ip []byte, ifindex int, ok, short bool) {
	ifindex = -1
	var et uint16
	var hl int
	switch lt {
	case layers.LinkTypeEthernet:
		if len(d) < 14 {
			return nil, -1, false, true
		}
		et, hl = binary.BigEndian.Uint16(d[12:14]), 14
	case layers.LinkTypeLinuxSLL:
		if len(d) < 16 {
			return nil, -1, false, true
		}
		et, hl = binary.BigEndian.Uint16(d[14:16]), 16
	case layers.LinkTypeLinuxSLL2:
		if len(d) < 20 {
			return nil, -1, false, true
		}
		et, hl = binary.BigEndian.Uint16(d[0:2]), 20
		ifindex = int(binary.BigEndian.Uint32(d[4:8]))
	default:
		return nil, -1, false, false
	}
	// libpcap puts VLAN tags back for Ethernet and cooked v1, not for v2.
	for lt != layers.LinkTypeLinuxSLL2 && (et == 0x8100 || et == 0x88a8) {
		if len(d) < hl+4 {
			return nil, -1, false, true
		}
		et, hl = binary.BigEndian.Uint16(d[hl+2:hl+4]), hl+4
	}
	if et != 0x0800 {
		return nil, -1, false, false
	}
	return d[hl:], ifindex, true, false
}
