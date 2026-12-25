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

package g0a

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestTcpdumpFrames(t *testing.T) {
	const ready = "pid 42\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"
	const counts = "1 packet captured\n1 packet received by filter\n0 packets dropped by kernel\n"
	for _, tc := range []struct {
		name, stderr, exit, wantErr string
	}{
		{"singular", ready + counts, "0\n", ""},
		{"CRLF", strings.ReplaceAll(ready+counts, "\n", "\r\n"), "0\r\n", ""},
		{"no interface drops", ready + counts + "0 packets dropped by interface\n", "0", ""},
		{"no listening line", "pid 42\n", "0", "no listening line"},
		{"never listening", counts, "0", "count before the listening line"},
		{"listening in an error", "could not start tcpdump: listening on br0\n" + counts, "0", "count before the listening line"},
		{"listening twice", ready + ready + counts, "0", "more than one listening line"},
		{"counts before listening", counts + ready, "0", "count before the listening line"},
		{"no kernel drops", ready + "1 packet captured\n1 packet received by filter\n", "0", "no kernel drop count"},
		{"kernel drops", ready + "1 packet captured\n2 packets received by filter\n1 packet dropped by kernel\n", "0", "kernel drop count is 1"},
		{"two kernel drop counts", ready + counts + "1 packet dropped by kernel\n", "0", `more than one tcpdump "dropped by kernel" count`},
		{"unreadable kernel drops", ready + counts + "? packets dropped by kernel\n", "0", "malformed"},
		{"unreadable interface drops", ready + counts + "? packets dropped by interface\n", "0", "malformed"},
		{"unreadable received count", ready + counts + "? packets received by filter\n", "0", "malformed"},
		{"interface drops", ready + counts + "1 packet dropped by interface\n", "0", "interface drop count is 1"},
		{"no captured count", ready + "1 packet received by filter\n0 packets dropped by kernel\n", "0", "no captured count"},
		{"two captured counts", ready + counts + "1 packet captured\n", "0", `more than one tcpdump "captured" count`},
		{"no received count", ready + "1 packet captured\n0 packets dropped by kernel\n", "0", "no received count"},
		// A G0a capture of 2026-12-05: one packet passed the filter but was
		// still unread when tcpdump stopped.
		{"received, not captured", "pid 880127\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n" +
			"4123 packets captured\n4124 packets received by filter\n0 packets dropped by kernel\n", "0\n", "captured 4123 of the 4124 packets"},
		{"count out of range", ready + strings.Repeat("9", 32) + " packets captured\n0 packets dropped by kernel\n", "0", "out of range"},
		{"tcpdump failed", ready + counts, "1\n", "exit"},
		{"exit status 01", ready + counts, "01\n", "exit"},
		{"no exit status", ready + counts, "", "exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "tcpdump.stderr", tc.stderr)
			writeFile(t, dir, "tcpdump.exit", tc.exit)
			frames, err := tcpdumpFrames(dir)
			if tc.wantErr == "" {
				if err != nil || frames != 1 {
					t.Errorf("got %d frames, %v; want 1", frames, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("got %d frames, %v; want an error with %q", frames, err, tc.wantErr)
			}
		})
	}
}

// The counts of a capture on lo, whose filter receives each packet twice.
func TestTcpdumpLoopbackStats(t *testing.T) {
	const lo = "tcpdump: listening on lo, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n139 packets captured\n278 packets received by filter\n"
	if n, err := TcpdumpLoopbackStats(lo + "0 packets dropped by kernel\n"); err != nil || n != 139 {
		t.Errorf("TcpdumpLoopbackStats() = %d, %v; want 139 frames", n, err)
	}
	if _, err := TcpdumpLoopbackStats(lo + "2 packets dropped by kernel\n"); err == nil || !strings.Contains(err.Error(), "drop count is 2") {
		t.Errorf("TcpdumpLoopbackStats() with drops: %v", err)
	}
}

// ngSizesRun lays out the capture directory of a run whose tcpdump
// captured frames frames.
func ngSizesRun(t *testing.T, frames int) (string, *pcapFile) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "capture/tcpdump.stderr", strings.ReplaceAll(tcpdumpStderr, "3 packets", fmt.Sprintf("%d packets", frames)))
	writeFile(t, dir, "capture/tcpdump.exit", "0\n")
	return dir, newPcapFileAt(t, filepath.Join(dir, "capture/bridge.pcap"))
}

