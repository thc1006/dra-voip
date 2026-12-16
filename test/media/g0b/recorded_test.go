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
	"encoding/binary"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
)

// recordedM01 holds what a G0b M01 call left on the lab on 2026-12-12, a
// T1 0ms baseline run: the UAs' out files, the captures and Kamailio's log.
const recordedM01 = "testdata/m01-20261212T125517Z-5ade"

var (
	labNets  = []netip.Prefix{netip.MustParsePrefix("10.77.0.0/16"), netip.MustParsePrefix("10.78.0.0/24")}
	ipv4Text = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	ipv6Text = regexp.MustCompile(`[0-9A-Fa-f]*(?::[0-9A-Fa-f]*){2,8}`)
	macText  = regexp.MustCompile(`\b(?:[0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}\b`)
	mail     = regexp.MustCompile(`[\w.+-]+@[A-Za-z][\w-]*(?:\.[\w-]+)+`)
	secrets  = []string{".ts.net", "BEGIN ", "ssh-", "ecdsa-", "ghp_", "gho_", "github_pat_", "hf_", "/home/", "/root/"}
)

func inLab(a netip.Addr) bool {
	return slices.ContainsFunc(labNets, func(p netip.Prefix) bool { return p.Contains(a) })
}

// labMAC is true for a MAC that QEMU gives, broadcast, or ARP's unknown.
func labMAC(mac string) bool {
	mac = strings.ToLower(strings.ReplaceAll(mac, "-", ":"))
	return strings.HasPrefix(mac, "52:54:00:") || mac == "ff:ff:ff:ff:ff:ff" || mac == "00:00:00:00:00:00"
}

// ipv6In is true when s, less trailing colons, is an IPv6 address.
func ipv6In(s string) bool {
	a, err := netip.ParseAddr(strings.TrimRight(s, ":"))
	return err == nil && a.Is6()
}

// hostData returns what text b holds of the host it was recorded on: a
// secret's or a home's marker, an address outside the lab's networks, an
// IPv6 or mail address, a MAC that is not the lab's. The names of the
// lab's hosts and users are checked outside the repository.
func hostData(b []byte) []string {
	var found []string
	for _, s := range secrets {
		if bytes.Contains(b, []byte(s)) {
			found = append(found, s)
		}
	}
	for _, m := range ipv4Text.FindAll(b, -1) {
		if a, err := netip.ParseAddr(string(m)); err != nil || !inLab(a) {
			found = append(found, string(m))
		}
	}
	for _, m := range ipv6Text.FindAll(b, -1) {
		if ipv6In(string(m)) {
			found = append(found, string(m))
		}
	}
	for _, m := range macText.FindAll(b, -1) {
		if !labMAC(string(m)) {
			found = append(found, string(m))
		}
	}
	for _, m := range mail.FindAll(b, -1) {
		found = append(found, string(m))
	}
	return found
}

// frameData returns what frame f of a capture holds of the host: any
// frame but ARP and IPv4 UDP or its fragments, a MAC that is not the
// lab's, an address outside the lab's networks, the host data of a
// datagram's payload, and any byte that is not zero after the packet.
func frameData(f gopacket.Packet) []string {
	var found []string
	var macs []net.HardwareAddr
	if e, ok := f.Layer(layers.LayerTypeEthernet).(*layers.Ethernet); ok {
		macs = append(macs, e.SrcMAC, e.DstMAC)
	}
	var addrs [][]byte
	var size int
	switch {
	case f.Layer(layers.LayerTypeARP) != nil:
		a := f.Layer(layers.LayerTypeARP).(*layers.ARP)
		macs = append(macs, a.SourceHwAddress, a.DstHwAddress)
		addrs, size = [][]byte{a.SourceProtAddress, a.DstProtAddress}, 28
	// A fragment past the first has no UDP header.
	case f.Layer(layers.LayerTypeIPv4) != nil && f.Layer(layers.LayerTypeIPv4).(*layers.IPv4).Protocol == layers.IPProtocolUDP:
		ip := f.Layer(layers.LayerTypeIPv4).(*layers.IPv4)
		addrs, size = [][]byte{ip.SrcIP, ip.DstIP}, int(ip.Length)
		found = append(found, hostData(ip.Payload)...)
	default:
		var kinds []string
		for _, l := range f.Layers() {
			kinds = append(kinds, l.LayerType().String())
		}
		return append(found, "a frame of "+strings.Join(kinds, "/"))
	}
	for _, mac := range macs {
		if !labMAC(mac.String()) {
			found = append(found, "MAC "+mac.String())
		}
	}
	for _, b := range addrs {
		if a, ok := netip.AddrFromSlice(b); !ok || !inLab(a.Unmap()) {
			found = append(found, fmt.Sprintf("address %v", net.IP(b)))
		}
	}
	if rest := f.LinkLayer().LayerPayload(); len(rest) > size && bytes.ContainsFunc(rest[size:], func(r rune) bool { return r != 0 }) {
		found = append(found, fmt.Sprintf("%d bytes after the packet", len(rest)-size))
	}
	return found
}

