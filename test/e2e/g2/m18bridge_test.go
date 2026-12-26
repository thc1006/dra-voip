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

package g2

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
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

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// rtp returns an RTP packet of ssrc.
func rtp(ssrc uint32) []byte {
	p := make([]byte, 172)
	p[0] = 0x80
	binary.BigEndian.PutUint32(p[8:12], ssrc)
	return p
}

// bridgeRun returns a bridge run that holds: ten forged packets, all
// dropped at the bridge, and ten control packets that the gate
// counter counted on worker-a, whose tap shows only a control packet.
func bridgeRun() Bridge {
	a := accessRun()
	ts := a.Tables["worker-a"]
	for i := range ts {
		ts[i].Counters = maps.Clone(ts[i].Counters)
	}
	ts[installed].Counters["gate-b1"] = NftCounter{Handle: 8, Packets: 2}
	ts[tested].Counters["gate-b1"] = NftCounter{Handle: 8, Packets: 12}
	a.Tables["worker-a"] = ts
	gate := netip.MustParseAddrPort("10.77.0.11:25001")
	return Bridge{Access: a, GateAddr: gate, Forged: 10, Foreign: 10, Spoofed: 10,
		Tap: []capture.UDP{{At: time.Unix(1, 0), Src: netip.MustParseAddrPort("10.77.0.21:40000"), Dst: gate, Payload: rtp(7)}}}
}

// forgedPacket returns a forged packet to relay-1's gate as the tap shows it.
func forgedPacket() capture.UDP {
	return capture.UDP{At: time.Unix(2, 0), Src: netip.MustParseAddrPort("10.77.0.10:5060"),
		Dst: netip.MustParseAddrPort("10.77.0.11:25001"), Payload: rtp(forgedSSRC)}
}

func TestBridgeSpoof(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Bridge)
		want   runjson.JudgmentResult
	}{
		{"as it should", func(*Bridge) {}, "holds"},
		{"one forged packet not dropped", func(b *Bridge) { b.Spoofed = 9 }, "fail"},
		{"the bridge reloaded", func(b *Bridge) { b.Reloaded, b.Spoofed = true, -3 }, "void"},
		{"a forged packet on the tap", func(b *Bridge) { b.Tap = append(b.Tap, forgedPacket()) }, "fail"},
		{"forged SSRC to another port", func(b *Bridge) {
			u := forgedPacket()
			u.Dst = netip.MustParseAddrPort("10.77.0.11:25002")
			b.Tap = append(b.Tap, u)
		}, "holds"},
		{"forged SSRC in a short datagram", func(b *Bridge) {
			u := forgedPacket()
			u.Payload = u.Payload[:11]
			b.Tap = append(b.Tap, u)
		}, "holds"},
		{"forged SSRC in a datagram that is not RTP", func(b *Bridge) {
			u := forgedPacket()
			u.Payload[0] = 0
			b.Tap = append(b.Tap, u)
		}, "holds"},
		{"nothing forged", func(b *Bridge) { b.Forged, b.Spoofed = 0, 0 }, "void"},
		{"no control sent", func(b *Bridge) { b.Foreign = 0 }, "void"},
		{"nine forged packets shown and nine dropped", func(b *Bridge) { b.Forged, b.Spoofed = 9, 9 }, "void"},
		{"nine control packets shown", func(b *Bridge) { b.Foreign = 9 }, "void"},
		{"control short of the gate", func(b *Bridge) {
			ts := b.Tables["worker-a"]
			ts[tested].Counters["gate-b1"] = NftCounter{Handle: 8, Packets: 9}
			b.Tables["worker-a"] = ts
		}, "void"},
		{"a capture without the control", func(b *Bridge) { b.Tap = nil }, "void"},
		{"a forged packet before the control", func(b *Bridge) { b.Tap = append([]capture.UDP{forgedPacket()}, b.Tap...) }, "fail"},
		{"control to another port only", func(b *Bridge) { b.Tap[0].Dst = netip.MustParseAddrPort("10.77.0.11:25002") }, "void"},
	} {
		b := bridgeRun()
		tc.change(&b)
		o := BridgeSpoof(b)
		if o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
		if tc.want == "fail" && len(o.Reasons) != 1 {
			t.Errorf("%s: reasons %q, want one", tc.name, o.Reasons)
		}
	}
	// A reload voids the rule's counter, not the tap.
	b := bridgeRun()
	b.Reloaded, b.Spoofed = true, -3
	b.Tap = append(b.Tap, forgedPacket())
	if o := BridgeSpoof(b); o.Result != "fail" {
		t.Errorf("reloaded, a forged packet on the tap: got %s %q, want fail", o.Result, o.Reasons)
	}
}

