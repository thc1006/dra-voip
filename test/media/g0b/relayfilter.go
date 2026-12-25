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

package g0b

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// relayFilter keeps the TCP of the backends of rs, the relays on one VM,
// and with media also the UDP of their media ranges and gate ingress. Only
// the first fragment of a datagram has its ports, so with media it keeps
// the later ones of all UDP to and from the relays' addresses.
func relayFilter(rs []topology.Relay, media bool) string {
	var terms []string
	for _, r := range rs {
		terms = append(terms, fmt.Sprintf("tcp port %d", r.Backend))
		if media {
			terms = append(terms, fmt.Sprintf("udp portrange %d-%d", r.MediaMin, r.MediaMax), fmt.Sprintf("udp port %d", r.NGPort))
			if later := fmt.Sprintf("(udp and host %s and ip[6:2] & 0x1fff != 0)", r.IP); !slices.Contains(terms, later) {
				terms = append(terms, later)
			}
		}
	}
	return strings.Join(terms, " or ")
}

// relayKeeps reports whether relayFilter(rs, media) keeps a packet to or
// from port.
func relayKeeps(rs []topology.Relay, media, tcp bool, port uint16) bool {
	return slices.ContainsFunc(rs, func(r topology.Relay) bool {
		if tcp {
			return port == r.Backend
		}
		return media && (port == r.NGPort || port >= r.MediaMin && port <= r.MediaMax)
	})
}

// filterSample is a packet that a relay VM's capture keeps or not: one on
// lo from port src to port dst, or, with from and to, a later fragment of
// UDP between those addresses.
type filterSample struct {
	what     string
	keep     bool
	tcp      bool
	src, dst uint16
	from, to netip.Addr
}

// filterSamples are the gate's packets to and from each backend of rs,
// UDP to that port, and TCP between two other ports, as kubelet's health
// checks on lo. With media they add UDP to and from each media range's
// ends and the gate's ingress, UDP just outside the range, and TCP to the
// ingress. Each is to keep as relayKeeps says. Media also adds later
// fragments to and from each relay's address, to keep, and one between two
// others.
func filterSamples(rs []topology.Relay, media bool) []filterSample {
	var out []filterSample
	add := func(tcp bool, src, dst uint16) {
		proto := map[bool]string{true: "tcp", false: "udp"}[tcp]
		keep := relayKeeps(rs, media, tcp, src) || relayKeeps(rs, media, tcp, dst)
		out = append(out, filterSample{what: fmt.Sprintf("%s %d to %d", proto, src, dst), keep: keep, tcp: tcp, src: src, dst: dst})
	}
	addLater := func(keep bool, from, to netip.Addr) {
		out = append(out, filterSample{what: fmt.Sprintf("later fragment %s to %s", from, to), keep: keep, from: from, to: to})
	}
	other := netip.MustParseAddr("192.0.2.1")
	for _, r := range rs {
		add(true, 40000, r.Backend)
		add(true, r.Backend, 40000)
		add(false, 40000, r.Backend)
		if media {
			add(false, 40000, r.MediaMin)
			add(false, r.MediaMax, 40000)
			add(false, 40000, r.NGPort)
			add(false, 40000, r.MediaMin-1)
			add(false, 40000, r.MediaMax+1)
			add(true, 40000, r.NGPort)
			addLater(true, r.IP, other)
			addLater(true, other, r.IP)
		}
	}
	if media {
		addLater(false, other, other.Next())
	}
	add(true, 40000, 10248)
	return out
}

// samplePCAP is a pcap of samples, sample i at second i+1.
func samplePCAP(samples []filterSample) ([]byte, error) {
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		return nil, err
	}
	for i, s := range samples {
		ip := &layers.IPv4{Version: 4, TTL: 64, SrcIP: net.IPv4(127, 0, 0, 1), DstIP: net.IPv4(127, 0, 0, 1)}
		var l4 gopacket.SerializableLayer = gopacket.Payload(nil)
		switch {
		case s.from.IsValid():
			ip.Protocol, ip.FragOffset, ip.SrcIP, ip.DstIP = layers.IPProtocolUDP, 185, s.from.AsSlice(), s.to.AsSlice()
		case s.tcp:
			ip.Protocol = layers.IPProtocolTCP
			t := &layers.TCP{SrcPort: layers.TCPPort(s.src), DstPort: layers.TCPPort(s.dst), ACK: true, Window: 512}
			if err := t.SetNetworkLayerForChecksum(ip); err != nil {
				return nil, err
			}
			l4 = t
		default:
			ip.Protocol = layers.IPProtocolUDP
			u := &layers.UDP{SrcPort: layers.UDPPort(s.src), DstPort: layers.UDPPort(s.dst)}
			if err := u.SetNetworkLayerForChecksum(ip); err != nil {
				return nil, err
			}
			l4 = u
		}
		buf := gopacket.NewSerializeBuffer()
		eth := &layers.Ethernet{SrcMAC: make(net.HardwareAddr, 6), DstMAC: make(net.HardwareAddr, 6), EthernetType: layers.EthernetTypeIPv4}
		if err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, eth, ip, l4, gopacket.Payload("x")); err != nil {
			return nil, err
		}
		ci := gopacket.CaptureInfo{Timestamp: time.Unix(int64(i+1), 0), CaptureLength: len(buf.Bytes()), Length: len(buf.Bytes())}
		if err := w.WritePacket(ci, buf.Bytes()); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// checkFilter runs relayFilter(rs, media) with vm's tcpdump on samplePCAP
// and writes to file what it kept of each sample. It fails unless the
// filter kept exactly the samples to keep.
func checkFilter(ctx context.Context, d Deps, vm lab.VM, rs []topology.Relay, media bool, file string) error {
	filter, samples := relayFilter(rs, media), filterSamples(rs, media)
	in, err := samplePCAP(samples)
	if err != nil {
		return err
	}
	out, _, err := onVM(ctx, d.Exec, d.SSH, vm.Mgmt, in, "tcpdump", "-r", "-", "-w", "-", filter)
	if err != nil {
		return err
	}
	r, err := pcapgo.NewReader(bytes.NewReader(out))
	if err != nil {
		return fmt.Errorf("filter %q: %w", filter, err)
	}
	kept := map[int64]bool{}
	for {
		_, ci, err := r.ReadPacketData()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("filter %q: %w", filter, err)
		}
		kept[ci.Timestamp.Unix()] = true
	}
	var b strings.Builder
	var wrong []string
	fmt.Fprintf(&b, "filter %q, by tcpdump -r on %s, on labeled samples\n", filter, vm.Name)
	for i, s := range samples {
		got := kept[int64(i+1)]
		fmt.Fprintf(&b, "%s: keep %v, kept %v\n", s.what, s.keep, got)
		if got != s.keep {
			wrong = append(wrong, s.what)
		}
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if len(wrong) > 0 {
		return fmt.Errorf("filter %q is wrong on %s", filter, strings.Join(wrong, ", "))
	}
	return nil
}