// wavData returns the chunks of WAV file b other than fmt and data, which
// could carry text.
func wavData(b []byte) []string {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return []string{"not a WAV file"}
	}
	var found []string
	for i := 12; i+8 <= len(b); {
		id, n := string(b[i:i+4]), int(binary.LittleEndian.Uint32(b[i+4:i+8]))
		if id != "fmt " && id != "data" {
			found = append(found, "chunk "+id)
		}
		i += 8 + n + n&1
	}
	return found
}

// captureData returns the host data of each frame of the capture r, and
// how many frames it has.
func captureData(r io.Reader) ([]string, int, error) {
	pr, err := pcapgo.NewReader(r)
	if err != nil {
		return nil, 0, err
	}
	var found []string
	n := 0
	for {
		data, _, err := pr.ReadPacketData()
		if err == io.EOF {
			return found, n, nil
		}
		if err != nil {
			return found, n, err
		}
		n++
		found = append(found, frameData(gopacket.NewPacket(data, pr.LinkType(), gopacket.NoCopy))...)
	}
}

// TestRecordedM01Public checks that each recorded file is under 1 MB and
// holds no data of the host it ran on, in its text or its captured frames.
func TestRecordedM01Public(t *testing.T) {
	files, frames := 0, 0
	err := filepath.WalkDir(recordedM01, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if fi.Size() >= 1<<20 {
			t.Errorf("%s: %d bytes, want under 1 MB", p, fi.Size())
		}
		var found []string
		switch filepath.Ext(p) {
		case ".wav":
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			found = wavData(b)
		case ".pcap":
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			var n int
			found, n, err = captureData(f)
			if err != nil || n == 0 {
				return fmt.Errorf("%s: %d frames, %v", p, n, err)
			}
			frames += n
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			found = hostData(b)
		}
		if len(found) > 0 {
			t.Errorf("%s holds host data: %q", p, found[:min(5, len(found))])
		}
		return nil
	})
	// 21 files, 6 of them captures: a checkout that lacks any fails.
	if err != nil || files != 21 || frames == 0 {
		t.Fatalf("%s: %v, %d files, %d frames; want 21 files and frames", recordedM01, err, files, frames)
	}
}

// Each kind of host data is found, and the lab's own text is not.
func TestHostData(t *testing.T) {
	for _, s := range []string{"x.tail1234.ts.net", "-----BEGIN OPENSSH PRIVATE KEY-----", "ssh-ed25519 AAAA", "ecdsa-sha2-nistp256 AAAA",
		"ghp_abc", "gho_abc", "github_pat_abc", "hf_abc", "/home/u/x", "/root/x", "from 192.0.2.7", "via fe80::1", "to 2001:db8::7",
		"at [fe80::1]:5060", "at fe80::1:", "by someone@example.org", "link/ether 02:42:ac:11:00:02", "HWaddr 02-42-AC-11-00-02"} {
		if got := hostData([]byte(s)); len(got) == 0 {
			t.Errorf("hostData(%q) found nothing", s)
		}
	}
	for _, s := range []string{"sip:ua-a@10.77.0.21:5060", "12:34:56.789", "rx @avg=64.0Kbps", "at 16kHz", "mac 52:54:00:12:34:56"} {
		if got := hostData([]byte(s)); len(got) > 0 {
			t.Errorf("hostData(%q) = %q, want nothing", s, got)
		}
	}
}

