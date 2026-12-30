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
	"encoding/json"
	"errors"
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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// The call and the number of datagrams of the bridge capture fixture, a
// lab check run's, and where Kamailio sent its requests.
const (
	lab5aCall   = "PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi"
	lab5aFrames = 17
)

var (
	lab5aKamailio = netip.MustParseAddr("10.77.0.10")
	lab5aGate     = netip.MustParseAddrPort("10.77.0.11:16450")
)

func lab5aUDP(t *testing.T) []capture.UDP {
	t.Helper()
	udps, _, err := capture.ReadUDP("../../media/g0b/testdata/g2-sip-ng.pcap")
	if err != nil {
		t.Fatal(err)
	}
	return udps
}

func TestKamailioRequests(t *testing.T) {
	udps := lab5aUDP(t)
	reqs, err := KamailioRequests(udps, lab5aKamailio, lab5aGate, lab5aCall)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range reqs {
		got = append(got, fmt.Sprint(r.Value["command"]))
	}
	if strings.Join(got, " ") != "offer answer delete" {
		t.Errorf("requests %v, want offer, answer and delete", got)
	}
	// Kamailio's retransmission keeps the cookie.
	i := slices.IndexFunc(udps, func(u capture.UDP) bool { return u.Dst == lab5aGate })
	again := append(slices.Clone(udps), udps[i])
	if reqs, err := KamailioRequests(again, lab5aKamailio, lab5aGate, lab5aCall); err != nil || len(reqs) != 3 {
		t.Errorf("with a retransmission: %d requests, error %v; want 3", len(reqs), err)
	}
	other := udps[i]
	other.Src, other.Payload = netip.MustParseAddrPort("10.77.0.21:40000"), append([]byte("q"), other.Payload...)
	if reqs, err := KamailioRequests(append(again, other), lab5aKamailio, lab5aGate, lab5aCall); err != nil || len(reqs) != 3 {
		t.Errorf("with a request from another host: %d requests, error %v; want 3", len(reqs), err)
	}
	for _, tc := range []struct {
		name string
		gate netip.AddrPort
		call string
		want int
	}{
		{"another gate", netip.MustParseAddrPort("10.77.0.12:16439"), lab5aCall, 0},
		{"another call", lab5aGate, "c2", 0},
	} {
		if reqs, err := KamailioRequests(udps, lab5aKamailio, tc.gate, tc.call); err != nil || len(reqs) != tc.want {
			t.Errorf("%s: %d requests, error %v; want %d", tc.name, len(reqs), err, tc.want)
		}
	}
	for name, payload := range map[string][]byte{"cut short": []byte("0_1 d7:command5:offer"), "with bytes after it": append(slices.Clone(udps[i].Payload), 'x')} {
		bad := udps[i]
		bad.Payload = payload
		if _, err := KamailioRequests([]capture.UDP{bad}, lab5aKamailio, lab5aGate, lab5aCall); err == nil {
			t.Errorf("a request %s: no error", name)
		}
	}
}

// gateSent is what the gate sends RTPengine for reqs: each without its
// dra-* keys, under its own cookie.
func gateSent(reqs []ngstream.Message) []ngstream.Message {
	var sent []ngstream.Message
	for i, r := range reqs {
		v := maps.Clone(r.Value)
		maps.DeleteFunc(v, func(k string, _ any) bool { return strings.HasPrefix(k, "dra-") })
		sent = append(sent, ngstream.Message{At: r.At, Cookie: fmt.Sprintf("bd84b48c13d892e0dfbd4010cffde4df-%d", i+1), Value: v})
	}
	return sent
}