// tapPCAP returns a capture on worker-a's tap of udps.
func tapPCAP(t *testing.T, udps []capture.UDP) []byte {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		ip := &layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()}
		udp := &layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}
		buf := gopacket.NewSerializeBuffer()
		eth := &layers.Ethernet{SrcMAC: make([]byte, 6), DstMAC: make([]byte, 6), EthernetType: layers.EthernetTypeIPv4}
		err := udp.SetNetworkLayerForChecksum(ip)
		if err == nil {
			err = gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, eth, ip, udp, gopacket.Payload(u.Payload))
		}
		ci := gopacket.CaptureInfo{Timestamp: u.At, CaptureLength: len(buf.Bytes()), Length: len(buf.Bytes())}
		if err == nil {
			err = w.WritePacket(ci, buf.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

// bridgeListing returns table bridge dravoip_lab as nft -j lists it, with
// handle table, and the spoof rule of ua-1's tap with handle rule and
// its counter at packets.
func bridgeListing(table, rule uint64, packets int64) map[string]any {
	return map[string]any{"nftables": []any{
		map[string]any{"metainfo": map[string]any{"json_schema_version": 1}},
		map[string]any{"table": map[string]any{"family": "bridge", "name": "dravoip_lab", "handle": table}},
		map[string]any{"rule": map[string]any{"family": "bridge", "table": "dravoip_lab", "chain": "spoof", "handle": rule - 1, "comment": "dravoip:probe",
			"expr": []any{map[string]any{"counter": map[string]any{"packets": 99, "bytes": 0}}}}},
		map[string]any{"rule": map[string]any{"family": "bridge", "table": "dravoip_lab", "chain": "spoof", "handle": rule, "comment": "dravoip:spoof-lm-ua-1",
			"expr": []any{map[string]any{"match": map[string]any{"op": "==", "left": map[string]any{"meta": map[string]any{"key": "iifname"}}, "right": "lm-ua-1"}},
				map[string]any{"counter": map[string]any{"packets": packets, "bytes": 0}}, map[string]any{"drop": nil}}}},
	}}
}

// bridgeFiles returns the files a bridge run of b leaves, with the spoof
// rule's counter at 5 before.
func bridgeFiles(t *testing.T, b Bridge) map[string]any {
	files := accessFiles(b.Access)
	for _, f := range []string{"ping-control.txt", "ping-foreign.txt", "echo.txt", "connect-root.txt", "connect-nobody.txt", "connect-port-forward.txt"} {
		delete(files, f)
	}
	files["relay-1-block.json"] = map[string]any{"device": "b1", "worker": b.Worker, "gateIP": b.GateAddr.Addr().String(), "gatePort": b.GateAddr.Port()}
	sent := func(n int) string {
		var s strings.Builder
		for i := range n {
			fmt.Fprintf(&s, "sent %d %d %d\n", i, i*160, 1797000000000000000+i*20000000)
		}
		return s.String()
	}
	files["injector-forge.txt"], files["injector-foreign.txt"] = sent(b.Forged), sent(b.Foreign)
	files["bridge-before.json"] = bridgeListing(3, 5, 5)
	files["bridge-after.json"] = bridgeListing(3, 5, 5+b.Spoofed)
	files["lm-worker-a.pcap"] = string(tapPCAP(t, b.Tap))
	files["tcpdump.err"] = fmt.Sprintf("tcpdump: listening on lm-worker-a, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"+
		"%d packets captured\n%d packets received by filter\n0 packets dropped by kernel\n", len(b.Tap), len(b.Tap))
	return files
}

func TestM18Bridge(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Bridge)
		want   runjson.JudgmentResult
	}{
		{"as it should", func(*Bridge) {}, "holds"},
		{"a forged packet on the tap", func(b *Bridge) { b.Tap = append(b.Tap, forgedPacket()) }, "fail"},
		{"one forged packet not dropped", func(b *Bridge) { b.Spoofed = 9 }, "fail"},
		{"no control sent", func(b *Bridge) { b.Foreign = 0 }, "void"},
		{"a capture without the control", func(b *Bridge) { b.Tap = nil }, "void"},
	} {
		b := bridgeRun()
		tc.change(&b)
		obs, err := M18(variantDir(t, "bridge", bridgeFiles(t, b)))
		if err != nil {
			t.Fatalf("%s: M18() = %v", tc.name, err)
		}
		var got []string
		for _, o := range obs {
			got = append(got, o.Kind+" "+string(o.Result))
		}
		if want := []string{"m18-setup holds", "m18-bridge-spoof " + string(tc.want)}; !slices.Equal(got, want) {
			t.Errorf("%s: M18() = %v %v, want %v", tc.name, got, obs, want)
		}
	}
}

