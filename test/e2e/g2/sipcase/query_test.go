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

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// ngMsg is an NG message of cookie and the keys and values kv.
func ngMsg(cookie string, kv ...string) []byte {
	b := []byte(cookie + " d")
	for _, s := range kv {
		b = fmt.Appendf(b, "%d:%s", len(s), s)
	}
	return append(b, 'e')
}

// writeNG writes to a pcap file in dir Kamailio's offers to relay and to
// another relay and their replies, and returns the file. Call seen is
// the one offer to relay under claim-1 and epoch e1 answered ok.
func writeNG(t *testing.T, dir string, relay netip.AddrPort) string {
	t.Helper()
	kam, other := netip.MustParseAddrPort("10.89.0.4:40000"), netip.MustParseAddrPort("10.89.0.12:25001")
	offer := func(cookie, call, claim, epoch string) []byte {
		return ngMsg(cookie, "call-id", call, "command", "offer", "dra-claim-uid", claim, "dra-relay-epoch", epoch, "from-tag", "tag-"+call)
	}
	ok := func(cookie string) []byte { return ngMsg(cookie, "result", "ok") }
	udps := []capture.UDP{
		{Src: kam, Dst: other, Payload: offer("1", "other-relay", "claim-1", "e1")},
		{Src: other, Dst: kam, Payload: ok("1")},
		{Src: relay, Dst: kam, Payload: ok("1")},
		{Src: kam, Dst: relay, Payload: ngMsg("2", "call-id", "deleted", "command", "delete", "dra-claim-uid", "claim-1", "dra-relay-epoch", "e1", "from-tag", "tag-deleted")},
		{Src: relay, Dst: kam, Payload: ok("2")},
		{Src: kam, Dst: relay, Payload: offer("3", "old-epoch", "claim-1", "e0")},
		{Src: relay, Dst: kam, Payload: ok("3")},
		{Src: kam, Dst: relay, Payload: offer("4", "other-claim", "claim-0", "e1")},
		{Src: relay, Dst: kam, Payload: ok("4")},
		// Replies ok with the cookie of an offer they do not answer, from
		// relay above and from another relay or to another host here.
		{Src: kam, Dst: relay, Payload: offer("5", "refused", "claim-1", "e1")},
		{Src: relay, Dst: kam, Payload: ngMsg("5", "error-reason", "admission closed", "result", "error")},
		{Src: other, Dst: kam, Payload: ok("5")},
		{Src: relay, Dst: other, Payload: ok("5")},
		{Src: kam, Dst: relay, Payload: offer("6", "seen", "claim-1", "e1")},
		{Src: relay, Dst: kam, Payload: ok("6")},
	}
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		frame := gopacket.NewSerializeBuffer()
		err := gopacket.SerializeLayers(frame, gopacket.SerializeOptions{FixLengths: true},
			&layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 1}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 2}, EthernetType: layers.EthernetTypeIPv4},
			&layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()},
			&layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}, gopacket.Payload(u.Payload))
		n := len(frame.Bytes())
		if err == nil {
			err = w.WritePacket(gopacket.CaptureInfo{Length: n, CaptureLength: n}, frame.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "ng.pcap")
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestOffered(t *testing.T) {
	relay := netip.MustParseAddrPort("10.89.0.11:25001")
	pcap := writeNG(t, t.TempDir(), relay)
	for _, c := range []struct{ call, tag string }{
		{"other-relay", ""},
		{"never-offered", ""},
		{"deleted", ""},
		{"old-epoch", ""},
		{"other-claim", ""},
		{"refused", ""},
		{"seen", "tag-seen"},
	} {
		tag, err := offered(pcap, relay, "claim-1", "e1", c.call)
		if tag != c.tag || (err == nil) != (c.tag != "") {
			t.Errorf("%s: from-tag %q, error %v; want %q", c.call, tag, err, c.tag)
		}
	}
	if _, err := offered(filepath.Join(t.TempDir(), "none.pcap"), relay, "claim-1", "e1", "seen"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no capture: error %v, want %v", err, fs.ErrNotExist)
	}
}