func TestForwarded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(reqs, sent *[]ngstream.Message)
		want   string // results of offer, answer and delete
		notes  int
	}{
		{"holds", func(_, _ *[]ngstream.Message) {}, "holds holds holds", 0},
		{"the gate's own messages", func(_, sent *[]ngstream.Message) {
			*sent = append(*sent, ngstream.Message{Cookie: "c-9", Value: map[string]any{"command": "ping"}},
				ngstream.Message{Cookie: "c-10", Value: map[string]any{"command": "list"}})
		}, "holds holds holds", 2},
		{"an epoch left in the offer", func(reqs, sent *[]ngstream.Message) {
			(*sent)[0].Value["dra-relay-epoch"] = (*reqs)[0].Value["dra-relay-epoch"]
		}, "fail holds holds", 1},
		{"an entry changed", func(_, sent *[]ngstream.Message) { (*sent)[1].Value["sdp"] = "v=0" }, "holds fail holds", 1},
		{"an entry dropped", func(_, sent *[]ngstream.Message) { delete((*sent)[1].Value, "to-tag") }, "holds fail holds", 1},
		{"the delete not forwarded", func(_, sent *[]ngstream.Message) { *sent = (*sent)[:2] }, "holds holds fail", 0},
		{"the delete forwarded twice", func(_, sent *[]ngstream.Message) { *sent = append(*sent, (*sent)[2]) }, "holds holds fail", 0},
		{"no delete from Kamailio", func(reqs, sent *[]ngstream.Message) { *reqs, *sent = (*reqs)[:2], (*sent)[:2] }, "holds holds void", 0},
		{"missed, the delete not seen", func(_, sent *[]ngstream.Message) { *sent = (*sent)[:2] }, "void void void", 0},
		{"missed, the delete sent again by TCP", func(_, sent *[]ngstream.Message) { *sent = append(*sent, (*sent)[2]) }, "void void void", 0},
		{"missed, the delete forwarded twice", func(_, sent *[]ngstream.Message) {
			again := (*sent)[2]
			again.Cookie = "bd84b48c13d892e0dfbd4010cffde4df-9"
			*sent = append(*sent, again)
		}, "void void both", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reqs, err := KamailioRequests(lab5aUDP(t), lab5aKamailio, lab5aGate, lab5aCall)
			if err != nil {
				t.Fatal(err)
			}
			sent := gateSent(reqs)
			tc.change(&reqs, &sent)
			var missed error
			if strings.HasPrefix(tc.name, "missed") {
				missed = errors.New("the capture is not whole")
			}
			checks, notes := forwarded(reqs, sent, missed)
			var got []string
			for i, c := range checks {
				r := "holds"
				switch {
				case c.void != nil && c.err == nil:
					r = "void"
				case c.void == nil && c.err != nil:
					r = "fail"
				case c.void != nil:
					r = "both"
				}
				if c.id != "ng01-"+ng01Commands[i] {
					t.Errorf("check %d is %s", i, c.id)
				}
				got = append(got, r)
			}
			if strings.Join(got, " ") != tc.want || len(notes) != tc.notes {
				t.Errorf("results %v, notes %q; want %s and %d notes", got, notes, tc.want, tc.notes)
			}
		})
	}
}

func TestDRAKeys(t *testing.T) {
	src, dst := netip.MustParseAddrPort("127.0.0.1:40000"), netip.MustParseAddrPort("127.0.0.1:27805")
	ok := ngstream.Message{Cookie: "e-1", Value: map[string]any{"command": "offer"}}
	left := ngstream.Message{Cookie: "e-2", Value: map[string]any{"command": "offer", "dra-claim-uid": "u", "dra-relay-epoch": "e"}}
	if err := draKeys([]ngstream.Direction{{Src: src, Dst: dst, Messages: []ngstream.Message{ok}}}); err != nil {
		t.Errorf("no dra-* key: %v", err)
	}
	err := draKeys([]ngstream.Direction{{Src: src, Dst: dst, Messages: []ngstream.Message{ok}}, {Src: dst, Dst: src, Messages: []ngstream.Message{left}}})
	if want := "127.0.0.1:27805 to 127.0.0.1:40000 under cookie e-2 has dra-claim-uid\n127.0.0.1:27805 to 127.0.0.1:40000 under cookie e-2 has dra-relay-epoch"; fmt.Sprint(err) != want {
		t.Errorf("error %q, want %q", err, want)
	}
}

