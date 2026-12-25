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
	"bufio"
	"bytes"
	"cmp"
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

// TCP is one IPv4 TCP segment.
type TCP struct {
	At                 time.Time
	Src, Dst           netip.AddrPort
	Seq, Ack           uint32
	SYN, ACK, FIN, RST bool
	Payload            []byte
}

// ReadTCP returns the IPv4 TCP segments in a pcap file of a link type
// ReadUDP reads, as tcpdump -w writes it. A segment the snaplen cut or
// that does not decode is an error, beside the other segments. A file cut
// inside a record is not an error: incomplete is set, and the segments
// before it are returned.
func ReadTCP(path string) (segs []TCP, incomplete bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }() // read-only
	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if err := checkCaptureSize(fi.Size()); err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	pr, err := pcapgo.NewReader(bufio.NewReader(f))
	if err == nil {
		err = checkLinkType(pr.LinkType())
	}
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	var bad error // the first
	for {
		data, ci, err := pr.ReadPacketData()
		switch {
		case errors.Is(err, io.EOF) && ci.CaptureLength == 0:
			return segs, false, bad
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			return segs, true, bad
		case err != nil:
			return segs, false, cmp.Or(bad, fmt.Errorf("%s: %w", path, err))
		}
		ip, _, ok, _ := ipv4Payload(pr.LinkType(), data)
		if !ok || len(ip) < 20 || ip[0]>>4 != 4 || ip[9] != uint8(layers.IPProtocolTCP) {
			continue
		}
		s, err := decodeTCP(ip, ci)
		if err != nil {
			bad = cmp.Or(bad, fmt.Errorf("%s: segment at %v: %w", path, ci.Timestamp, err))
			continue
		}
		segs = append(segs, s)
	}
}

// decodeTCP decodes the IPv4 packet ip, which carries TCP.
func decodeTCP(ip []byte, ci gopacket.CaptureInfo) (TCP, error) {
	if ci.CaptureLength < ci.Length {
		return TCP{}, errors.New("cut by the snaplen")
	}
	var v4 layers.IPv4
	var t layers.TCP
	if err := v4.DecodeFromBytes(ip, gopacket.NilDecodeFeedback); err != nil {
		return TCP{}, err
	}
	if err := t.DecodeFromBytes(v4.Payload, gopacket.NilDecodeFeedback); err != nil {
		return TCP{}, err
	}
	return TCP{
		At:      ci.Timestamp,
		Src:     netip.AddrPortFrom(netip.AddrFrom4([4]byte(v4.SrcIP.To4())), uint16(t.SrcPort)),
		Dst:     netip.AddrPortFrom(netip.AddrFrom4([4]byte(v4.DstIP.To4())), uint16(t.DstPort)),
		Seq:     t.Seq,
		Ack:     t.Ack,
		SYN:     t.SYN,
		ACK:     t.ACK,
		FIN:     t.FIN,
		RST:     t.RST,
		Payload: bytes.Clone(t.Payload),
	}, nil
}