// A WAV file with a chunk other than fmt and data is found.
func TestWAVData(t *testing.T) {
	chunk := func(id, data string) string {
		n := make([]byte, 4)
		binary.LittleEndian.PutUint32(n, uint32(len(data)))
		return id + string(n) + data
	}
	wav := func(chunks ...string) []byte { return []byte(chunk("RIFF", "WAVE"+strings.Join(chunks, ""))) }
	if got := wavData(wav(chunk("fmt ", "0123456789abcdef"), chunk("data", "\x00\x01"))); len(got) > 0 {
		t.Errorf("fmt and data: %q, want nothing", got)
	}
	if got := wavData(wav(chunk("fmt ", "0123456789abcdef"), chunk("LIST", "INFOISFT"), chunk("data", ""))); len(got) == 0 {
		t.Error("a LIST chunk is not found")
	}
}

// Each kind of frame that is not the lab's is found.
func TestFrameData(t *testing.T) {
	lab := net.HardwareAddr{0x52, 0x54, 0, 1, 2, 3}
	udp := func(src, dst net.IP, payload string, mac net.HardwareAddr) []gopacket.SerializableLayer {
		u := &layers.UDP{SrcPort: 5060, DstPort: 5060}
		ip := &layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: src, DstIP: dst}
		_ = u.SetNetworkLayerForChecksum(ip)
		return []gopacket.SerializableLayer{&layers.Ethernet{SrcMAC: mac, DstMAC: lab, EthernetType: layers.EthernetTypeIPv4}, ip, u, gopacket.Payload(payload)}
	}
	in, out := net.IP{10, 77, 0, 21}, net.IP{192, 0, 2, 7}
	ip6 := &layers.IPv6{Version: 6, NextHeader: layers.IPProtocolUDP, HopLimit: 64, SrcIP: net.ParseIP("fe80::1"), DstIP: net.ParseIP("fe80::2")}
	u6 := &layers.UDP{SrcPort: 1, DstPort: 2}
	_ = u6.SetNetworkLayerForChecksum(ip6)
	arp := func(src net.IP, mac net.HardwareAddr) []gopacket.SerializableLayer {
		return []gopacket.SerializableLayer{&layers.Ethernet{SrcMAC: lab, DstMAC: net.HardwareAddr{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, EthernetType: layers.EthernetTypeARP},
			&layers.ARP{AddrType: layers.LinkTypeEthernet, Protocol: layers.EthernetTypeIPv4, HwAddressSize: 6, ProtAddressSize: 4, Operation: layers.ARPRequest,
				SourceHwAddress: mac, SourceProtAddress: src.To4(), DstHwAddress: make(net.HardwareAddr, 6), DstProtAddress: in.To4()}}
	}
	for name, tc := range map[string]struct {
		frame []gopacket.SerializableLayer
		bad   bool
	}{
		"lab UDP":         {udp(in, in, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", lab), false},
		"outside address": {udp(in, out, "", lab), true},
		"host MAC":        {udp(in, in, "", net.HardwareAddr{2, 0, 0, 0, 0, 1}), true},
		"payload":         {udp(in, in, "Via: x.example.ts.net", lab), true},
		"IPv6":            {[]gopacket.SerializableLayer{&layers.Ethernet{SrcMAC: lab, DstMAC: lab, EthernetType: layers.EthernetTypeIPv6}, ip6, u6}, true},
		"lab ARP":         {arp(in, lab), false},
		"ARP outside":     {arp(out, lab), true},
		"ARP host MAC":    {arp(in, net.HardwareAddr{2, 0, 0, 0, 0, 1}), true},
		"IPv4 TCP": {[]gopacket.SerializableLayer{&layers.Ethernet{SrcMAC: lab, DstMAC: lab, EthernetType: layers.EthernetTypeIPv4},
			&layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolTCP, SrcIP: in, DstIP: in}, gopacket.Payload(make([]byte, 20))}, true},
		"bytes after": {udp(in, in, "", lab), true},
	} {
		buf := gopacket.NewSerializeBuffer()
		if err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, tc.frame...); err != nil {
			t.Fatal(err)
		}
		frame := buf.Bytes()
		// Ethernet pads a short frame with zeros, which pass.
		if name == "bytes after" {
			frame = append(frame, 'x')
		} else {
			frame = append(frame, make([]byte, 4)...)
		}
		got := frameData(gopacket.NewPacket(frame, layers.LinkTypeEthernet, gopacket.Default))
		if (len(got) > 0) != tc.bad {
			t.Errorf("%s: %q, want host data %v", name, got, tc.bad)
		}
	}
}