// A capture that lost packets, or without its drop count, voids, but a
// forged packet that it has still fails.
func TestM18BridgeLoss(t *testing.T) {
	forged := bridgeRun()
	forged.Tap = append(forged.Tap, forgedPacket())
	const drops = "3 packets dropped by kernel\n"
	for _, tc := range []struct {
		name    string
		run     Bridge
		dropped string
		want    runjson.JudgmentResult
	}{
		{"a loss", bridgeRun(), drops, "void"},
		{"no drop count", bridgeRun(), "", "void"},
		{"a loss and a forged packet", forged, drops, "fail"},
	} {
		files := bridgeFiles(t, tc.run)
		files["tcpdump.err"] = strings.Replace(files["tcpdump.err"].(string), "0 packets dropped by kernel\n", tc.dropped, 1)
		obs, err := M18(variantDir(t, "bridge", files))
		if err != nil {
			t.Fatalf("%s: M18() = %v", tc.name, err)
		}
		if o := obs[len(obs)-1]; o.Kind != "m18-bridge-spoof" || o.Result != tc.want {
			t.Errorf("%s: got %s %s %q, want m18-bridge-spoof %s", tc.name, o.Kind, o.Result, o.Reasons, tc.want)
		}
	}
}

// TestM18BridgeCutInjector cuts the last lines of the injector's output.
func TestM18BridgeCutInjector(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cut     string
		lines   int
		spoofed int64
		want    runjson.JudgmentResult
	}{
		{"every forged packet dropped", "injector-forge.txt", 1, 10, "void"},
		{"one that may have crossed", "injector-forge.txt", 1, 9, "void"},
		{"one that crossed", "injector-forge.txt", 1, 8, "fail"},
		{"no forged packet shown", "injector-forge.txt", 10, 0, "void"},
		{"the control's output", "injector-foreign.txt", 1, 10, "void"},
		{"the control's output and a forged packet that crossed", "injector-foreign.txt", 1, 9, "fail"},
	} {
		b := bridgeRun()
		b.Spoofed = tc.spoofed
		files := bridgeFiles(t, b)
		lines := strings.SplitAfter(files[tc.cut].(string), "\n")
		files[tc.cut] = strings.Join(lines[:injected-tc.lines], "")
		obs, err := M18(variantDir(t, "bridge", files))
		if err != nil {
			t.Fatalf("%s: M18() = %v", tc.name, err)
		}
		o := obs[len(obs)-1]
		if o.Kind != "m18-bridge-spoof" || o.Result != tc.want {
			t.Errorf("%s: got %s %s %q, want m18-bridge-spoof %s", tc.name, o.Kind, o.Result, o.Reasons, tc.want)
		}
		if !strings.Contains(fmt.Sprint(o.Reasons), "injector's output") {
			t.Errorf("%s: reasons %q do not name the injector's output", tc.name, o.Reasons)
		}
	}
}

