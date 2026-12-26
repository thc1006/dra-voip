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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

func TestQueryRefusesUnseen(t *testing.T) {
	ngquery := filepath.Join(t.TempDir(), "ngquery")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", ngquery, "github.com/thc1006/dra-voip/test/media/cmd/ngquery").CombinedOutput(); err != nil {
		t.Fatalf("go build ngquery: %v\n%s", err, out)
	}
	peer, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer func() {
		_ = peer.Close()
		wg.Wait()
	}()
	// The gate's part: each request in got, then a reply ok.
	got := make(chan []byte, 10)
	wg.Go(func() {
		b := make([]byte, 65536)
		for {
			n, from, err := peer.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			got <- bytes.Clone(b[:n])
			cookie, _, _ := bytes.Cut(b[:n], []byte(" "))
			_, _ = peer.WriteToUDPAddrPort(ngMsg(string(cookie), "result", "ok"), from)
		}
	})
	relay := peer.LocalAddr().(*net.UDPAddr).AddrPort()
	dir := t.TempDir()
	pcap := writeNG(t, dir, relay)
	calls := []string{"other-relay", "never-offered", "seen"}
	var sent []byte
	for _, call := range calls {
		var stderr strings.Builder
		code := run(t.Context(), []string{"query", "-capture", pcap, "-relay", relay.String(), "-claim", "claim-1", "-epoch", "e1",
			"-call", call, "-out", dir, ngquery}, io.Discard, &stderr)
		var req []byte
		select {
		case req = <-got:
			sent = req
		default:
		}
		if want := call == "seen"; (code == 0) != want || (req != nil) != want {
			t.Errorf("%s: exit %d, %q, sent %q; want a query sent %t", call, code, stderr.String(), req, want)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "queries", "queries.jsonl"))
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if err != nil || len(lines) != len(calls) {
		t.Fatalf("records %q (%v), want one for each of %q", b, err, calls)
	}
	for i, l := range lines {
		var r queryRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil || r.CallID != calls[i] || r.Relay != relay.String() {
			t.Fatalf("record %d %s (%v), want call %q", i, l, err, calls)
		}
		if calls[i] != "seen" {
			if r.Refused == "" || r.RequestID != "" || r.Reply != nil {
				t.Errorf("%s: record %s, want a refusal and no query", r.CallID, l)
			}
			continue
		}
		_, req := ngDict(sent)
		want := map[string]any{"command": "query", "call-id": "seen", "from-tag": "tag-seen", "dra-proto": "2",
			"dra-claim-uid": "claim-1", "dra-relay-epoch": "e1", "dra-request-id": r.RequestID}
		if !maps.Equal(req, want) || r.RequestID == "" || string(r.Reply) != "d6:result2:oke" || r.Refused != "" {
			t.Errorf("seen: sent %v and kept %s, want %v and the reply", req, l, want)
		}
	}
}

func TestQueryKeepsError(t *testing.T) {
	relay := netip.MustParseAddrPort("10.89.0.11:25001")
	dir := t.TempDir()
	args := []string{"query", "-capture", writeNG(t, dir, relay), "-relay", relay.String(), "-claim", "claim-1", "-epoch", "e1",
		"-call", "seen", "-out", dir, "false"}
	var stderr strings.Builder
	code := run(t.Context(), args, io.Discard, &stderr)
	b, err := os.ReadFile(filepath.Join(dir, "queries", "queries.jsonl"))
	var r queryRecord
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if code != 1 || err != nil || r.Error == "" || r.RequestID == "" || r.Reply != nil {
		t.Errorf("exit %d, %q, record %s (%v); want 1 and a record of the error", code, stderr.String(), b, err)
	}
}