func TestMeasureNGSizes(t *testing.T) {
	offer := ng(ngKam, ngRelay1, "o1", ngCmd("offer"))
	// Neither a call nor a command the smoke check knows is needed.
	ping := ng(ngKam, ngRelay2, "p1", "d7:command4:pinge")
	long := ng(ngKam, ngRelay2, "q1", "d7:command9:new query3:pad240:"+strings.Repeat("x", 240)+"e")
	frags := fragments(t, long.Src, long.Dst, long.Payload, 108)
	dir, p := ngSizesRun(t, 8+len(frags))
	var at []time.Time
	p.udp(ngRelay1, ngKam, []byte("not NG"))
	p.udp(offer.Src, offer.Dst, offer.Payload)
	at = append(at, p.at)
	p.udp(ngKam, netip.AddrPortFrom(ngRelay2.Addr(), 20040), []byte("not an NG port"))
	// A retransmission is a request, but not another command.
	p.udp(offer.Src, offer.Dst, offer.Payload)
	at = append(at, p.at)
	p.udp(sipA, ngRelay1, []byte("not Kamailio"))
	p.udp(ngKam, sipA, []byte("not a relay"))
	p.ipFrame(frags[0])
	p.udp(ping.Src, ping.Dst, ping.Payload)
	at = append(at, p.at)
	for _, f := range frags[1:] {
		p.ipFrame(f)
	}
	at = append(at, p.at)
	p.udp(ping.Src, ping.Dst, ping.Payload)
	at = append(at, p.at)

	got, err := MeasureNGSizes(dir, topology.G0a())
	want := NGSizes{
		NGRequests: []NGRequest{
			{At: at[0].UTC(), Relay: "relay-1", Command: "offer", Bytes: len(offer.Payload)},
			{At: at[1].UTC(), Relay: "relay-1", Command: "offer", Bytes: len(offer.Payload)},
			{At: at[2].UTC(), Relay: "relay-2", Command: "ping", Bytes: len(ping.Payload)},
			{At: at[3].UTC(), Relay: "relay-2", Command: "new query", Bytes: len(long.Payload)},
			{At: at[4].UTC(), Relay: "relay-2", Command: "ping", Bytes: len(ping.Payload)},
		},
		NGCommands: 3,
		MaxBytes:   len(long.Payload),
	}
	// == on At also checks that it is in UTC, as run.json needs.
	if err != nil || !slices.Equal(got.NGRequests, want.NGRequests) || got.NGCommands != want.NGCommands || got.MaxBytes != want.MaxBytes {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
}

func TestMeasureNGSizesBadRequest(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"no cookie", "d7:command4:pinge"},
		{"no command", "secret d7:call-id7:privatee"},
		{"nested command", "secret d7:commandli1eee"},
		{"repeated key", "secret d7:command4:ping7:private1:a7:private1:be"},
		{"empty command", "secret d7:command0:e"},
		{"blank command", "secret d7:command2:  e"},
		{"invalid UTF-8", "secret d7:command1:\xffe"},
		{"control character", "secret d7:command2:p\ne"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, p := ngSizesRun(t, 2)
			p.udp(ngKam, ngRelay1, []byte("p d7:command4:pinge"))
			p.udp(ngKam, ngRelay2, []byte(tc.body))
			got, err := MeasureNGSizes(dir, topology.G0a())
			if err == nil || !strings.Contains(err.Error(), "UDP datagram 2 to relay-2") ||
				strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "secret") || got.NGRequests != nil {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestMeasureNGSizesIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name    string
		add     func(*pcapFile)
		wantErr string
	}{
		{"partial record", func(p *pcapFile) {
			if _, err := p.f.Write([]byte{1, 2}); err != nil {
				p.t.Fatal(err)
			}
		}, "ends inside a record"},
		{"lost fragment", func(p *pcapFile) {
			p.ipFrame(fragments(p.t, ngKam, ngRelay1, make([]byte, 200), 108)[0])
		}, "1 fragments not put together"},
		{"cut frame", func(p *pcapFile) {
			f := fragments(p.t, ngKam, ngRelay1, make([]byte, 40), 100)[0]
			p.ipFrame(f[:len(f)-1])
		}, "1 frames cut short"},
		{"lost frame", func(*pcapFile) {}, "tcpdump captured 2 frames, bridge.pcap holds 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, p := ngSizesRun(t, 2)
			p.udp(ngKam, ngRelay1, []byte("p d7:command4:pinge"))
			tc.add(p)
			got, err := MeasureNGSizes(dir, topology.G0a())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got.NGRequests != nil {
				t.Errorf("got %+v, %v; want an error with %q", got, err, tc.wantErr)
			}
		})
	}
}

func TestMeasureNGSizesNoRequests(t *testing.T) {
	dir, p := ngSizesRun(t, 1)
	p.udp(ngRelay1, ngKam, []byte("p d6:result4:ponge"))
	got, err := MeasureNGSizes(dir, topology.G0a())
	if err == nil || !strings.Contains(err.Error(), "no NG requests") || got.NGRequests != nil {
		t.Errorf("got %+v, %v", got, err)
	}
}