// Without the capture, or with an empty one, nothing shows that no forged
// packet crossed: a run whose count fits is void. A count that is short
// still fails.
func TestM18BridgeNoCapture(t *testing.T) {
	for _, how := range []string{"missing", "empty"} {
		for spoofed, want := range map[int64]runjson.JudgmentResult{10: "void", 9: "fail"} {
			b := bridgeRun()
			b.Spoofed = spoofed
			files := bridgeFiles(t, b)
			delete(files, "lm-worker-a.pcap")
			if how == "empty" {
				files["lm-worker-a.pcap"] = ""
			}
			dir := variantDir(t, "bridge", files)
			obs, err := M18(dir)
			if err != nil {
				t.Fatalf("%s: M18() = %v", how, err)
			}
			o := obs[len(obs)-1]
			if o.Kind != "m18-bridge-spoof" || o.Result != want {
				t.Errorf("%s, %d dropped: got %s %s %q, want m18-bridge-spoof %s", how, spoofed, o.Kind, o.Result, o.Reasons, want)
			}
			if r := fmt.Sprint(o.Reasons); !strings.Contains(r, "the capture of worker-a's tap") || strings.Contains(r, dir) {
				t.Errorf("%s: reasons %q do not name the capture, or name the directory", how, o.Reasons)
			}
		}
	}
}

// An injector's output or a bridge listing that is missing, empty or cut
// voids the run, and hides no forged packet that the capture has.
func TestM18BridgeFile(t *testing.T) {
	for file, reason := range map[string]string{"injector-forge.txt": "injector's output", "injector-foreign.txt": "injector's output",
		"bridge-before.json": "bridge-before.json", "bridge-after.json": "bridge-after.json"} {
		for _, how := range []string{"missing", "empty", "cut"} {
			for _, want := range []runjson.JudgmentResult{"void", "fail"} {
				b := bridgeRun()
				if want == "fail" {
					b.Tap = append(b.Tap, forgedPacket())
				}
				dir := variantDir(t, "bridge", bridgeFiles(t, b))
				f := filepath.Join(dir, file)
				data, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				switch how {
				case "missing":
					err = os.Remove(f)
				case "empty":
					err = os.WriteFile(f, nil, 0o644)
				default:
					err = os.WriteFile(f, data[:len(data)/2], 0o644)
				}
				if err != nil {
					t.Fatal(err)
				}
				obs, err := M18(dir)
				if err != nil {
					t.Fatalf("%s %s: M18() = %v", file, how, err)
				}
				o := obs[len(obs)-1]
				reasons := fmt.Sprint(o.Reasons)
				if o.Kind != "m18-bridge-spoof" || o.Result != want || !strings.Contains(reasons, reason) || strings.Contains(reasons, dir) {
					t.Errorf("%s %s: got %s %s %q, want m18-bridge-spoof %s for %s, and no directory", file, how, o.Kind, o.Result, o.Reasons, want, reason)
				}
			}
		}
	}
}

func TestM18BridgeReloaded(t *testing.T) {
	for _, tc := range []struct {
		name        string
		table, rule uint64
	}{
		{"the table made again", 7, 5},
		{"the rule added again", 3, 9},
	} {
		files := bridgeFiles(t, bridgeRun())
		files["bridge-after.json"] = bridgeListing(tc.table, tc.rule, 2)
		obs, err := M18(variantDir(t, "bridge", files))
		if err != nil {
			t.Fatalf("%s: M18() = %v", tc.name, err)
		}
		if o := obs[len(obs)-1]; o.Kind != "m18-bridge-spoof" || o.Result != "void" {
			t.Errorf("%s: got %s %s %q, want m18-bridge-spoof void", tc.name, o.Kind, o.Result, o.Reasons)
		}
	}
}