// segment is one TCP segment of a gate's connection to RTPengine on a
// node's loopback: from the gate if out, else from RTPengine. A lost
// one is not in the capture.
type segment struct {
	out      bool
	data     string
	lost     bool
	fin, rst bool
}

// backendPCAP returns a capture of the connection from port 40000 to
// RTPengine's port, which started on the open connection.
func backendPCAP(t *testing.T, port uint16, segs []segment) []byte {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	seq := map[bool]uint32{true: 1000, false: 5000}
	for i, s := range segs {
		ip := &layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolTCP, SrcIP: []byte{127, 0, 0, 1}, DstIP: []byte{127, 0, 0, 1}}
		tcp := &layers.TCP{SrcPort: 40000, DstPort: layers.TCPPort(port), Seq: seq[s.out], Ack: seq[!s.out], ACK: true, PSH: true, FIN: s.fin, RST: s.rst, Window: 65535}
		if !s.out {
			tcp.SrcPort, tcp.DstPort = tcp.DstPort, tcp.SrcPort
		}
		seq[s.out] += uint32(len(s.data))
		if s.lost {
			continue
		}
		buf := gopacket.NewSerializeBuffer()
		eth := &layers.Ethernet{SrcMAC: make([]byte, 6), DstMAC: make([]byte, 6), EthernetType: layers.EthernetTypeIPv4}
		err := tcp.SetNetworkLayerForChecksum(ip)
		if err == nil {
			err = gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, eth, ip, tcp, gopacket.Payload(s.data))
		}
		ci := gopacket.CaptureInfo{Timestamp: time.Date(2026, 12, 17, 4, 34, 37, i*1000, time.UTC), CaptureLength: len(buf.Bytes()), Length: len(buf.Bytes())}
		if err == nil {
			err = w.WritePacket(ci, buf.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

// forwardedSegments are what the gate of the bridge capture fixture's
// relay-1 sends RTPengine for the call, and RTPengine's replies, after the
// tail of an earlier message: Kamailio's requests in order, each under
// the gate's cookie and without its dra-* entries, and the gate's ping.
func forwardedSegments(t *testing.T) []segment {
	t.Helper()
	segs := []segment{{out: true, data: "e\n"}}
	for i, u := range lab5aUDP(t) {
		if u.Dst != lab5aGate {
			continue
		}
		_, rest, _ := bytes.Cut(u.Payload, []byte(" "))
		d := []byte("d")
		for j := 1; rest[j] != 'e'; {
			k, end, err := offline.DecodeBencode(rest, j)
			if err == nil {
				_, end, err = offline.DecodeBencode(rest, end)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(k.(string), "dra-") {
				d = append(d, rest[j:end]...)
			}
			j = end
		}
		cookie := fmt.Sprintf("bd84b48c13d892e0dfbd4010cffde4df-%d", i)
		segs = append(segs, segment{out: true, data: cookie + " " + string(d) + "e"}, segment{data: cookie + " d6:result2:oke"})
	}
	return append(segs, segment{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-99 d7:command4:pinge"})
}

func TestNG01Checks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(r *runjson.Run, a, b *[]segment)
		want   string // results of ng01-offer, -answer, -delete and -no-dra-keys
		notes  int
		files  func(dir string) // changes the run's files
	}{
		{"holds", func(*runjson.Run, *[]segment, *[]segment) {}, "holds holds holds holds", 1, nil},
		{"the other node's capture with drops", func(r *runjson.Run, _, _ *[]segment) { r.CaptureHealth[1].Drops.OK = false }, "holds holds holds void", 1, nil},
		{"the other node's capture not ready", func(r *runjson.Run, _, _ *[]segment) { r.CaptureHealth[1].Ready.OK = false }, "holds holds holds void", 1, nil},
		{"the other node's capture stopped early", func(r *runjson.Run, _, _ *[]segment) { r.CaptureHealth[1].Stop.OK = false }, "holds holds holds void", 1, nil},
		{"a key on the other node beside its media tap", func(r *runjson.Run, _, b *[]segment) {
			r.Captures = append(r.Captures, runjson.Capture{ID: "tap-worker-b", Host: "worker-b", PCAP: "tap-worker-b-pcap"})
			r.CaptureHealth = append(r.CaptureHealth, runjson.CaptureHealth{Capture: "tap-worker-b", Expect: "carrier"})
			r.Files = append(r.Files, runjson.File{ID: "tap-worker-b-pcap", Path: "capture/bridge.pcap"})
			*b = append(*b, segment{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-1 d7:command4:ping9:dra-proto1:2e"})
		}, "holds holds holds fail", 1, nil},
		{"no packet after the BYE on the other node", func(r *runjson.Run, _, _ *[]segment) { quiet(r, 1) }, "holds holds holds holds", 1, nil},
		{"a key on the other node before the BYE and no packet after it", func(r *runjson.Run, _, b *[]segment) {
			quiet(r, 1)
			*b = append(*b, segment{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-1 d7:command4:ping9:dra-proto1:2e"})
		}, "holds holds holds fail", 1, nil},
		{"no packet after the BYE and drops on the other node", func(r *runjson.Run, _, _ *[]segment) {
			quiet(r, 1)
			r.CaptureHealth[1].Drops.OK = false
		}, "holds holds holds void", 1, nil},
		{"no packet after the BYE and one unread on the other node", func(r *runjson.Run, _, _ *[]segment) {
			quiet(r, 1)
			r.Captures[1].Stderr = loStderr(1, 4)
		}, "holds holds holds void", 1, nil},
		{"no packet after the BYE and a frame lost on the other node", func(r *runjson.Run, _, _ *[]segment) {
			quiet(r, 1)
			r.Captures[1].Stderr = loStderr(2, 4)
		}, "holds holds holds void", 1, nil},
		{"no packet after the BYE on the other node, stopped too soon", func(r *runjson.Run, _, _ *[]segment) {
			quiet(r, 1)
			r.Captures[1].Stop.At = new(r.CaptureHealth[1].Stop.IntervalEnd.Add(999 * time.Millisecond))
		}, "holds holds holds void", 1, nil},
		{"no packet for over 16 s on the other node", func(r *runjson.Run, _, _ *[]segment) {
			quiet(r, 1)
			r.Captures[1].LastPacketAt = new(r.Captures[1].LastPacketAt.Add(-time.Millisecond))
		}, "holds holds holds void", 1, nil},
		{"no packet after the BYE and the connection closed on the other node", func(r *runjson.Run, _, b *[]segment) {
			quiet(r, 1)
			*b = append(*b, segment{fin: true}, segment{out: true})
		}, "holds holds holds void", 1, nil},
		{"no packet after the BYE and the connection reset on the other node", func(r *runjson.Run, _, b *[]segment) {
			quiet(r, 1)
			*b = append(*b, segment{rst: true})
		}, "holds holds holds void", 1, nil},
		{"no packet at all on the other node", func(r *runjson.Run, _, b *[]segment) {
			quiet(r, 1)
			r.Captures[1].LastPacketAt, *b = nil, nil
		}, "holds holds holds void", 1, nil},
		{"no packet after the BYE on the pick's node", func(r *runjson.Run, a, _ *[]segment) {
			quiet(r, 0)
			*a = append((*a)[:5], (*a)[7:]...)
		}, "holds holds fail holds", 1, nil},
		{"no capture on the pick's node", func(r *runjson.Run, _, _ *[]segment) { r.Captures = r.Captures[1:] }, "void void void void", 0, nil},
		{"a key on the other node", func(_ *runjson.Run, _, b *[]segment) {
			*b = append(*b, segment{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-1 d7:command4:ping9:dra-proto1:2e"})
		}, "holds holds holds fail", 1, nil},
		{"a key in a reply", func(_ *runjson.Run, a, _ *[]segment) {
			*a = append(*a, segment{data: "bd84b48c13d892e0dfbd4010cffde4df-99 d15:dra-relay-epoch1:e6:result4:ponge"})
		}, "holds holds holds fail", 1, nil},
		{"the delete not forwarded", func(_ *runjson.Run, a, _ *[]segment) { *a = append((*a)[:5], (*a)[7:]...) }, "holds holds fail holds", 1, nil},
		{"a message cut at the end", func(_ *runjson.Run, a, _ *[]segment) {
			*a = append(*a, segment{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-100 d7:command4:pi"})
		}, "void void void void", 1, nil},
		{"the delete forwarded twice and drops on the pick's", func(r *runjson.Run, a, _ *[]segment) {
			r.CaptureHealth[0].Drops.OK = false
			*a = append(*a, segment{out: true, data: strings.Replace((*a)[5].data, "-16 ", "-17 ", 1)})
		}, "void void fail void", 1, nil},
		{"a key on the other node and drops there", func(r *runjson.Run, _, b *[]segment) {
			r.CaptureHealth[1].Drops.OK = false
			*b = append(*b, segment{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-1 d7:command4:ping9:dra-proto1:2e"})
		}, "holds holds holds fail", 1, nil},
		{"the pick's capture without tcpdump's counts", func(r *runjson.Run, _, _ *[]segment) { r.Captures[0].Stderr = "-" }, "void void void void", 1, nil},
		{"a frame lost at the end on the other node", func(r *runjson.Run, _, _ *[]segment) {
			r.Captures[1].Stderr = m15Run(runjson.Verdict{}, 2).Captures[0].Stderr
		}, "holds holds holds void", 1, nil},
		{"no EndpointOwnership of the pick's gate", func(*runjson.Run, *[]segment, *[]segment) {}, "void void void void", 0, nil},
		{"a key on the other node and no EndpointOwnership of the pick's gate", func(_ *runjson.Run, _, b *[]segment) {
			*b = append(*b, segment{data: "bd84b48c13d892e0dfbd4010cffde4df-1 d15:dra-relay-epoch1:e6:result4:ponge"})
		}, "void void void fail", 0, nil},
		{"no EndpointOwnership of the other gate", func(_ *runjson.Run, _, b *[]segment) {
			*b = append(*b, segment{data: "bd84b48c13d892e0dfbd4010cffde4df-1 d15:dra-relay-epoch1:e6:result4:ponge"})
		}, "holds holds holds void", 1, nil},
		{"no pcap file listed", func(r *runjson.Run, _, _ *[]segment) { r.Files = r.Files[1:] }, "void void void void", 0, nil},
		{"the pick's file cut inside a record", func(*runjson.Run, *[]segment, *[]segment) {}, "void void void void", 0, func(dir string) {
			name := filepath.Join(dir, "capture/relay-worker-a.pcap")
			b, err := os.ReadFile(name)
			if err == nil {
				err = os.WriteFile(name, b[:len(b)-3], 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"a request from Kamailio that does not decode", func(*runjson.Run, *[]segment, *[]segment) {}, "void void void holds", 0, func(dir string) {
			name := filepath.Join(dir, "capture/bridge.pcap")
			b, err := os.ReadFile(name)
			if err == nil {
				err = os.WriteFile(name, bytes.Replace(b, []byte("0_2047231121_4261138607 d"), []byte("0_2047231121_4261138607 x"), 1), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"the bridge's capture with drops", func(r *runjson.Run, _, _ *[]segment) { r.CaptureHealth[2].Drops.OK = false }, "void void void holds", 1, nil},
		{"the bridge's capture without tcpdump's counts", func(r *runjson.Run, _, _ *[]segment) { r.Captures[2].Stderr = "" }, "void void void holds", 1, nil},
		// The cut takes Kamailio's delete, so the gate's own is a note too.
		{"the bridge's file cut inside a record", func(r *runjson.Run, _, _ *[]segment) {
			r.Captures[2] = m15Run(runjson.Verdict{}, lab5aFrames-1).Captures[0]
		}, "void void void holds", 2, func(dir string) {
			name := filepath.Join(dir, "capture/bridge.pcap")
			b, err := os.ReadFile(name)
			if err == nil {
				err = os.WriteFile(name, b[:len(b)-3], 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"no topology", func(*runjson.Run, *[]segment, *[]segment) {}, "void void void void", 0, nil},
		{"a gap in the capture", func(_ *runjson.Run, a, _ *[]segment) { (*a)[3].lost = true }, "void void void void", 1, nil},
		{"a key after a gap on the other node", func(_ *runjson.Run, _, b *[]segment) {
			*b = append(*b, segment{data: "y", lost: true}, segment{data: "bd84b48c13d892e0dfbd4010cffde4df-1 d15:dra-relay-epoch1:e6:result4:ponge"})
		}, "holds holds holds fail", 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, eos := ng01Run()
			a, b := forwardedSegments(t), []segment{{data: "x"}}
			tc.change(&r, &a, &b)
			dir := ng01Dir(t, a, b, tc.name != "no topology")
			countFrames(t, &r, dir)
			if tc.files != nil {
				tc.files(dir)
			}
			if strings.HasSuffix(tc.name, "no EndpointOwnership of the pick's gate") {
				eos = eos[1:]
			} else if tc.name == "no EndpointOwnership of the other gate" {
				eos = eos[:1]
			}
			checks, read, notes := ng01Checks(dir, r, eos)
			var got []string
			for _, c := range checks {
				got = append(got, map[bool]string{true: "fail", false: map[bool]string{true: "void", false: "holds"}[c.void != nil]}[c.err != nil])
			}
			if strings.Join(got, " ") != tc.want || len(notes) != tc.notes || tc.name == "holds" && len(read) != 2 {
				t.Errorf("results %v, notes %q, read %v; want %s and %d notes", got, notes, read, tc.want, tc.notes)
			}
		})
	}
}

// ng01Run is a formal run with a capture of the connection to RTPengine
// on each worker and then one of the bridge, and the EndpointOwnerships of
// the bridge capture fixture's relays: relay-1 on worker-a, relay-2 on
// worker-b.
func ng01Run() (runjson.Run, []v1alpha1.EndpointOwnership) {
	var r runjson.Run
	var eos []v1alpha1.EndpointOwnership
	for _, w := range []struct {
		node, ip      string
		gate, backend int32
	}{{"worker-a", "10.77.0.11", 16450, 27805}, {"worker-b", "10.77.0.12", 16439, 27990}} {
		id := runjson.ID("relay-" + w.node)
		r.Captures = append(r.Captures, runjson.Capture{ID: id, Host: runjson.Name(w.node), PCAP: id + "-pcap"})
		r.CaptureHealth = append(r.CaptureHealth, runjson.CaptureHealth{Capture: id, Expect: "ng-backend",
			Ready: runjson.Ready{OK: true}, Stop: runjson.StopHealth{OK: true}, Drops: runjson.Drops{OK: true}})
		r.Files = append(r.Files, runjson.File{ID: id + "-pcap", Path: runjson.RelPath("capture/" + string(id) + ".pcap")})
		eos = append(eos, v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{
			Owners: []v1alpha1.Owner{{NodeName: w.node}},
			Blocks: []v1alpha1.BlockEntry{{GateIngress: v1alpha1.ListenerSpec{BindIP: w.ip, Port: w.gate}, RelayBackend: v1alpha1.ListenerSpec{BindIP: "127.0.0.1", Port: w.backend}}},
		}})
	}
	bridge := m15Run(runjson.Verdict{}, lab5aFrames)
	r.Captures, r.CaptureHealth = append(r.Captures, bridge.Captures...), append(r.CaptureHealth, bridge.CaptureHealth...)
	r.UAs = bridge.UAs
	return r, eos
}

// ng01Dir lays out a formal run's directory with the bridge capture
// fixture, the captures a and b of the connections to RTPengine on
// worker-a and worker-b, and, if topo, its topology.
func ng01Dir(t *testing.T, a, b []segment, topo bool) string {
	t.Helper()
	dir := t.TempDir()
	_, tp := lab5a(t)
	data, err := json.Marshal(tp)
	if !topo {
		data = nil
	}
	files := map[string][]byte{"topology.json": data, "capture/relay-worker-a.pcap": backendPCAP(t, 27805, a), "capture/relay-worker-b.pcap": backendPCAP(t, 27990, b)}
	for name, data := range files {
		if err == nil {
			err = os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), data, 0o644)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	// The fixture has the first fragment alone of RTPengine's last reply.
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture/bridge.pcap"), lab5aUDP(t))
	return dir
}

// countFrames gives the relays' captures of r, whose files are in dir, the
// counts of a tcpdump that lost nothing, unless they have some.
func countFrames(t *testing.T, r *runjson.Run, dir string) {
	t.Helper()
	for i, cp := range r.Captures {
		if cp.Stderr != "" || !strings.HasPrefix(string(cp.ID), "relay-") {
			continue
		}
		_, st, err := capture.ReadUDP(filepath.Join(dir, "capture", string(cp.ID)+".pcap"))
		if err != nil {
			t.Fatal(err)
		}
		r.Captures[i].Stderr = loStderr(st.Frames, 2*st.Frames)
	}
}

// loStderr is what a tcpdump on lo that dropped nothing prints.
func loStderr(captured, received int) runjson.Text {
	return runjson.Text(fmt.Sprintf("tcpdump: listening on lo, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"+
		"%d packets captured\n%d packets received by filter\n0 packets dropped by kernel\n", captured, received))
}

// quiet makes r's capture i one that ran for 10 s after the BYE and saw
// its last packet 6 s before it, as long before the stop as may be.
func quiet(r *runjson.Run, i int) {
	bye := time.Date(2026, 12, 17, 4, 34, 41, 0, time.UTC)
	cp := &r.Captures[i]
	cp.ImmediateMode, cp.StatsPrinted, cp.TailComplete = true, true, true
	cp.LastPacketAt, cp.End = new(bye.Add(-6*time.Second)), bye.Add(10*time.Second)
	cp.Stop = runjson.CaptureStop{Signal: "SIGINT", At: &cp.End}
	r.CaptureHealth[i].Stop = runjson.StopHealth{IntervalEnd: &bye}
}

func TestNG01(t *testing.T) {
	for _, tc := range []struct {
		name    string
		b       []segment
		verdict runjson.VerdictValue
	}{
		{"holds", []segment{{data: "x"}}, "PASS"},
		{"no frame on the other node", nil, "PASS"},
		{"M01 INVALID for its netem", []segment{{data: "x"}}, "INVALID"},
		{"a key on the other node", []segment{{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-1 d7:command4:ping9:dra-proto1:2e"}}, "FAIL"},
		{"a gap on the other node", []segment{{out: true, data: "x"}, {out: true, data: "y", lost: true}, {out: true, data: "z"}}, "INVALID"},
		{"drops on the bridge", []segment{{data: "x"}}, "INVALID"},
		{"the delete not forwarded and drops on the bridge", []segment{{data: "x"}}, "FAIL"},
		{"a key on the other node and drops on the pick's", []segment{{out: true, data: "bd84b48c13d892e0dfbd4010cffde4df-1 d7:command4:ping9:dra-proto1:2e"}}, "FAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := forwardedSegments(t)
			if strings.HasPrefix(tc.name, "the delete not forwarded") {
				a = slices.Delete(a, 5, 7)
			}
			call := ng01Dir(t, a, tc.b, true)
			r, eos := ng01Run()
			countFrames(t, &r, call)
			if strings.HasSuffix(tc.name, "drops on the bridge") {
				r.CaptureHealth[2].Drops.OK = false
			}
			r.CaseID, r.Variant, r.Purpose, r.Verdict = "M01", "x", "formal", &runjson.Verdict{Value: "PASS"}
			r.Judgments = []runjson.Judgment{{ID: "pass-ua-a", Kind: "pass", Result: "holds"}}
			r.G2 = &runjson.G2{WitnessSource: "kamailio"}
			if strings.HasSuffix(tc.name, "drops on the pick's") {
				r.CaptureHealth[0].Drops.OK = false
			}
			if tc.name == "M01 INVALID for its netem" {
				r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{"execution/netem: the delay on ua-1 was 0 ms"}}
			}
			r.Files = append(r.Files, runjson.File{ID: "bridge-pcap", Path: "capture/bridge.pcap"})
			b, err := json.Marshal(v1alpha1.EndpointOwnershipList{Items: eos})
			if err == nil {
				err = os.WriteFile(filepath.Join(call, "endpointownerships.json"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			m, notes, err := NG01(call, call, r)
			var got []string
			for _, j := range m.Judgments {
				got = append(got, fmt.Sprintf("%s %s %v", j.ID, j.Kind, j.Evidence))
			}
			want := []string{"ng01-offer ng-forward [bridge-pcap relay-worker-a relay-worker-b]", "ng01-answer ng-forward [bridge-pcap relay-worker-a relay-worker-b]",
				"ng01-delete ng-forward [bridge-pcap relay-worker-a relay-worker-b]", "ng01-no-dra-keys ng-forward [relay-worker-a relay-worker-b]"}
			if err != nil || m.CaseID != "NG01" || m.Variant != "" || m.G2 != r.G2 || m.Verdict.Value != tc.verdict || !slices.Equal(got, want) || len(notes) != 1 {
				t.Errorf("NG01 = case %s, variant %q, g2 %+v, verdict %+v, judgments %q, notes %q, error %v; want NG01 with M01's g2, %s, %q, one note",
					m.CaseID, m.Variant, m.G2, m.Verdict, got, notes, err, tc.verdict, want)
			}
			for name, bad := range map[string]func(*runjson.Run){"a run of M20": func(r *runjson.Run) { r.CaseID = "M20" },
				"a check run": func(r *runjson.Run) { r.Purpose = "check" }, "a run not judged": func(r *runjson.Run) { r.Verdict = nil }} {
				c := r
				bad(&c)
				if _, _, err := NG01(call, call, c); err == nil {
					t.Errorf("%s: no error", name)
				}
			}
		})
	}
}

func TestNG01Errors(t *testing.T) {
	r := runjson.Run{CaseID: "M01", Purpose: "formal", Verdict: &runjson.Verdict{Value: "PASS"}}
	if _, _, err := NG01(t.TempDir(), t.TempDir(), r); err == nil {
		t.Error("no endpointownerships.json: no error")
	}
	r.NotStarted = []runjson.Reason{"precondition/lab: down"}
	m, notes, err := NG01(t.TempDir(), t.TempDir(), r)
	if err != nil || m.CaseID != "NG01" || m.Verdict != r.Verdict || len(m.Judgments)+len(notes) > 0 {
		t.Errorf("a run that did not start: case %s, verdict %+v, judgments %v, notes %q, error %v", m.CaseID, m.Verdict, m.Judgments, notes, err)
	}
}
