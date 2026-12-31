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

package m05

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// unarmed writes in a new directory the files of a run whose relay was
// not armed: no fault hit, empty logs and captures, an empty journal.
func unarmed(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	topo, err := json.Marshal(testTopology)
	if err != nil {
		t.Fatal(err)
	}
	gates, err := json.Marshal(testGates)
	if err != nil {
		t.Fatal(err)
	}
	pcap := pcapOf(t, nil)
	files := map[string][]byte{"topology.json": topo, "gates.json": gates, "relayepoch.json": []byte("{}"), "blockquarantines.json": []byte(`{"kind": "List", "items": []}`),
		"relay-pod.json": []byte("{}"), "relay-R.log": nil, "kamailio.log": nil, "kamailio.log.whole": nil, "relayepochs-watch.json": nil, "fault-hits.log": nil,
		"hold.log": nil, "trigger.log": nil, "r-epoch": []byte("e1\n"), "node-events.jsonl": nil, "node.log": []byte("whole\n"), "bridge.pcap": pcap, "gate.pcap": pcap,
		"backend.pcap": pcap, "bridge.pcap.stderr": captured(0), "gate.pcap.stderr": captured(0), "backend.pcap.stderr": captured(0),
		"image/sbom.txt": nil, "image/digest": []byte("sha256:4c2c\n"),
		"commit": []byte("c0ffee\n"), "leaked-faults": nil}
	for name, b := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "image", "voip-relay")); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Create(filepath.Join(dir, "ng.journal"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(j.Close(), os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// captured is the stderr of a tcpdump that wrote frames.
func captured(frames int) []byte {
	return fmt.Appendf(nil, "tcpdump: listening on br\n%d packets captured\n%d packets received by filter\n0 packets dropped by kernel\n", frames, frames)
}

// pcapOf returns a capture of udps, each in an Ethernet frame.
func pcapOf(t *testing.T, udps []capture.UDP) []byte {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for _, u := range udps {
		eth := &layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 1}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 2}, EthernetType: layers.EthernetTypeIPv4}
		ip := &layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: u.Src.Addr().AsSlice(), DstIP: u.Dst.Addr().AsSlice()}
		udp := &layers.UDP{SrcPort: layers.UDPPort(u.Src.Port()), DstPort: layers.UDPPort(u.Dst.Port())}
		if err := udp.SetNetworkLayerForChecksum(ip); err != nil {
			t.Fatal(err)
		}
		buf := gopacket.NewSerializeBuffer()
		if err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, eth, ip, udp, gopacket.Payload(u.Payload)); err != nil {
			t.Fatal(err)
		}
		if err := w.WritePacket(gopacket.CaptureInfo{Timestamp: u.At, CaptureLength: len(buf.Bytes()), Length: len(buf.Bytes())}, buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

// The unarmed control is INVALID: the driver of these files stopped early.
func TestM05Judge(t *testing.T) {
	t.Parallel()
	dir := unarmed(t)
	obs, err := Judge(dir, testBatch)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, o := range obs {
		kinds = append(kinds, o.Kind)
	}
	if want := []string{"gatefault-hits", "m05-captures", "m05-schedule", "m05-files", "m05-stall",
		"m05-placement", "m05-cutoff", "m05-n1", "m05-c1-dialog", "m05-c1-media", "m05-c2-answer", "m05-c2-media", "m05-journal", "m05-kept", "m05-c3-refused", "m05-c4",
		"m05-barrier", "m05-c5-dropped", "m05-drain", "gatefault-image", "gatefault-leak"}; !slices.Equal(kinds, want) {
		t.Errorf("kinds %q, want %q", kinds, want)
	}
	if v, kinds := verdictOf(t, dir); v.Value != "INVALID" || !slices.Contains(kinds, "m05-schedule") {
		t.Errorf("verdict %+v, want INVALID by m05-schedule and others", v)
	}
}

// backendPcapOf returns a capture of msgs, the gate's NG messages to
// RTPengine on one connection, a millisecond apart from 80 s.
func backendPcapOf(t *testing.T, msgs []string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	seq := uint32(1000)
	for i, m := range msgs {
		eth := &layers.Ethernet{SrcMAC: make(net.HardwareAddr, 6), DstMAC: make(net.HardwareAddr, 6), EthernetType: layers.EthernetTypeIPv4}
		ip := &layers.IPv4{Version: 4, TTL: 64, Protocol: layers.IPProtocolTCP, SrcIP: net.IPv4(127, 0, 0, 1), DstIP: net.IPv4(127, 0, 0, 1)}
		tcp := &layers.TCP{SrcPort: 40000, DstPort: 2223, Seq: seq, ACK: true, PSH: true, Window: 65535}
		seq += uint32(len(m))
		if err := tcp.SetNetworkLayerForChecksum(ip); err != nil {
			t.Fatal(err)
		}
		buf := gopacket.NewSerializeBuffer()
		if err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, eth, ip, tcp, gopacket.Payload(m)); err != nil {
			t.Fatal(err)
		}
		ci := gopacket.CaptureInfo{Timestamp: sec(80).Add(time.Duration(i) * time.Millisecond), CaptureLength: len(buf.Bytes()), Length: len(buf.Bytes())}
		if err := w.WritePacket(ci, buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

// dict bencodes the pairs of kv, keys in order.
func dict(kv ...string) string {
	s := "d"
	for _, x := range kv {
		s += fmt.Sprintf("%d:%s", len(x), x)
	}
	return s + "e"
}

// passing is an M05 run in which every row holds, in seconds into the
// run: c4's offer reaches R at 29 and has no reply in time, c3's second try
// lands on R at 30 and is held to 41, as is Kamailio's delete of c4,
// admission closes at 40, and R drains at 112, after c1's delete at 80.
type passing struct {
	bridge   []capture.UDP
	c3Reply  string           // the gate's answer to c3, at 42
	backend  []string         // the gate's messages to RTPengine
	records  []journal.Record // R's journal, sealed unless unsealed
	unsealed bool
	hold     string
	hits     string // fault-hits.log
	open     bool   // R's log has no admission closed
	kamailio string
	cleaning float64       // when R's block went to Cleaning
	drained  float64       // when R's relay logged drained
	cooled   string        // R's block's state after Cooling, at 144
	bqs      string        // blockquarantines.json
	steps    int           // of the trigger log, if not all
	serving  bool          // R was never drained
	draining bool          // R's drain began and did not end
	skipped  bool          // and its block went to Available all the same
	unlogged int           // a step that the trigger log lacks, if any
	stopped  float64       // when the captures of the bridge and the gate ended, if early
	ahead    time.Duration // how far the bridge capture's clock is ahead of R's node's
	c1       c1Files
}

func passingRun() passing {
	port := testTopology.SIPPort
	kam, sipC, sipD := netip.AddrPortFrom(testTopology.Kamailio.IP, port), netip.AddrPortFrom(uaC.Addr(), port), netip.AddrPortFrom(uaD.Addr(), port)
	c2 := func(i int, src, dst netip.AddrPort, method string, status int, sdp string) capture.UDP {
		u := sipDatagram(i, method, "m05c2-a", status)
		u.Src, u.Dst = src, dst
		u.Payload = bytes.Replace(u.Payload, []byte("Content-Length: 0\r\n\r\n"), fmt.Appendf(nil, "Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", len(sdp), sdp), 1)
		return u
	}
	sdp := func(media netip.AddrPort) string {
		return fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %[1]s\r\ns=-\r\nc=IN IP4 %[1]s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", media.Addr(), media.Port())
	}
	ng := func(i int, cookie, command, id, rid string) capture.UDP {
		return datagram(i, netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), testGates["R"],
			cookie+" "+dict("call-id", id, "command", command, "dra-request-id", rid))
	}
	hold := func(i, status int) capture.UDP { // c1's re-INVITE, or the answer to it
		u := sipDatagram(i, "INVITE", "m05c1-a", status)
		u.Payload = bytes.Replace(u.Payload, []byte("CSeq: 1 "), []byte("CSeq: 2 "), 1)
		return u
	}
	p := passing{
		kamailio: " 1(8) NOTICE: <script>: G2-READY\n",
		bridge: []capture.UDP{sipDatagram(1, "INVITE", "m05c1-a", 0), ng(1, "1_1", "offer", "m05c1-a", "r1"),
			sipDatagram(7, "INVITE", "m05c2-a", 0), ng(7, "2_1", "offer", "m05c2-a", "r3"), sipDatagram(7, "INVITE", "m05c5-a", 0),
			ng(7, "5_1", "offer", "m05c5-a", "r2"), sipDatagram(8, "INVITE", "m05c2-a", 180), sipDatagram(26, "BYE", "m05c5-a", 0),
			ng(26, "5_2", "delete", "m05c5-a", "r4"), sipDatagram(29, "INVITE", "m05c3-a", 0),
			ngDatagram(29, "R2", "3_1", "offer", "m05c3-a"), sipDatagram(30, "INVITE", "m05c3-b", 0), ng(30, "3_2", "offer", "m05c3-b", "r0"),
			sipDatagram(29, "INVITE", "m05c4-a", 0), ng(29, "4_1", "offer", "m05c4-a", "r10"),
			datagram(30, testGates["R"], netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), "4_1 "+dict("error-reason", "no NG reply within 500ms, outcome unknown", "result", "error")),
			ngDatagram(31, "R2", "4_1", "offer", "m05c4-a"), ng(41, "4_2", "delete", "m05c4-a", "r11"),
			ng(42, "3_3", "delete", "m05c3-b", "r12"), datagram(42, testGates["R"], netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), "3_3 "+dict("result", "ok")),
			sipDatagram(43, "INVITE", "m05n1-a", 0), ngDatagram(43, "R2", "9_0", "offer", "m05n1-a"), c2(45, kam, sipC, "INVITE", 200, sdp(forC)), ng(45, "2_2", "answer", "m05c2-a", "r5"),
			hold(45, 0), ng(45, "1_2", "offer", "m05c1-a", "r6"), hold(46, 200), ng(46, "1_3", "answer", "m05c1-a", "r7"),
			c2(55, sipC, kam, "BYE", 0, ""), ng(55, "2_3", "delete", "m05c2-a", "r8"), c2(7, kam, sipD, "INVITE", 0, sdp(forD)),
			sipDatagram(80, "BYE", "m05c1-a", 0), ng(80, "1_4", "delete", "m05c1-a", "r9")},
		c3Reply:  dict("error-reason", "admission closed: the relay drains", "result", "error"),
		hold:     fmt.Sprintf("%d hit gate/request-read\n%d released gate/request-read\n", sec(30).UnixNano(), sec(41).UnixNano()),
		hits:     "gate/offer-reply-held delay\ngate/request-read pause\ngate/own-delete-held hold\n",
		cleaning: 113,
		drained:  112,
		cooled:   "Available",
		bqs:      `{"kind": "List", "items": []}`,
	}
	sips, files := c1Call()
	files.addC2(45)
	p.bridge[0], p.c1 = sips[0], files
	p.bridge = slices.Insert(p.bridge, len(p.bridge)-1, sips[1:]...) // c1's delete stays last
	for _, r := range [][2]string{{"r1", "m05c1-a"}, {"r2", "m05c5-a"}, {"r3", "m05c2-a"}, {"r4", "m05c5-a"}, {"r5", "m05c2-a"},
		{"r6", "m05c1-a"}, {"r7", "m05c1-a"}, {"r8", "m05c2-a"}, {"r9", "m05c1-a"}} {
		p.records = append(p.records, journal.Record{Kind: journal.Request, ID: r[0], CallID: r[1]},
			journal.Record{Kind: journal.Reply, ID: r[0], CallID: r[1], Result: "ok"})
	}
	p.records = slices.Insert(p.records, 8, unknownOffer("r10", "m05c4-a")...)
	p.records = slices.Insert(p.records, 12, journal.Record{Kind: journal.Request, ID: "r11", CallID: "m05c4-a"},
		journal.Record{Kind: journal.Reply, ID: "r11", CallID: "m05c4-a", Result: "ok"}, journal.Record{Kind: journal.TombstoneClear, CallID: "m05c4-a"})
	for i, m := range [][2]string{{"answer", "m05c2-a"}, {"offer", "m05c1-a"}, {"answer", "m05c1-a"}, {"delete", "m05c2-a"}, {"delete", "m05c1-a"}} {
		p.backend = append(p.backend, fmt.Sprintf("%032x-%d %s", 1, i+1, dict("call-id", m[1], "command", m[0])))
	}
	for i, command := range []string{"offer", "delete"} {
		p.backend = slices.Insert(p.backend, 4+i, fmt.Sprintf("%032x-%d %s", 3, i+1, dict("call-id", "m05c4-a", "command", command)))
	}
	return p
}

// unknownOffer is what R's journal has of call's offer id when its reply
// came after the deadline.
func unknownOffer(id, call string) []journal.Record {
	return []journal.Record{{Kind: journal.Request, ID: id, CallID: call}, {Kind: journal.Unknown, ID: id, CallID: call},
		{Kind: journal.Reply, ID: id, CallID: call, Result: "ok"}, {Kind: journal.TombstoneSet, CallID: call}}
}

// write lays p out in the files of an unarmed run, as M05's driver would.
func (p passing) write(t *testing.T) string {
	t.Helper()
	dir := unarmed(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "ng.journal")
	must(os.Remove(file))
	j, err := journal.Create(file, 1<<20)
	must(err)
	must(j.Reserve(len(p.records)))
	for _, r := range p.records {
		must(j.Append(r))
	}
	if !p.unsealed {
		_, err := j.Seal("e1")
		must(err)
	}
	must(j.Close())
	must(os.Truncate(file, journal.Size))
	var trigger, record strings.Builder
	for i, s := range [][2]float64{{0, 1}, {3, 4}, {6, 7}, {25, 26}, {28, 29}, {30, 31}, {40, 41}, {81, 145}} {
		if p.steps > 0 && i >= p.steps {
			break
		}
		if i+1 == p.unlogged {
			continue
		}
		fmt.Fprintf(&trigger, "%d trigger %d\n%d action %d\n", sec(s[0]).UnixNano(), i+1, sec(s[1]).UnixNano(), i+1)
	}
	event := func(at float64, kind string, data map[string]string) {
		d, err := json.Marshal(data)
		must(err)
		must(json.NewEncoder(&record).Encode(events.Event{Realtime: sec(at).UnixNano(), Kind: kind, Data: d}))
	}
	event(0, "epoch-ready", map[string]string{"epoch": "e1", "block": "b0"})
	for _, m := range []struct {
		at       float64
		from, to string
	}{{31, "Serving", "Draining"}, {p.cleaning, "Draining", "Cleaning"}, {114, "Cleaning", "Cooling"}, {144, "Cooling", p.cooled}} {
		if p.serving {
			break
		}
		event(m.at, "block-state", map[string]string{"block": "b0", "from": m.from, "to": m.to})
		if p.draining {
			if p.skipped {
				event(100, "block-state", map[string]string{"block": "b0", "from": "Draining", "to": "Available"})
			}
			break
		}
	}
	re := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"}, Spec: v1alpha1.RelayEpochSpec{Block: "b0", Epoch: "e1"}}
	var watch []byte
	phases := []string{"Registrable", "Draining", "DrainComplete", "Ended"}
	if p.draining {
		phases = phases[:2]
	}
	for _, phase := range phases {
		re.Status.Node.Phase = phase
		b, err := json.Marshal(map[string]any{"type": "MODIFIED", "object": re})
		must(err)
		watch = append(watch, b...)
	}
	if !p.draining {
		re.Status.Node.EndReason = "PlannedEnd"
	}
	if p.serving {
		re.Status.Node, watch = v1alpha1.RelayNodeStatus{Phase: "Registrable"}, nil
	}
	epoch, err := json.Marshal(re)
	must(err)
	// The drained line names the seal's seq, the one after the records.
	type line struct {
		at   float64
		text string
	}
	lines := []line{
		{40, fmt.Sprintf("time=%s level=INFO msg=\"admission closed\" epoch=e1 sent=3 waited=1µs\n", sec(40).Format(time.RFC3339Nano))},
		{56, fmt.Sprintf("[%d.000000] INFO: [m05c5-a]: [core] Final packet stats:\n", sec(56).Unix())},
		{111, fmt.Sprintf("[%d.000000] INFO: [control] Received command 'list' from 127.0.0.1:57944\n", sec(111).Unix())},
		{p.drained, fmt.Sprintf("time=%s level=INFO msg=drained epoch=e1 seq=%d\n", sec(p.drained).Format(time.RFC3339Nano), len(p.records)+1)},
	}
	if p.open {
		lines = lines[1:]
	}
	if p.serving {
		lines = nil
	}
	if p.draining {
		lines = lines[:1]
	}
	slices.SortFunc(lines, func(a, b line) int { return cmp.Compare(a.at, b.at) })
	var relayLog strings.Builder
	for _, l := range lines {
		relayLog.WriteString(l.text)
	}
	bridge := append(slices.Clone(p.bridge), datagram(42, testGates["R"], netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), "3_2 "+p.c3Reply))
	for _, u := range p.bridge {
		cookie, _, _ := strings.Cut(string(u.Payload), " ")
		if u.Dst == testGates["R"] && len(answers(bridge, u.Dst, cookie)) == 0 {
			bridge = append(bridge, capture.UDP{At: u.At, Src: u.Dst, Dst: u.Src, Payload: []byte(cookie + " " + dict("result", "ok"))})
		}
	}
	slices.SortStableFunc(bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	if p.stopped > 0 {
		bridge = slices.DeleteFunc(bridge, func(u capture.UDP) bool { return u.At.After(sec(p.stopped)) })
	}
	gate := slices.DeleteFunc(slices.Clone(bridge), func(u capture.UDP) bool { return u.Src != testGates["R"] && u.Dst != testGates["R"] })
	for i := range bridge {
		bridge[i].At = bridge[i].At.Add(p.ahead)
	}
	for name, b := range map[string][]byte{"bridge.pcap": pcapOf(t, bridge), "gate.pcap": pcapOf(t, gate), "gate.pcap.stderr": captured(len(gate)), "backend.pcap": backendPcapOf(t, p.backend), "trigger.log": []byte(trigger.String()),
		"bridge.pcap.stderr": captured(len(bridge)), "backend.pcap.stderr": captured(len(p.backend)),
		"hold.log": []byte(p.hold), "fault-hits.log": []byte(p.hits), "kamailio.log": []byte(p.kamailio), "kamailio.log.whole": nil, "relay-R.log": []byte(relayLog.String()),
		"node-events.jsonl": []byte(record.String()), "relayepoch.json": epoch, "relayepochs-watch.json": watch, "blockquarantines.json": []byte(p.bqs),
		"relay-pod.json": []byte(`{"status":{"initContainerStatuses":[{"name":"install","imageID":"sha256:4c2c"}]}}`)} {
		must(os.WriteFile(filepath.Join(dir, name), b, 0o600))
	}
	p.c1.write(t, dir)
	return dir
}

// verdictOf returns the verdict of Judge on the run in dir, and the kinds
// its reasons name, sorted, once each.
func verdictOf(t *testing.T, dir string) (*runjson.Verdict, []string) {
	t.Helper()
	obs, err := Judge(dir, testBatch)
	if err != nil {
		t.Fatal(err)
	}
	r := g1.VariantRun{Observations: obs}
	r.Judge()
	var kinds []string
	for _, reason := range r.Verdict.Reasons {
		_, rest, _ := strings.Cut(string(reason), "/")
		kind, _, _ := strings.Cut(rest, ": ")
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	return r.Verdict, slices.Compact(kinds)
}

// A run in which every M05 row holds is kept from PASS only by
// gatefault-image, which the test binary voids. One change each makes a
// row fail or void; a precondition that does not hold decides alone. A
// bridge capture without the last frame, c1's delete, keeps the same
// verdict.
func TestM05JudgeRun(t *testing.T) {
	t.Parallel()
	answered := dict("result", "ok")
	refuse := func(p *passing, id string) {
		i := slices.IndexFunc(p.records, func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == id })
		p.records[i].Result = "error"
	}
	c2Final := func(p *passing, at, status int) {
		i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), "SIP/2.0 200") })
		p.bridge[i] = sipDatagram(at, "INVITE", "m05c2-a", status)
	}
	noAnswer := func(p *passing) { // of c2 to R
		p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), "2_2 ") })
		p.records = slices.DeleteFunc(p.records, func(r journal.Record) bool { return r.ID == "r5" })
	}
	// RTPengine dropped the call whose delete is id, which the gate then answers itself.
	dropped := func(p *passing, id, call string) {
		i := slices.IndexFunc(p.records, func(r journal.Record) bool { return r.ID == id })
		p.records = slices.Replace(p.records, i, i+2, journal.Record{Kind: journal.Dropped, CallID: call, Result: "error"})
		p.backend = slices.DeleteFunc(p.backend, func(m string) bool {
			return strings.Contains(m, call) && strings.Contains(m, "6:delete")
		})
		p.backend = append(p.backend, fmt.Sprintf("%032x-9 %s", 1, dict("call-id", call, "command", "query")),
			fmt.Sprintf("%032x-9 %s", 1, dict("error-reason", "Unknown call-id", "result", "error")))
	}
	for _, tc := range []struct {
		name    string
		change  func(p *passing)
		verdict runjson.VerdictValue
		kinds   []string
		reason  string
	}{
		{"passing", func(*passing) {}, "INVALID", []string{"gatefault-image"}, ""},
		{"a delete of the gate's own", func(p *passing) {
			p.records = append(p.records, journal.Record{Kind: journal.Request, CallID: "m05c2-a"})
		}, "INVALID", []string{"gatefault-image"}, ""},
		{"Kamailio gave up on R", func(p *passing) {
			p.kamailio += `ERROR: rtpengine: send_rtpp_command(): timeout waiting reply for command "offer" from RTPEngine <udp:10.77.0.11:16450>` + "\n"
		}, "INVALID", []string{"gatefault-image", "m05-stall"}, "environment, the hold of c3's offer: Kamailio gave up on the offer of m05c3-b"},
		{"c4's offer answered ok after the deadline", func(p *passing) {
			i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool { return u.Src == testGates["R"] })
			p.bridge[i].Payload = []byte("4_1 " + answered)
		}, "FAIL", []string{"m05-c4"}, "answered the offer of m05c4-a ok after its deadline"},
		{"c4's reply not held, its offer answered ok", func(p *passing) {
			p.hits = "gate/request-read pause\ngate/own-delete-held hold\n"
			i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool { return u.Src == testGates["R"] })
			p.bridge[i].Payload = []byte("4_1 " + answered)
		}, "INVALID", []string{"gatefault-hits", "gatefault-image"}, "gate/offer-reply-held"},
		{"c4's offer answered ok, its hit the last line and cut", func(p *passing) {
			p.hits = "gate/request-read pause\ngate/own-delete-held hold\ngate/offer-reply-held delay"
			i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool { return u.Src == testGates["R"] })
			p.bridge[i].Payload = []byte("4_1 " + answered)
		}, "FAIL", []string{"m05-c4"}, "answered the offer of m05c4-a ok after its deadline"},
		{"c4's delete refused", func(p *passing) {
			refuse(p, "r11")
			p.records = slices.DeleteFunc(p.records, func(r journal.Record) bool { return r.Kind == journal.TombstoneClear })
		}, "FAIL", []string{"m05-barrier", "m05-c4"}, "sealed with m05c4-a's tombstone open"},
		{"no delete of c4 at R", func(p *passing) {
			p.draining, p.unsealed = true, true
			p.records = slices.DeleteFunc(p.records, func(r journal.Record) bool { return r.ID == "r11" || r.Kind == journal.TombstoneClear })
			p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), "4_2 ") })
			p.backend = slices.DeleteFunc(p.backend, func(m string) bool {
				return strings.Contains(m, "m05c4-a") && strings.Contains(m, "6:delete")
			})
		}, "INVALID", []string{"gatefault-image", "m05-barrier", "m05-c4", "m05-c5-dropped", "m05-drain"}, `the drain waits for ["m05c4-a"]`},
		{"c4 on R2 only", func(p *passing) {
			c4 := func(s string) bool { return strings.Contains(s, "m05c4-a") }
			p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool { return u.Dst == testGates["R"] && c4(string(u.Payload)) })
			p.records = slices.DeleteFunc(p.records, func(r journal.Record) bool { return c4(r.CallID) })
			p.backend = slices.DeleteFunc(p.backend, c4)
		}, "INVALID", []string{"gatefault-image", "m05-c4"}, "R passed no offer of c4 to RTPengine"},
		{"released before admission closed", func(p *passing) {
			p.hold = fmt.Sprintf("%d hit gate/request-read\n%d released gate/request-read\n", sec(30).UnixNano(), sec(39).UnixNano())
			c3Taken(p)
		}, "INVALID", []string{"gatefault-image", "m05-c3-refused", "m05-c4", "m05-cutoff"}, ""},
		{"c3's offer at the cutoff, accepted", func(p *passing) {
			p.hold = fmt.Sprintf("%d hit gate/request-read\n%d released gate/request-read\n", sec(40).UnixNano(), sec(41).UnixNano())
			c3Taken(p)
		}, "FAIL", []string{"m05-c3-refused"}, "the gate answered m05c3-b's offer"},
		{"c3 accepted in a fifth try", func(p *passing) {
			for i := range 3 {
				p.bridge = append(p.bridge, sipDatagram(28, "INVITE", fmt.Sprintf("m05c3-%d", i), 0))
			}
			c3Taken(p)
		}, "FAIL", []string{"m05-c3-refused"}, "the gate answered m05c3-b's offer"},
		{"no 180 of c2, the answer refused", func(p *passing) {
			p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool { return strings.HasPrefix(string(u.Payload), "SIP/2.0 180") })
			refuse(p, "r5")
		}, "FAIL", []string{"m05-c2-answer", "m05-journal"}, "no accepted reply to the answer"},
		{"c2 answered at its bound", func(p *passing) { c2Final(p, 107, 200) }, "INVALID", []string{"gatefault-image", "m05-c2-media", "m05-schedule"}, ""},
		{"admission closed 85 s after c2's INVITE, c2 answered at its bound, n1 in R's journal", func(p *passing) {
			p.bridge[1], p.bridge[3] = sipDatagram(-45, "INVITE", "m05c2-a", 0), sipDatagram(-44, "INVITE", "m05c2-a", 180)
			c2Final(p, 55, 200)
			p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r10", CallID: "m05n1-a"})
		}, "FAIL", []string{"m05-n1"}, ""},
		{"c2 ended by the INVITE timer", func(p *passing) {
			c2Final(p, 128, 408)
			noAnswer(p)
		}, "INVALID", []string{"gatefault-image", "m05-c2-answer", "m05-c2-media", "m05-schedule"}, ""},
		{"c2 answered at its bound, the answer refused", func(p *passing) {
			c2Final(p, 107, 200)
			refuse(p, "r5")
		}, "FAIL", []string{"m05-c2-answer", "m05-journal"}, "no accepted reply to the answer"},
		{"c2 refused", func(p *passing) {
			c2Final(p, 45, 503)
			noAnswer(p)
		}, "FAIL", []string{"m05-c2-answer"}, "no answer of Call-IDs"},
		{"c5's BYE 26 s before the cutoff", func(p *passing) { p.bridge[4] = sipDatagram(14, "BYE", "m05c5-a", 0) },
			"INVALID", []string{"gatefault-image", "m05-schedule"}, ""},
		{"c3 answered", c3Taken, "FAIL", []string{"m05-c3-refused"}, "the gate answered m05c3-b's offer"},
		{"c3 refused before the release", func(p *passing) {
			p.hold = fmt.Sprintf("%d hit gate/request-read\n%d released gate/request-read\n", sec(30).UnixNano(), sec(43).UnixNano())
		}, "FAIL", []string{"m05-c3-refused"}, "did not refuse m05c3-b's offer"},
		{"c3 on R at its first try", func(p *passing) {
			p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool { return strings.Contains(string(u.Payload), "m05c3-a") })
		}, "INVALID", []string{"gatefault-image"}, ""},
		{"n1 in R's backend capture", func(p *passing) {
			p.backend = append(p.backend, fmt.Sprintf("%032x-6 %s", 1, dict("call-id", "m05n1-a", "command", "offer")))
		}, "FAIL", []string{"m05-n1"}, ""},
		{"n1 in R's journal", func(p *passing) {
			p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r10", CallID: "m05n1-a"})
		}, "FAIL", []string{"m05-n1"}, ""},
		{"c1's delete refused", func(p *passing) { refuse(p, "r9") }, "FAIL", []string{"m05-barrier", "m05-c1-dialog"}, "sealed before m05c1-a ended"},
		{"c2's delete refused", func(p *passing) { refuse(p, "r8") }, "FAIL", []string{"m05-barrier"}, "sealed before m05c2-a ended"},
		{"c2 tried on R2 first", func(p *passing) {
			p.bridge = append(p.bridge, sipDatagram(6, "INVITE", "m05c2-0", 0), ngDatagram(6, "R2", "2_0", "offer", "m05c2-0"))
			slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		}, "INVALID", []string{"gatefault-image"}, ""},
		{"c3 offered to R2 first in the try that R refused", func(p *passing) {
			p.bridge = append([]capture.UDP{ngDatagram(30, "R2", "3_9", "offer", "m05c3-b"),
				datagram(30, testGates["R2"], netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), "3_9 "+answered)}, p.bridge...)
			slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		}, "INVALID", []string{"gatefault-image"}, ""},
		{"c2 dropped by RTPengine", func(p *passing) { dropped(p, "r8", "m05c2-a") }, "INVALID", []string{"gatefault-image", "m05-kept"}, "RTPengine dropped m05c2-a before its delete"},
		{"c2 dropped, no query for it", func(p *passing) {
			dropped(p, "r8", "m05c2-a")
			p.backend = p.backend[:len(p.backend)-2]
		}, "FAIL", []string{"m05-barrier"}, "never answered that to a query"},
		{"c2 dropped, R's block cleaned early", func(p *passing) { dropped(p, "r8", "m05c2-a"); p.cleaning = 111 }, "FAIL", []string{"m05-drain"}, "not after the drain complete"},
		{"c1 dropped by RTPengine", func(p *passing) {
			dropped(p, "r9", "m05c1-a")
			p.bridge = append(p.bridge, sipDatagram(81, "BYE", "m05c1-a", 0))
		}, "FAIL", []string{"m05-c1-dialog"}, "reached R's RTPengine 0 times"},
		{"R's journal not sealed", func(p *passing) { p.unsealed = true }, "FAIL", []string{"m05-drain"}, "journal: not sealed"},
		{"R's block cleaned before the drain complete", func(p *passing) { p.cleaning = 111 }, "FAIL", []string{"m05-drain"}, "not after the drain complete"},
		{"R drained before refusing c3", func(p *passing) { p.drained = 41.5 }, "FAIL", []string{"m05-barrier", "m05-c5-dropped"}, "before refusing m05c3-b"},
		{"R's block quarantined", func(p *passing) {
			p.bqs = `{"kind": "List", "items":[{"metadata":{"name":"bq-1"},"spec":{"block":"b0","reason":"CoolingInbound"}}]}`
			p.cooled = "Quarantined"
		}, "FAIL", []string{"m05-drain"}, "BlockQuarantine bq-1 names block b0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := passingRun()
			tc.change(&p)
			dir := p.write(t)
			v, kinds := verdictOf(t, dir)
			reasons := fmt.Sprint(v.Reasons)
			// The relay Pod ran the image in image/digest.
			if v.Value != tc.verdict || !slices.Equal(kinds, tc.kinds) || !strings.Contains(reasons, tc.reason) || strings.Contains(reasons, "the relay Pod ran") {
				t.Errorf("verdict %s by %q: %s; want %s by %q with %q", v.Value, kinds, reasons, tc.verdict, tc.kinds, tc.reason)
			}
			for _, name := range []string{"bridge.pcap", "gate.pcap"} {
				if name == "gate.pcap" { // the refusal may be in what was lost
					switch {
					case strings.Contains(tc.reason, "refuse m05c3-b"):
						tc.verdict, tc.kinds = "INVALID", []string{"m05-captures"}
					case strings.Contains(tc.reason, "refusing m05c3-b"):
						tc.kinds = tc.kinds[1:] // but R's log is whole
					}
				}
				dir := p.write(t)
				changeFile(t, filepath.Join(dir, name), pcaptest.SnapLast)
				if v, kinds := verdictOf(t, dir); v.Value != tc.verdict || !slices.Contains(kinds, tc.kinds[0]) {
					t.Errorf("last frame of %s cut short: verdict %s by %q, want %s by %q", name, v.Value, kinds, tc.verdict, tc.kinds[0])
				}
			}
		})
	}
}

// Only a whole bridge capture shows that Kamailio offered n1 to no relay.
func TestM05JudgeN1Nowhere(t *testing.T) {
	t.Parallel()
	p := passingRun()
	p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool {
		return u.Dst == testGates["R2"] && strings.Contains(string(u.Payload), "m05n1-a")
	})
	dir := p.write(t)
	if v, kinds := verdictOf(t, dir); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-n1"}) {
		t.Errorf("verdict %s by %q: %s, want FAIL by m05-n1", v.Value, kinds, v.Reasons)
	}
	off := p
	off.kamailio += fmt.Sprintf("ERROR: rtpengine: send_rtpp_command(): timeout waiting reply for command \"offer\" from RTPEngine <udp:%s>\n", testGates["R2"])
	if v, kinds := verdictOf(t, off.write(t)); v.Value != "INVALID" || !slices.Equal(kinds, []string{"gatefault-image", "m05-n1"}) {
		t.Errorf("gave up on R2: verdict %s by %q: %s, want INVALID by m05-n1", v.Value, kinds, v.Reasons)
	}
	// Without Kamailio's log, it may have given up on R2 for c4's offer.
	noLog := p.write(t)
	if err := os.Remove(filepath.Join(noLog, "kamailio.log")); err != nil {
		t.Fatal(err)
	}
	if v, kinds := verdictOf(t, noLog); v.Value != "INVALID" || !slices.Contains(kinds, "m05-n1") {
		t.Errorf("no kamailio.log: verdict %s by %q: %s, want INVALID by m05-n1", v.Value, kinds, v.Reasons)
	}
	changeFile(t, filepath.Join(dir, "bridge.pcap"), pcaptest.SnapLast)
	if v, kinds := verdictOf(t, dir); v.Value != "INVALID" || !slices.Contains(kinds, "m05-n1") {
		t.Errorf("bridge.pcap cut: verdict %s by %q: %s, want INVALID by m05-n1", v.Value, kinds, v.Reasons)
	}
}

// Kamailio offers n1 to no other relay once it gave up on R, so an answer of
// R that is late voids the run, but only when Kamailio's log has the time-out.
func TestM05JudgeN1Unanswered(t *testing.T) {
	t.Parallel()
	for _, gaveUp := range []bool{true, false} {
		p, want, wantKinds := passingRun(), "FAIL", []string{"m05-n1"}
		i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool {
			return u.Dst == testGates["R2"] && strings.Contains(string(u.Payload), "m05n1-a")
		})
		p.bridge[i].Dst = testGates["R"]
		p.bridge = append(p.bridge, datagram(48, testGates["R"], p.bridge[i].Src, "9_0 "+dict("result", "error")))
		if gaveUp {
			p.kamailio += `ERROR: rtpengine: send_rtpp_command(): timeout waiting reply for command "offer" from RTPEngine <udp:10.77.0.11:16450>` + "\n"
			want, wantKinds = "INVALID", []string{"gatefault-image", "m05-n1", "m05-stall"}
		}
		if v, kinds := verdictOf(t, p.write(t)); string(v.Value) != want || !slices.Equal(kinds, wantKinds) {
			t.Errorf("gave up %t: verdict %s by %q: %s, want %s by %q", gaveUp, v.Value, kinds, v.Reasons, want, wantKinds)
		}
	}
}

// notOnR changes p to a run whose call name R did not accept: its gate
// refused the offer, or without refused Kamailio sent it to R2.
func notOnR(p *passing, name string, refused bool) {
	id, first := "m05"+name+"-a", true
	i := slices.IndexFunc(p.records, func(r journal.Record) bool { return r.CallID == id })
	offer := slices.Clone(p.records[i : i+2])
	offer[1].Result = "error"
	p.records = slices.DeleteFunc(p.records, func(r journal.Record) bool { return r.CallID == id })
	p.backend = slices.DeleteFunc(p.backend, func(m string) bool { return strings.Contains(m, id) })
	var bridge []capture.UDP
	for _, u := range p.bridge {
		if u.Dst == testGates["R"] && strings.Contains(string(u.Payload), id) {
			if !refused {
				u.Dst = testGates["R2"]
			} else if !first {
				continue
			}
			first = false
			cookie, _, _ := strings.Cut(string(u.Payload), " ")
			bridge = append(bridge, u)
			u.Src, u.Dst, u.Payload = u.Dst, u.Src, []byte(cookie+" "+dict("error-reason", "no ports", "result", "error"))
			if !refused {
				continue
			}
		}
		bridge = append(bridge, u)
	}
	p.bridge = bridge
	if refused {
		p.records = slices.Insert(p.records, 0, offer...)
	}
}

// c3Taken has R's gate accept c3's offer and end the call itself.
func c3Taken(p *passing) {
	p.c3Reply = dict("result", "ok")
	p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("3_3 ")) }) // no delete of it yet
	p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r0", CallID: "m05c3-b"}, journal.Record{Kind: journal.Reply, ID: "r0", CallID: "m05c3-b", Result: "ok"},
		journal.Record{Kind: journal.Request, CallID: "m05c3-b"}, journal.Record{Kind: journal.Reply, CallID: "m05c3-b", Result: "ok"})
}

// violations are changes to a run that fail it whatever became of c1, c2
// and c5, by the row each fails.
var violations = map[string]func(*passing){
	"m05-n1": func(p *passing) {
		p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r10", CallID: "m05n1-a"})
	},
	"m05-drain":      func(p *passing) { p.cleaning = 111 },
	"m05-c3-refused": c3Taken,
}

// A call that R did not accept voids the run and what is judged of that
// call. What other rows see still fails the run.
func TestM05JudgeNotOnR(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refused bool
		kinds   []string
		reason  string
	}{
		{"c1", true, []string{"gatefault-image", "m05-c1-dialog", "m05-placement"}, "R: it did not accept c1"},
		{"c1", false, []string{"gatefault-image", "m05-c1-dialog", "m05-placement"}, "environment: Kamailio sent R no offer of c1"},
		{"c2", true, []string{"gatefault-image", "m05-c2-answer", "m05-c2-media", "m05-placement"}, "R: it did not accept c2"},
		{"c2", false, []string{"gatefault-image", "m05-c2-answer", "m05-c2-media", "m05-placement"}, "environment: Kamailio sent R no offer of c2"},
		{"c5", true, []string{"gatefault-image", "m05-c5-dropped", "m05-placement"}, "R: it did not accept c5"},
		{"c5", false, []string{"gatefault-image", "m05-c5-dropped", "m05-placement"}, "environment: Kamailio sent R no offer of c5"},
	} {
		run := func(change func(*passing)) (*runjson.Verdict, []string) {
			p := passingRun()
			notOnR(&p, tc.name, tc.refused)
			change(&p)
			return verdictOf(t, p.write(t))
		}
		if v, kinds := run(func(*passing) {}); v.Value != "INVALID" || !slices.Equal(kinds, tc.kinds) || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
			t.Errorf("%s, refused %t: verdict %s by %q: %s; want INVALID by %q with %q", tc.name, tc.refused, v.Value, kinds, v.Reasons, tc.kinds, tc.reason)
		}
		for kind, change := range violations {
			if v, kinds := run(change); v.Value != "FAIL" || !slices.Equal(kinds, []string{kind}) {
				t.Errorf("%s, refused %t, %s: verdict %s by %q, want FAIL by it", tc.name, tc.refused, kind, v.Value, kinds)
			}
		}
		if v, kinds := run(func(p *passing) { p.unsealed = true }); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-drain"}) {
			t.Errorf("%s, refused %t, journal not sealed: verdict %s by %q, want FAIL by m05-drain", tc.name, tc.refused, v.Value, kinds)
		}
	}
}

// R's gate passed on the offer of c1, c2 or c5, had no answer, and sealed
// its journal without an end of that call.
func TestM05JudgeOutcomeUnknown(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"c1", "c2", "c5"} {
		p := passingRun()
		notOnR(&p, name, true)
		p.records = slices.Delete(p.records, 1, 2)
		unsent := p
		p.backend = append([]string{fmt.Sprintf("%032x-1 %s", 2, dict("call-id", "m05"+name+"-a", "command", "offer"))}, p.backend...)
		if v, kinds := verdictOf(t, p.write(t)); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-barrier"}) {
			t.Errorf("%s: verdict %s by %q: %s, want FAIL by m05-barrier", name, v.Value, kinds, v.Reasons)
		}
		if v, _ := verdictOf(t, unsent.write(t)); v.Value != "INVALID" {
			t.Errorf("%s, offer not passed on: verdict %s: %s, want INVALID", name, v.Value, v.Reasons)
		}
	}
}

// After Kamailio gave up on R, a request of c1 or c2 that R did not get
// voids the run. What R did wrong all the same still fails it.
func TestM05JudgeStall(t *testing.T) {
	t.Parallel()
	gaveUp := func(p *passing) {
		p.kamailio += `ERROR: rtpengine: send_rtpp_command(): timeout waiting reply for command "offer" from RTPEngine <udp:10.77.0.11:16450>` + "\n"
	}
	// toR2 sends c1's and c2's requests after the cutoff to R2.
	toR2 := func(p *passing) {
		gaveUp(p)
		p.records = slices.DeleteFunc(p.records, func(r journal.Record) bool { return r.ID >= "r5" && r.ID <= "r9" })
		p.backend = nil
		for i, u := range p.bridge {
			if u.Dst == testGates["R"] && u.At.After(sec(40)) && !strings.Contains(string(u.Payload), "m05c4-") {
				p.bridge[i].Dst = testGates["R2"]
			}
		}
		// The gate ended both itself.
		for _, id := range []string{"m05c1-a", "m05c2-a"} {
			p.records = append(p.records, journal.Record{Kind: journal.Request, CallID: id}, journal.Record{Kind: journal.Reply, CallID: id, Result: "ok"})
		}
	}
	run := func(changes ...func(*passing)) (*runjson.Verdict, []string) {
		p := passingRun()
		for _, change := range changes {
			change(&p)
		}
		return verdictOf(t, p.write(t))
	}
	if v, kinds := run(toR2); v.Value != "INVALID" || !slices.Equal(kinds, []string{"gatefault-image", "m05-c1-dialog", "m05-c2-answer", "m05-stall"}) {
		t.Errorf("c1 and c2 on R2: verdict %s by %q: %s, want INVALID", v.Value, kinds, v.Reasons)
	}
	if v, kinds := run(toR2, func(p *passing) { // R waits for c1 and c2
		p.draining, p.unsealed = true, true
		p.records = p.records[:len(p.records)-4]
	}); v.Value != "INVALID" || !slices.Contains(kinds, "m05-drain") {
		t.Errorf("c1 and c2 on R2, drain not ended: verdict %s by %q: %s, want INVALID by m05-drain too", v.Value, kinds, v.Reasons)
	}
	early := func(p *passing) { // to R2, and before c3's offer to R at 30 s
		p.bridge = append(p.bridge, ngDatagram(20, "R2", "1_9", "offer", "m05c1-a"))
		slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	}
	if v, kinds := run(gaveUp, early); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-c1-dialog"}) {
		t.Errorf("c1 on R2 before the time-out: verdict %s by %q: %s, want FAIL by m05-c1-dialog", v.Value, kinds, v.Reasons)
	}
	pinged := func(p *passing) { // by the executor, before c1 went to R2, and answered after 3 s
		early(p)
		const cookie = "ABCDEFGHIJKLMNOPQRSTUVWX27"
		executor := netip.AddrPortFrom(testTopology.Kamailio.IP, 41000)
		p.bridge = append(p.bridge, datagram(15, executor, testGates["R"], cookie+" d7:command4:pinge"),
			datagram(18, testGates["R"], executor, cookie+" d6:result4:ponge"))
		slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	}
	if v, kinds := run(gaveUp, pinged); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-c1-dialog"}) {
		t.Errorf("a late answer to the executor's ping: verdict %s by %q: %s, want FAIL by m05-c1-dialog", v.Value, kinds, v.Reasons)
	}
	fails := maps.Clone(violations)
	fails["m05-c1-dialog"] = func(p *passing) { p.backend = p.backend[:len(p.backend)-1] }
	for kind, change := range fails {
		if v, kinds := run(gaveUp, change); v.Value != "FAIL" || !slices.Equal(kinds, []string{kind}) {
			t.Errorf("%s: verdict %s by %q: %s, want FAIL by it", kind, v.Value, kinds, v.Reasons)
		}
	}
	if v, kinds := run(gaveUp, func(p *passing) { p.unsealed = true }); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-drain"}) {
		t.Errorf("journal not sealed: verdict %s by %q, want FAIL by m05-drain", v.Value, kinds)
	}
	// c3's offer, the first request without an answer, came at 30 s.
	for at, verdict := range map[int]runjson.VerdictValue{25: "FAIL", 45: "INVALID"} {
		refused := func(p *passing) {
			i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) })
			p.bridge[i] = sipDatagram(at, "INVITE", "m05c2-a", 503)
			slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		}
		if v, kinds := run(gaveUp, refused); v.Value != verdict || !slices.Contains(kinds, "m05-c2-answer") {
			t.Errorf("c2 refused at %d s: verdict %s by %q: %s, want %s by m05-c2-answer", at, v.Value, kinds, v.Reasons, verdict)
		}
	}
	other := func(p *passing) { p.bridge = slices.Insert(p.bridge, 4, sipDatagram(20, "UPDATE", "m05c2-a", 500)) }
	if v, kinds := run(other); v.Value != "INVALID" || !slices.Equal(kinds, []string{"gatefault-image"}) {
		t.Errorf("an UPDATE of c2 refused: verdict %s by %q: %s, want INVALID by gatefault-image", v.Value, kinds, v.Reasons)
	}
}

// moved returns udps with the datagrams at from that contain text at to.
func moved(udps []capture.UDP, text string, from, to int) []capture.UDP {
	for i, u := range udps {
		if u.At.Equal(sec(float64(from))) && strings.Contains(string(u.Payload), text) {
			udps[i].At = sec(float64(to))
		}
	}
	slices.SortStableFunc(udps, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	return udps
}

// A run that left the schedule is void, with what rests on the step it
// missed. What other rows see still fails it.
func TestM05JudgeOffSchedule(t *testing.T) {
	t.Parallel()
	early := func(p *passing) { p.bridge = moved(p.bridge, "m05c5-a", 26, 9) }
	answeredC2 := func(p *passing) {
		p.bridge = moved(p.bridge, "m05c2-a", 45, 39)
		_, p.c1 = c1Call()
		p.c1.addC2(39)
	}
	noDelete := func(p *passing) { // R's own end of c1, for a BYE that Kamailio did not pass on
		p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool { return u.At.Equal(sec(80)) })
		p.backend = p.backend[:4]
		p.records = append(p.records[:len(p.records)-2], journal.Record{Kind: journal.Request, CallID: "m05c1-a"},
			journal.Record{Kind: journal.Reply, CallID: "m05c1-a", Result: "ok"})
	}
	stopped := func(p *passing) { // after step 5, with R still serving
		p.steps, p.serving, p.unsealed, p.stopped = 5, true, true, 31
		p.records, p.backend = p.records[:8], nil
		p.hold = ""
		c3Taken(p)
	}
	noBye := func(p *passing) {
		noDelete(p)
		p.records = p.records[:len(p.records)-2]
	}
	inDrain := func(p *passing) { p.draining, p.unsealed = true, true }
	inCall := func(p *passing) { // 4 s after step 7
		p.steps, p.draining, p.unsealed, p.stopped = 7, true, true, 44
		p.records, p.backend = p.records[:8], nil
	}
	lostResume := func(p *passing) { // Kamailio does not pass c1's resume on, and the driver stops 10 s later
		noBye(p)
		p.steps, p.draining, p.unsealed, p.stopped = 7, true, true, 60
		p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool {
			return u.Src.Addr() != testTopology.UAs[0].IP && bytes.Contains(u.Payload, []byte("CSeq: 3 INVITE"))
		})
		p.c1.staysHeld(50)
	}
	noAnswer := func(p *passing) { // Kamailio does not pass on the 200 to c1's hold, so ua-a never resumes
		p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool {
			return bytes.Contains(u.Payload, []byte("CSeq: 3 INVITE")) ||
				u.Dst.Addr() == testTopology.UAs[0].IP && bytes.Contains(u.Payload, []byte("CSeq: 2 INVITE"))
		})
		p.c1.staysHeld(45)
	}
	add := func(change func(*passing), more func(*passing)) func(*passing) {
		return func(p *passing) { change(p); more(p) }
	}
	for _, tc := range []struct {
		name    string
		change  func(*passing)
		verdict runjson.VerdictValue
		kinds   []string
	}{
		{"c5's BYE early", early, "INVALID", []string{"gatefault-image", "m05-schedule"}},
		{"c2 answered before the cutoff", answeredC2, "INVALID", []string{"gatefault-image", "m05-c2-answer", "m05-schedule"}},
		{"no BYE of c1", noDelete, "INVALID", []string{"gatefault-image", "m05-c1-dialog", "m05-c1-media"}},
		{"c1's hold not answered at ua-a", noAnswer, "FAIL", []string{"m05-c1-media"}},
		{"c1's BYE not passed on", add(noDelete, func(p *passing) {
			p.bridge = append(p.bridge, sipDatagram(80, "BYE", "m05c1-a", 0))
		}), "FAIL", []string{"m05-c1-dialog"}},
		{"c1's BYE not passed on, c5's BYE early", add(noDelete, func(p *passing) {
			p.bridge = append(p.bridge, sipDatagram(80, "BYE", "m05c1-a", 0))
			early(p)
		}), "FAIL", []string{"m05-c1-dialog"}},
		{"stopped", stopped, "INVALID", []string{"gatefault-image", "m05-barrier", "m05-c1-dialog", "m05-c1-media", "m05-c2-answer", "m05-c2-media", "m05-c3-refused", "m05-c4",
			"m05-c5-dropped", "m05-cutoff", "m05-drain", "m05-n1", "m05-schedule"}},
		{"stopped, and R sends c1 nothing for 3 s", add(stopped, func(p *passing) { p.c1.relayStops(20, 23) }), "FAIL", []string{"m05-c1-media"}},
		{"stopped, R sends c1 nothing for 3 s, and rtp.pcap is missing", add(stopped, func(p *passing) {
			p.c1.relayStops(20, 23)
			p.c1.edit = map[string]func([]byte) []byte{"rtp.pcap": nil}
		}), "FAIL", []string{"m05-c1-media"}},
		{"stopped after c1's resume did not reach ua-b", lostResume, "FAIL", []string{"m05-c1-media"}},
		{"stopped after the drain, block cleaned early", func(p *passing) { p.steps, p.cleaning = 6, 111 }, "FAIL", []string{"m05-drain"}},
		{"stopped after the drain", func(p *passing) { p.steps = 7 }, "INVALID", []string{"gatefault-image", "m05-schedule"}},
		{"stopped in the calls", inCall, "INVALID", []string{"gatefault-image", "m05-barrier", "m05-c1-dialog", "m05-c1-media", "m05-c2-answer", "m05-c2-media", "m05-c4", "m05-c5-dropped", "m05-drain", "m05-schedule"}},
		{"stopped in the calls, journal ended", add(inCall, func(p *passing) {
			p.records = append(p.records, journal.Record{Kind: journal.Terminated, ID: "e1", Result: "Lost"})
		}), "FAIL", []string{"m05-drain"}},
		{"stopped after the drain, journal not sealed", func(p *passing) { p.steps, p.unsealed = 7, true }, "FAIL", []string{"m05-drain"}},
		{"drain not ended, step 3 not logged", func(p *passing) { p.draining, p.unsealed, p.unlogged = true, true, 3 }, "FAIL", []string{"m05-drain"}},
		{"no BYE of c1, drain not ended", add(noBye, inDrain), "INVALID", []string{"gatefault-image", "m05-barrier", "m05-c1-dialog", "m05-c1-media", "m05-c5-dropped", "m05-drain"}},
		{"no BYE of c1, drain not ended, c1 dropped", add(add(noBye, inDrain), func(p *passing) {
			p.records = append(p.records, journal.Record{Kind: journal.Dropped, CallID: "m05c1-a"})
		}), "FAIL", []string{"m05-barrier", "m05-drain"}},
		{"R ended c1 itself, drain not ended", add(noDelete, inDrain), "FAIL", []string{"m05-drain"}},
		{"no BYE of c1, drain not ended, block cleaned", add(noBye, func(p *passing) { p.draining, p.skipped, p.unsealed = true, true, true }), "FAIL", []string{"m05-drain"}},
		{"drain not ended", inDrain, "FAIL", []string{"m05-drain"}},
	} {
		p := passingRun()
		tc.change(&p)
		v, kinds := verdictOf(t, p.write(t))
		if v.Value != tc.verdict || !slices.Equal(kinds, tc.kinds) {
			t.Errorf("%s: verdict %s by %q: %s, want %s by %q", tc.name, v.Value, kinds, v.Reasons, tc.verdict, tc.kinds)
		}
		if strings.Contains(fmt.Sprint(v.Reasons), "no 180") { // c2's 180 is in each run, the cutoff not
			t.Errorf("%s: %s", tc.name, v.Reasons)
		}
	}
	for name, change := range map[string]func(*passing){"c5's BYE early": early, "c2 answered before the cutoff": answeredC2,
		"stopped before step 8": func(p *passing) { p.steps = 7 }} {
		for kind, violation := range violations {
			p := passingRun()
			change(&p)
			violation(&p)
			if v, kinds := verdictOf(t, p.write(t)); v.Value != "FAIL" || !slices.Equal(kinds, []string{kind}) {
				t.Errorf("%s, %s: verdict %s by %q, want FAIL by it", name, kind, v.Value, kinds)
			}
		}
	}
	for file, b := range map[string]string{
		"blockquarantines.json": `{"kind": "List", "items": [{"metadata": {"name": "q1"}, "spec": {"block": "b0", "reason": "UnplannedEnd"}}]}`,
		"node-events.jsonl": `{"kind": "epoch-ready", "data": {"epoch": "e1", "block": "b0"}}` + "\n" +
			`{"kind": "block-state", "realtime": 1, "data": {"block": "b0", "from": "Serving", "to": "Quarantined"}}` + "\n",
	} {
		p := passingRun()
		stopped(&p)
		dir := p.write(t)
		changeFile(t, filepath.Join(dir, file), func([]byte) []byte { return []byte(b) })
		if v, kinds := verdictOf(t, dir); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-drain"}) {
			t.Errorf("stopped, quarantined in %s: verdict %s by %q, want FAIL by m05-drain", file, v.Value, kinds)
		}
	}
}

// What no drain has fails a run whose driver stopped too, 6 or 7 steps in.
func TestM05JudgeStoppedWrong(t *testing.T) {
	t.Parallel()
	replace := func(old, new string) func([]byte) []byte {
		return func(b []byte) []byte { return bytes.Replace(b, []byte(old), []byte(new), 1) }
	}
	for _, tc := range []struct {
		file, reason string
		change       func([]byte) []byte
	}{
		{"relayepoch.json", `ended for "RelayLost"`, replace("PlannedEnd", "RelayLost")},
		{"node-events.jsonl", "from Draining to Available", replace(`"from":"Draining","to":"Cleaning"`, `"from":"Draining","to":"Available"`)},
		{"relay-R.log", "but the journal's seal is at seq 26", replace("seq=26", "seq=25")},
		{"relayepochs-watch.json", "from Ended back to Registrable", func(b []byte) []byte {
			first, _, _ := bytes.Cut(b, []byte("}{"))
			return slices.Concat(b, first, []byte("}"))
		}},
	} {
		for _, steps := range []int{6, 7} {
			p := passingRun()
			p.steps = steps
			dir := p.write(t)
			changeFile(t, filepath.Join(dir, tc.file), tc.change)
			if v, kinds := verdictOf(t, dir); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-drain"}) || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
				t.Errorf("%s changed, %d steps: verdict %s by %q: %s, want FAIL by m05-drain for %q", tc.file, steps, v.Value, kinds, v.Reasons, tc.reason)
			}
		}
	}
}

// A time counts as missed only when the capture that lacks it is whole.
func TestM05JudgeTimeNotCaptured(t *testing.T) {
	t.Parallel()
	for reason, parts := range map[string][]string{"c2 was not ringing at the cutoff: no 180": {"SIP/2.0 180", "m05c2-a"},
		"c3 did not land on R": {"5:offer", "m05c3-"}, "c5's BYE is not in the bridge capture": {"BYE", "m05c5-a"}} {
		p := passingRun()
		n := len(p.bridge)
		p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool {
			return bytes.Contains(u.Payload, []byte(parts[0])) && bytes.Contains(u.Payload, []byte(parts[1]))
		})
		dir := p.write(t)
		if v, _ := verdictOf(t, dir); len(p.bridge) == n || !strings.Contains(fmt.Sprint(v.Reasons), "m05-schedule: "+reason) {
			t.Errorf("voided by %s, want m05-schedule: %s", v.Reasons, reason)
		}
		changeFile(t, filepath.Join(dir, "bridge.pcap"), pcaptest.SnapLast)
		if _, kinds := verdictOf(t, dir); slices.Contains(kinds, "m05-schedule") || !slices.Contains(kinds, "m05-captures") {
			t.Errorf("%s, last frame cut short: voided by %q, want m05-captures and not m05-schedule", reason, kinds)
		}
	}
}

// R's gate refuses c3 a millisecond after the release. The bridge capture's
// clock may be off from R's node's by 15 ms either way, and that decides
// neither this nor what a refusal before the release or none at all shows.
func TestM05JudgeBridgeClock(t *testing.T) {
	t.Parallel()
	released := func(at time.Time) func(*passing) {
		return func(p *passing) {
			p.hold = fmt.Sprintf("%d hit gate/request-read\n%d released gate/request-read\n", sec(30).UnixNano(), at.UnixNano())
		}
	}
	for _, ahead := range []time.Duration{-15 * time.Millisecond, 0, 15 * time.Millisecond} {
		for _, tc := range []struct {
			name    string
			change  func(*passing)
			verdict runjson.VerdictValue
			kind    string
		}{
			{"refused after the release", released(sec(42).Add(-time.Millisecond)), "INVALID", "gatefault-image"},
			{"refused before the release", released(sec(42).Add(time.Millisecond)), "FAIL", "m05-c3-refused"},
			{"accepted", c3Taken, "FAIL", "m05-c3-refused"},
		} {
			p := passingRun()
			p.ahead = ahead
			tc.change(&p)
			if v, kinds := verdictOf(t, p.write(t)); v.Value != tc.verdict || !slices.Equal(kinds, []string{tc.kind}) && tc.name != "accepted" {
				t.Errorf("%s, bridge %v ahead: verdict %s by %q: %s; want %s by %s", tc.name, ahead, v.Value, kinds, v.Reasons, tc.verdict, tc.kind)
			}
		}
	}
}

// A call that missed its time voids the run, but not a violation that the
// run shows.
func TestM05JudgeMissedTime(t *testing.T) {
	t.Parallel()
	noBye := func(p *passing) {
		p.bridge = slices.DeleteFunc(p.bridge, func(u capture.UDP) bool {
			return bytes.HasPrefix(u.Payload, []byte("BYE")) && bytes.Contains(u.Payload, []byte("m05c5-a"))
		})
	}
	noRelease := func(p *passing) { p.hold, _, _ = strings.Cut(p.hold, "\n") }
	timer := func(p *passing) {
		i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200")) })
		p.bridge[i] = sipDatagram(128, "INVITE", "m05c2-a", 408)
	}
	accepted := func(p *passing) { // after the relay's third request to RTPengine, which was its last before the cutoff
		c3Taken(p)
		p.backend = append(p.backend, fmt.Sprintf("%032x-9 %s", 2, dict("call-id", "m05c3-b", "command", "offer")))
	}
	refused := func(p *passing) {
		i := slices.IndexFunc(p.records, func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == "r5" })
		p.records[i].Result = "error"
	}
	for _, tc := range []struct {
		name      string
		missed    func(*passing)
		violation func(*passing)
		shutdown  bool // of RTPengine before the drain ended
		kind      string
	}{
		{"no BYE of c5", noBye, func(*passing) {}, true, "m05-c5-dropped"},
		{"no release of c3's offer", noRelease, accepted, false, "m05-c3-refused"},
		{"c2 ended by the INVITE timer", timer, refused, false, "m05-c2-answer"},
	} {
		for _, violated := range []bool{false, true} {
			p := passingRun()
			tc.missed(&p)
			if violated {
				tc.violation(&p)
			}
			dir := p.write(t)
			if violated && tc.shutdown {
				changeFile(t, filepath.Join(dir, "relay-R.log"), func(b []byte) []byte {
					i := bytes.LastIndex(b, []byte("time="))
					return slices.Concat(b[:i], fmt.Appendf(nil, "[%d.000000] INFO: [core] Version 13 shutting down\n", sec(111).Unix()), b[i:])
				})
			}
			v, kinds := verdictOf(t, dir)
			if !violated && v.Value != "INVALID" || violated && (v.Value != "FAIL" || !slices.Contains(kinds, tc.kind)) {
				t.Errorf("%s, violation %t: verdict %s by %q: %s", tc.name, violated, v.Value, kinds, v.Reasons)
			}
		}
	}
}

// An epoch in phase Quarantined fails the run, also one that stopped early.
func TestM05JudgeQuarantinedPhase(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"relayepochs-watch.json", "relayepoch.json"} {
		for _, stopped := range []bool{false, true} {
			p, phase := passingRun(), `"Ended"`
			if stopped {
				p.steps, p.draining, p.unsealed, phase = 7, true, true, `"Draining"`
			}
			dir := p.write(t)
			changeFile(t, filepath.Join(dir, file), func(b []byte) []byte {
				if !bytes.Contains(b, []byte(phase)) {
					t.Fatalf("%s has no phase %s", file, phase)
				}
				return bytes.ReplaceAll(b, []byte(phase), []byte(`"Quarantined"`))
			})
			if v, kinds := verdictOf(t, dir); v.Value != "FAIL" || !slices.Contains(kinds, "m05-drain") {
				t.Errorf("%s, stopped %t: verdict %s by %q: %s, want FAIL by m05-drain", file, stopped, v.Value, kinds, v.Reasons)
			}
		}
	}
}

// A watch of the RelayEpochs that was cut before R's end is no violation.
func TestM05JudgeWatchCut(t *testing.T) {
	t.Parallel()
	for cleaning, verdict := range map[float64]runjson.VerdictValue{0: "INVALID", 80: "FAIL"} {
		p := passingRun()
		if cleaning > 0 {
			p.cleaning = cleaning
		}
		dir := p.write(t)
		changeFile(t, filepath.Join(dir, "relayepochs-watch.json"), func(b []byte) []byte { return b[:bytes.LastIndex(b, []byte("}{"))+1] })
		if v, kinds := verdictOf(t, dir); v.Value != verdict || !slices.Contains(kinds, "m05-drain") {
			t.Errorf("no Ended in the watch, block cleaned at %v s: verdict %s by %q: %s, want %s by m05-drain", cleaning, v.Value, kinds, v.Reasons, verdict)
		}
	}
}

// R's log cut short is no violation, wherever it ends. A run that shows
// one all the same fails.
func TestM05JudgeLogCut(t *testing.T) {
	t.Parallel()
	for _, lines := range []int{0, 1, 3} {
		for _, tc := range []struct {
			name    string
			change  func(*passing)
			verdict runjson.VerdictValue
			kind    string
		}{
			{"no violation", func(*passing) {}, "INVALID", "m05-c5-dropped"},
			{"no violation in the drain", func(*passing) {}, "INVALID", "m05-drain"},
			{"R's journal not sealed", func(p *passing) { p.unsealed = true }, "FAIL", "m05-drain"},
			{"block cleaned at c1's delete", func(p *passing) { p.cleaning = 80 }, "FAIL", "m05-drain"},
			{"c1's delete not forwarded", func(p *passing) { p.backend = p.backend[:len(p.backend)-1] }, "FAIL", "m05-c1-dialog"},
			{"n1 in R's journal", func(p *passing) {
				p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r10", CallID: "m05n1-a"})
			}, "FAIL", "m05-n1"},
			{"c3 answered", c3Taken, "FAIL", "m05-c3-refused"},
			{"c3 released and accepted before the cutoff", func(p *passing) {
				p.hold = fmt.Sprintf("%d hit gate/request-read\n%d released gate/request-read\n", sec(30).UnixNano(), sec(39).UnixNano())
				c3Taken(p)
				p.backend = append([]string{fmt.Sprintf("%032x-3 %s", 2, dict("call-id", "m05c3-b", "command", "offer"))}, p.backend...)
			}, "INVALID", "m05-c3-refused"},
		} {
			p := passingRun()
			tc.change(&p)
			dir := p.write(t)
			changeFile(t, filepath.Join(dir, "relay-R.log"), func(b []byte) []byte {
				return bytes.Join(bytes.SplitAfter(b, []byte("\n"))[:lines], nil)
			})
			if v, kinds := verdictOf(t, dir); v.Value != tc.verdict || !slices.Contains(kinds, tc.kind) {
				t.Errorf("%s, R's log cut after %d lines: verdict %s by %q, want %s by %s", tc.name, lines, v.Value, kinds, tc.verdict, tc.kind)
			}
		}
	}
}

// A bridge capture that ended before c3 landed on R and n1 was placed
// voids the run by the requests of R's journal that it lacks. c3 or n1 in
// the journal or at RTPengine fails the run all the same.
func TestM05JudgeStopped(t *testing.T) {
	t.Parallel()
	journaled := func(id string) func(*passing) {
		return func(p *passing) {
			p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r10", CallID: id})
		}
	}
	for _, tc := range []struct {
		name    string
		change  func(*passing)
		verdict runjson.VerdictValue
		kind    string
		reason  string
	}{
		{"no violation", func(*passing) {}, "INVALID", "m05-captures", "bridge.pcap lacks 6 requests that R's journal has: r11 of m05c4-a, r5 of m05c2-a"},
		{"n1 in the journal", journaled("m05n1-a"), "FAIL", "m05-n1", "R's journal has a record of n1"},
		{"c3 in the journal", journaled("m05c3-b"), "FAIL", "m05-c3-refused", "the journal has a record of m05c3-b"},
		{"n1 at RTPengine", func(p *passing) {
			p.backend = append(p.backend, fmt.Sprintf("%032x-9 %s", 1, dict("call-id", "m05n1-a", "command", "offer")))
		}, "FAIL", "m05-n1", "carries n1"},
		{"c3 in RTPengine's list", func(p *passing) {
			p.backend = append(p.backend, fmt.Sprintf("%032x-9 d5:callsl7:m05c3-be6:result2:oke", 1))
		}, "FAIL", "m05-c3-refused", "RTPengine's connection carries m05c3-b"},
	} {
		p := passingRun()
		p.stopped = 29.5
		tc.change(&p)
		v, kinds := verdictOf(t, p.write(t))
		if v.Value != tc.verdict || !slices.Contains(kinds, tc.kind) || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
			t.Errorf("%s: verdict %s by %q: %s; want %s by %q with %q", tc.name, v.Value, kinds, v.Reasons, tc.verdict, tc.kind, tc.reason)
		}
	}
	// c1Media goes by what tcpdump printed, so that comes first.
	p := passingRun()
	p.stopped = 29.5
	dir := p.write(t)
	changeFile(t, filepath.Join(dir, "bridge.pcap.stderr"), func([]byte) []byte { return []byte("tcpdump: listening on br\n") })
	if v, _ := verdictOf(t, dir); !strings.Contains(fmt.Sprint(v.Reasons), "bridge.pcap: tcpdump printed no kernel drop count") {
		t.Errorf("tcpdump killed: %s", v.Reasons)
	}
}

// A run whose fault never fired, or whose admission never closed, is void,
// but what needs neither still fails it.
func TestM05JudgeNoFault(t *testing.T) {
	t.Parallel()
	noFault := func(p *passing) { p.hits, p.hold = "", ""; c3Taken(p) }
	noClose := func(p *passing) { p.open = true }
	for _, tc := range []struct {
		name    string
		fault   func(*passing)
		change  func(*passing)
		verdict runjson.VerdictValue
		kinds   []string
	}{
		{"no fault", noFault, func(*passing) {}, "INVALID", []string{"gatefault-hits", "gatefault-image", "m05-c3-refused", "m05-c4", "m05-cutoff"}},
		{"no fault, c1's delete not forwarded", noFault, func(p *passing) { p.backend = p.backend[:4] }, "FAIL", []string{"m05-c1-dialog"}},
		{"no fault, block cleaned early", noFault, func(p *passing) { p.cleaning = 111 }, "FAIL", []string{"m05-drain"}},
		{"no fault, n1 in the journal", noFault, func(p *passing) {
			p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r10", CallID: "m05n1-a"})
		}, "FAIL", []string{"m05-n1"}},
		{"hit twice, c3 answered", func(p *passing) { p.hits += p.hits }, c3Taken, "FAIL", []string{"m05-c3-refused"}},
		{"no close", noClose, func(*passing) {}, "INVALID", []string{"gatefault-image", "m05-cutoff"}},
		{"no close, c5's BYE early", noClose, func(p *passing) { p.bridge[4] = sipDatagram(14, "BYE", "m05c5-a", 0) },
			"INVALID", []string{"gatefault-image", "m05-cutoff", "m05-schedule"}},
		{"no close, block cleaned early", noClose, func(p *passing) { p.cleaning = 111 }, "FAIL", []string{"m05-drain"}},
	} {
		p := passingRun()
		tc.fault(&p)
		tc.change(&p)
		if v, kinds := verdictOf(t, p.write(t)); v.Value != tc.verdict || !slices.Equal(kinds, tc.kinds) {
			t.Errorf("%s: verdict %s by %q: %s; want %s by %q", tc.name, v.Value, kinds, v.Reasons, tc.verdict, tc.kinds)
		}
	}
	// fault-hits.log is read by its row alone.
	dir := passingRun().write(t)
	if err := os.Remove(filepath.Join(dir, "fault-hits.log")); err != nil {
		t.Fatal(err)
	}
	if v, kinds := verdictOf(t, dir); v.Value != "INVALID" || !slices.Equal(kinds, []string{"gatefault-hits", "gatefault-image"}) || !strings.Contains(fmt.Sprint(v.Reasons), "fault-hits.log: no such file") {
		t.Errorf("no fault-hits.log: verdict %s by %q: %s", v.Value, kinds, v.Reasons)
	}
}

// Packets that tcpdump dropped void a run, but hide no violation.
func TestM05JudgeDropped(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"bridge.pcap.stderr", "gate.pcap.stderr", "backend.pcap.stderr"} {
		for _, tc := range []struct {
			name    string
			change  func(*passing)
			verdict runjson.VerdictValue
			kind    string
		}{
			{"no violation", func(*passing) {}, "INVALID", "m05-captures"},
			{"n1 in the journal", func(p *passing) {
				p.records = append(p.records, journal.Record{Kind: journal.Request, ID: "r10", CallID: "m05n1-a"})
			}, "FAIL", "m05-n1"},
			{"c3 answered", c3Taken, "FAIL", "m05-c3-refused"},
			{"block cleaned early", func(p *passing) { p.cleaning = 111 }, "FAIL", "m05-drain"},
			{"c3 at RTPengine", func(p *passing) {
				p.backend = append(p.backend, fmt.Sprintf("%032x-9 %s", 1, dict("call-id", "m05c3-b", "command", "offer")))
			}, "FAIL", "m05-c3-refused"},
		} {
			p := passingRun()
			tc.change(&p)
			dir := p.write(t)
			changeFile(t, filepath.Join(dir, file), func(b []byte) []byte {
				return bytes.Replace(b, []byte("\n0 packets dropped"), []byte("\n2 packets dropped"), 1)
			})
			v, kinds := verdictOf(t, dir)
			if v.Value != tc.verdict || !slices.Contains(kinds, tc.kind) {
				t.Errorf("%s, %s: verdict %s by %q: %s; want %s by %s", file, tc.name, v.Value, kinds, v.Reasons, tc.verdict, tc.kind)
			}
		}
	}
}

// A frame that backend.pcap lacks voids a run, and fails no check.
func TestM05JudgeFrameMissed(t *testing.T) {
	t.Parallel()
	p := passingRun()
	for i := range p.backend {
		dir := p.write(t)
		changeFile(t, filepath.Join(dir, "backend.pcap"), func(b []byte) []byte {
			at := 24 // after the file header
			size := func() int { return 16 + int(binary.LittleEndian.Uint32(b[at+8:])) }
			for range i {
				at += size()
			}
			return slices.Delete(b, at, at+size())
		})
		if v, kinds := verdictOf(t, dir); v.Value != "INVALID" || !slices.Contains(kinds, "m05-captures") {
			t.Errorf("without frame %d: verdict %s by %q: %s; want INVALID by m05-captures", i, v.Value, kinds, v.Reasons)
		}
	}
}

// A gap that both UAs made themselves is void in whole captures. A capture
// that is not whole does not show that, and the gap then fails the run.
func TestM05JudgeMedia(t *testing.T) {
	t.Parallel()
	cut := func(b []byte) []byte { return b[:len(b)-5] }
	for _, tc := range []struct {
		name    string
		file    string
		change  func([]byte) []byte
		verdict runjson.VerdictValue
		reason  string
	}{
		{"whole captures", "", nil, "INVALID", ""},
		{"a cut bridge.pcap", "bridge.pcap", cut, "FAIL", "not known: bridge.pcap ends inside a record"},
		{"a cut gate.pcap, which has no media", "gate.pcap", cut, "INVALID", "gate.pcap ends inside a record"},
		{"a cut rtp.pcap", "rtp.pcap", cut, "FAIL", "not known: rtp.pcap ends inside a record"},
		{"a fragment lost in bridge.pcap", "bridge.pcap", loneFragment, "FAIL", "not known: bridge.pcap has 1 fragments not put together"},
		{"a fragment lost in rtp.pcap", "rtp.pcap", loneFragment, "FAIL", "not known: rtp.pcap has 1 fragments not put together"},
	} {
		p := passingRun()
		p.c1.stop()
		dir := p.write(t)
		if tc.file != "" {
			changeFile(t, filepath.Join(dir, tc.file), tc.change)
		}
		v, kinds := verdictOf(t, dir)
		if v.Value != tc.verdict || tc.verdict == "FAIL" && !slices.Contains(kinds, "m05-c1-media") || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
			t.Errorf("%s: verdict %s by %q: %s; want %s with %q", tc.name, v.Value, kinds, v.Reasons, tc.verdict, tc.reason)
		}
	}
}

// c2's media count from a second after its answer at 45 to its BYE at 55. A
// gap that R makes fails the run, also with one of c2's files missing.
func TestM05JudgeC2Media(t *testing.T) {
	t.Parallel()
	quiet := func(dst netip.AddrPort, ua string, from, to float64) func(*passing) {
		return func(p *passing) {
			p.c1.rtp, p.c1.in[ua] = drop(p.c1.rtp, dst, from, to), drop(p.c1.in[ua], dst, from, to)
		}
	}
	toD, toC := quiet(uaD, "ua-d", 48, 48.5), quiet(uaC, "ua-c", 48, 48.5)
	without := func(change func(*passing), file string) func(*passing) {
		return func(p *passing) {
			change(p)
			p.c1.edit = map[string]func([]byte) []byte{file: nil}
		}
	}
	whole := func(*passing) {}
	for _, tc := range []struct {
		name    string
		change  func(*passing)
		verdict runjson.VerdictValue
		reason  string
	}{
		{"R sends ua-d nothing for 0.5 s", toD, "FAIL", "c2, ua-c to ua-d: "},
		{"R sends ua-c nothing for 0.5 s", toC, "FAIL", "c2, ua-d to ua-c: "},
		{"R sends ua-d nothing at all", quiet(uaD, "ua-d", 45, 55), "FAIL", "c2, ua-c to ua-d: "},
		{"R sends ua-d nothing for 0.5 s, no rtp.pcap", without(toD, "rtp.pcap"), "FAIL", "c2, ua-c to ua-d: "},
		{"R sends ua-d nothing for 0.5 s, no log of ua-d", without(toD, "c2-1/ua-d/out/rtp-in.tsv"), "FAIL", "c2, ua-c to ua-d: "},
		{"no log of ua-d", without(whole, "c2-1/ua-d/out/rtp-in.tsv"), "INVALID", "open ./c2-1/ua-d/out/rtp-in.tsv: "},
		{"no log of ua-c", without(whole, "c2-1/ua-c/out/rtp-in.tsv"), "INVALID", "open ./c2-1/ua-c/out/rtp-in.tsv: "},
		{"nothing for the first 0.9 s", quiet(uaD, "ua-d", 45, 45.9), "INVALID", ""},
	} {
		p := passingRun()
		tc.change(&p)
		v, kinds := verdictOf(t, p.write(t))
		if v.Value != tc.verdict || slices.Contains(kinds, "m05-c2-media") != (tc.reason != "") || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
			t.Errorf("%s: verdict %s by %q: %s, want %s by m05-c2-media with %q", tc.name, v.Value, kinds, v.Reasons, tc.verdict, tc.reason)
		}
	}
}

// A bridge capture that lost only the first 200 to ua-a does not hide what R
// did before the hold.
func TestM05JudgeNo200(t *testing.T) {
	t.Parallel()
	p := passingRun()
	p.c1.relayStops(30, 33)
	i := slices.IndexFunc(p.bridge, func(u capture.UDP) bool {
		return u.Dst.Addr() == testTopology.UAs[0].IP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200"))
	})
	p.bridge = slices.Delete(p.bridge, i, i+1)
	dir := p.write(t)
	changeFile(t, filepath.Join(dir, "bridge.pcap.stderr"), func(b []byte) []byte {
		return bytes.Replace(b, []byte("\n0 packets dropped"), []byte("\n1 packets dropped"), 1)
	})
	if v, kinds := verdictOf(t, dir); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-c1-media"}) {
		t.Errorf("verdict %s by %q: %s, want FAIL by m05-c1-media", v.Value, kinds, v.Reasons)
	}
}

// loneFragment returns the little-endian pcap b of Ethernet frames with its
// last datagram marked as a first fragment, the rest of which never came.
func loneFragment(b []byte) []byte {
	b = bytes.Clone(b)
	last := 0
	for at := 24; at < len(b); at += 16 + int(binary.LittleEndian.Uint32(b[at+8:])) {
		last = at
	}
	b[last+16+14+6] |= 0x20 // the IPv4 header's more-fragments flag
	return b
}

// changeFile writes what change makes of file's content.
func changeFile(t *testing.T, file string, change func([]byte) []byte) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err == nil {
		err = os.WriteFile(file, change(b), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A capture Judge cannot read whole voids a run without a violation.
func TestM05JudgeCaptures(t *testing.T) {
	t.Parallel()
	cut := func(b []byte) []byte { return b[:len(b)-5] }
	garbage := func([]byte) []byte { return []byte("x") }
	more := func([]byte) []byte { return captured(99) }
	empty := func([]byte) []byte { return nil }
	unread := func(b []byte) []byte {
		return bytes.Replace(b, []byte(" packets received"), []byte("9 packets received"), 1)
	}
	for _, tc := range []struct {
		file   string
		change func([]byte) []byte
		want   string
	}{
		{"bridge.pcap", cut, "bridge.pcap ends inside a record"},
		{"bridge.pcap", pcaptest.SnapLast, "bridge.pcap has 1 frames cut short"},
		{"bridge.pcap", garbage, "captures: "},
		{"gate.pcap", cut, "gate.pcap ends inside a record"},
		{"gate.pcap", garbage, "captures: "},
		{"gate.pcap.stderr", nil, "gate.pcap.stderr: no such file"},
		{"backend.pcap", cut, "backend.pcap ends inside a record"},
		{"backend.pcap", garbage, "captures: "},
		{"bridge.pcap.stderr", more, "tcpdump captured 99 frames, bridge.pcap holds "},
		{"bridge.pcap.stderr", unread, "filter received "},
		{"bridge.pcap.stderr", nil, "bridge.pcap.stderr: no such file"},
		{"backend.pcap.stderr", nil, "backend.pcap.stderr: no such file"},
		{"bridge.pcap.stderr", empty, "bridge.pcap: tcpdump printed no listening line"},
		{"backend.pcap.stderr", empty, "backend.pcap: tcpdump printed no listening line"},
		{"backend.pcap.stderr", more, "tcpdump captured 99 frames, backend.pcap holds "},
	} {
		dir := passingRun().write(t)
		name := filepath.Join(dir, tc.file)
		if tc.change != nil {
			changeFile(t, name, tc.change)
		} else if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		v, kinds := verdictOf(t, dir)
		if v.Value != "INVALID" || !slices.Contains(kinds, "m05-captures") || !strings.Contains(fmt.Sprint(v.Reasons), tc.want) {
			t.Errorf("%s changed: verdict %+v, want INVALID by m05-captures with %q", tc.file, v, tc.want)
		}
	}
}

// A gate.pcap that tcpdump calls whole is still void when it lacks a request
// that R's journal has.
func TestM05JudgeGateLacks(t *testing.T) {
	t.Parallel()
	p := passingRun()
	dir := p.write(t)
	gate := slices.DeleteFunc(p.bridge, func(u capture.UDP) bool {
		return u.Src != testGates["R"] && u.Dst != testGates["R"] || strings.HasPrefix(string(u.Payload), "5_1 ")
	})
	changeFile(t, filepath.Join(dir, "gate.pcap"), func([]byte) []byte { return pcapOf(t, gate) })
	changeFile(t, filepath.Join(dir, "gate.pcap.stderr"), func([]byte) []byte { return captured(len(gate)) })
	if v, kinds := verdictOf(t, dir); v.Value != "INVALID" || !slices.Contains(kinds, "m05-captures") || !strings.Contains(fmt.Sprint(v.Reasons), "gate.pcap lacks 1 requests that R's journal has: r2 of m05c5-a") {
		t.Errorf("verdict %s by %q: %s; want INVALID by m05-captures", v.Value, kinds, v.Reasons)
	}
}

// The barrier waits for a c3 that R accepted: R may not seal its journal
// before c3 ended, and need not end its drain.
func TestM05JudgeC3NotEnded(t *testing.T) {
	t.Parallel()
	for _, draining := range []bool{false, true} {
		p := passingRun()
		p.hold = "" // so R may accept c3
		c3Taken(&p)
		p.records = p.records[:len(p.records)-2]
		p.draining, p.unsealed = draining, draining
		v, kinds := verdictOf(t, p.write(t))
		if draining && (v.Value != "INVALID" || !slices.Contains(kinds, "m05-drain")) || !draining && (v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-barrier"})) {
			t.Errorf("drain not ended %t: verdict %s by %q: %s", draining, v.Value, kinds, v.Reasons)
		}
	}
}

// R's gate accepted c1's offer or c2's answer, which its journal does not
// have, in a run whose driver left the schedule or not.
func TestM05JudgeNotJournaled(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"r1", "r5"} {
		for _, steps := range []int{0, 7} {
			p := passingRun()
			p.steps = steps
			p.records = slices.DeleteFunc(p.records, func(r journal.Record) bool { return r.ID == id })
			if v, kinds := verdictOf(t, p.write(t)); v.Value != "FAIL" || !slices.Contains(kinds, "m05-journal") {
				t.Errorf("journal without %s, %d steps: verdict %s by %q: %s, want FAIL by m05-journal", id, steps, v.Value, kinds, v.Reasons)
			}
		}
	}
}

// Without one of these files the run is void, but n1 on R still fails it,
// and so does c1's offer to R2 before any request that R left unanswered.
func TestM05JudgeMissingFile(t *testing.T) {
	t.Parallel()
	toR2 := func(p *passing) {
		p.bridge = append(p.bridge, ngDatagram(20, "R2", "1_9", "offer", "m05c1-a"))
		slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	}
	for file, rows := range map[string][]string{
		"trigger.log":            {"m05-schedule"},
		"kamailio.log":           {"m05-stall"},
		"hold.log":               {"m05-c3-refused", "m05-c4", "m05-cutoff"},
		"blockquarantines.json":  {"m05-drain"},
		"relay-R.log":            {"m05-barrier", "m05-c5-dropped", "m05-cutoff", "m05-drain"},
		"relayepochs-watch.json": {"m05-drain"},
		"relay-pod.json":         nil,
		"r-epoch":                nil,
		"relayepoch.json":        {"m05-drain"},
	} {
		run := func(change func(*passing)) (*runjson.Verdict, []string) {
			p := passingRun()
			change(&p)
			dir := p.write(t)
			if err := os.Remove(filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}
			return verdictOf(t, dir)
		}
		want := append([]string{"gatefault-image", "m05-files"}, rows...)
		slices.Sort(want)
		if v, kinds := run(func(*passing) {}); v.Value != "INVALID" || !slices.Equal(kinds, want) || !strings.Contains(fmt.Sprint(v.Reasons), file+": no such file") || strings.Contains(fmt.Sprint(v.Reasons), t.Name()) {
			t.Errorf("no %s: verdict %s by %q: %s, want INVALID by %q", file, v.Value, kinds, v.Reasons, want)
		}
		for kind, change := range map[string]func(*passing){"m05-n1": violations["m05-n1"], "m05-c1-dialog": toR2} {
			if v, kinds := run(change); v.Value != "FAIL" || !slices.Equal(kinds, []string{kind}) {
				t.Errorf("no %s, %s: verdict %s by %q: %s, want FAIL by it", file, kind, v.Value, kinds, v.Reasons)
			}
		}
		unsealed := func(p *passing) { p.unsealed = true }
		if v, kinds := run(unsealed); v.Value != "FAIL" && file != "trigger.log" || !slices.Contains(kinds, "m05-drain") {
			t.Errorf("no %s, journal not sealed: verdict %s by %q: %s, want FAIL by m05-drain", file, v.Value, kinds, v.Reasons)
		}
	}
}

// A list of BlockQuarantines without items is not one that was read.
func TestM05JudgeNoQuarantineItems(t *testing.T) {
	t.Parallel()
	p := passingRun()
	p.bqs = "{}"
	want := []string{"gatefault-image", "m05-drain", "m05-files"}
	if v, kinds := verdictOf(t, p.write(t)); v.Value != "INVALID" || !slices.Equal(kinds, want) || !strings.Contains(fmt.Sprint(v.Reasons), "blockquarantines.json has no items") {
		t.Errorf("verdict %s by %q: %s, want INVALID by %q", v.Value, kinds, v.Reasons, want)
	}
}

// Nor is one without a list's kind, but a BlockQuarantine of R's block in it
// fails the run.
func TestM05JudgeNoListKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		block   string
		verdict runjson.VerdictValue
		kinds   []string
	}{
		{"b9", "INVALID", []string{"gatefault-image", "m05-drain", "m05-files"}},
		{"b0", "FAIL", []string{"m05-drain"}},
	} {
		p := passingRun()
		p.bqs = fmt.Sprintf(`{"items": [{"metadata": {"name": "q1"}, "spec": {"block": %q}}]}`, tc.block)
		if v, kinds := verdictOf(t, p.write(t)); v.Value != tc.verdict || !slices.Equal(kinds, tc.kinds) {
			t.Errorf("BlockQuarantine of %s: verdict %s by %q: %s, want %s by %q", tc.block, v.Value, kinds, v.Reasons, tc.verdict, tc.kinds)
		}
	}
}

// Without relayepoch.json, R's epoch and block are still known from the
// watch, or from R's node, and what they did wrong fails the run.
func TestM05JudgeNoRelayEpoch(t *testing.T) {
	t.Parallel()
	quarantined := func(p *passing) {
		p.bqs = `{"kind": "List", "items":[{"metadata":{"name":"q1"},"spec":{"block":"b0"}}]}`
	}
	replace := func(file, old, new string) func(string) {
		return func(dir string) {
			changeFile(t, filepath.Join(dir, file), func(b []byte) []byte {
				if !bytes.Contains(b, []byte(old)) {
					t.Fatalf("%s has no %s", file, old)
				}
				return bytes.Replace(b, []byte(old), []byte(new), 1)
			})
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*passing)
		edit   func(dir string)
	}{
		{"phase Quarantined", nil, replace("relayepochs-watch.json", `"DrainComplete"`, `"Quarantined"`)},
		{"ended for another reason", nil, replace("relayepochs-watch.json", `"phase":"Ended"`, `"phase":"Ended","endReason":"RelayLost"`)},
		{"block to Quarantined", nil, replace("node-events.jsonl", `"to":"Cleaning"`, `"to":"Quarantined"`)},
		{"a BlockQuarantine", quarantined, nil},
		{"a BlockQuarantine, no watch either", quarantined, func(dir string) {
			if err := os.Remove(filepath.Join(dir, "relayepochs-watch.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"cleaned before drained", violations["m05-drain"], nil},
	} {
		p := passingRun()
		if tc.change != nil {
			tc.change(&p)
		}
		dir := p.write(t)
		if tc.edit != nil {
			tc.edit(dir)
		}
		if err := os.Remove(filepath.Join(dir, "relayepoch.json")); err != nil {
			t.Fatal(err)
		}
		if v, kinds := verdictOf(t, dir); v.Value != "FAIL" || !slices.Equal(kinds, []string{"m05-drain"}) {
			t.Errorf("%s: verdict %s by %q: %s, want FAIL by m05-drain", tc.name, v.Value, kinds, v.Reasons)
		}
	}
}

// Without the end of the node's events, or any of them, the run is void, but
// a drain that went wrong by what is left, or by R's epoch, fails it.
func TestM05JudgeNodeEventsCut(t *testing.T) {
	t.Parallel()
	change := func(file string, change func(string) string) func(string) {
		return func(dir string) {
			changeFile(t, filepath.Join(dir, file), func(b []byte) []byte { return []byte(change(string(b))) })
		}
	}
	cut := change("node-events.jsonl", func(s string) string { return s[:len(s)-9] })
	empty := change("node-events.jsonl", func(string) string { return "" })
	remove := func(file string) func(string) {
		return func(dir string) {
			if err := os.Remove(filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}
		}
	}
	gone := remove("node-events.jsonl")
	quarantine := change("blockquarantines.json", func(string) string {
		return `{"kind": "List", "items":[{"metadata":{"name":"q1"},"spec":{"block":"b0"}}]}`
	})
	all := func(old, new string) func(string) string {
		return func(s string) string { return strings.ReplaceAll(s, old, new) }
	}
	for _, tc := range []struct {
		name, verdict string
		edits         []func(dir string)
	}{
		{"cut", "INVALID", []func(string){cut}},
		{"missing", "INVALID", []func(string){gone}},
		{"empty", "INVALID", []func(string){empty}},
		{"without the last event, node.log cut", "INVALID", []func(string){change("node.log", func(string) string { return "cut" }),
			change("node-events.jsonl", func(s string) string { return s[:strings.LastIndex(s[:len(s)-1], "\n")+1] })}},
		{"node.log missing", "INVALID", []func(string){remove("node.log")}},
		{"cut, the block to Quarantined", "FAIL", []func(string){change("node-events.jsonl", all(`"to":"Cleaning"`, `"to":"Quarantined"`)), cut}},
		{"cut, R lost", "FAIL", []func(string){cut, change("relayepoch.json", all("PlannedEnd", "RelayLost"))}},
		{"missing, R not ended", "FAIL", []func(string){gone, change("relayepoch.json", all(`"PlannedEnd"`, `""`))}},
		{"missing, a BlockQuarantine", "FAIL", []func(string){gone, quarantine}},
		{"empty, a BlockQuarantine", "FAIL", []func(string){empty, quarantine}},
	} {
		p := passingRun()
		dir := p.write(t)
		for _, edit := range tc.edits {
			edit(dir)
		}
		want := []string{"m05-drain"}
		if tc.verdict == "INVALID" {
			want = []string{"gatefault-image", "m05-drain", "m05-files"}
		}
		if v, kinds := verdictOf(t, dir); string(v.Value) != tc.verdict || !slices.Equal(kinds, want) {
			t.Errorf("%s: verdict %s by %q: %s, want %s by %q", tc.name, v.Value, kinds, v.Reasons, tc.verdict, want)
		}
	}
}

// Without a packet of the bridge the run is void, but a drain that went
// wrong fails it.
func TestM05JudgeNoBridge(t *testing.T) {
	t.Parallel()
	none := pcapOf(t, nil)
	for _, tc := range []struct {
		name, reason, verdict string
		pcap                  []byte // nil for no file
	}{{"missing", "PlannedEnd", "INVALID", nil}, {"empty", "PlannedEnd", "INVALID", none}, {"missing, R lost", "RelayLost", "FAIL", nil}} {
		p := passingRun()
		dir := p.write(t)
		file := filepath.Join(dir, "bridge.pcap")
		if tc.pcap == nil {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		} else {
			changeFile(t, file, func([]byte) []byte { return tc.pcap })
			changeFile(t, file+".stderr", func([]byte) []byte { return captured(0) })
		}
		changeFile(t, filepath.Join(dir, "relayepoch.json"), func(b []byte) []byte {
			return bytes.ReplaceAll(b, []byte("PlannedEnd"), []byte(tc.reason))
		})
		v, kinds := verdictOf(t, dir)
		if string(v.Value) != tc.verdict || tc.verdict == "INVALID" && (!slices.Contains(kinds, "m05-c1-media") || !slices.Contains(kinds, "m05-c2-media")) {
			t.Errorf("bridge.pcap %s: verdict %s by %q: %s, want %s", tc.name, v.Value, kinds, v.Reasons, tc.verdict)
		}
	}
}

// A journal of R that is missing or cut voids the run for what it may have
// lost. What it still has, and the other files, may fail the run.
func TestM05JudgeJournalCut(t *testing.T) {
	t.Parallel()
	const missing = -1
	voids := []string{"gatefault-image", "m05-barrier", "m05-c1-dialog", "m05-c2-answer", "m05-c3-refused", "m05-c4", "m05-drain", "m05-journal", "m05-n1"}
	notForwarded := func(p *passing) { p.backend = p.backend[1:] } // c2's answer
	toR2 := func(p *passing) {
		p.bridge = append(p.bridge, ngDatagram(20, "R2", "1_9", "offer", "m05c1-a"))
		slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	}
	onBridge := func(u capture.UDP) func(*passing) {
		return func(p *passing) {
			p.bridge = append(p.bridge, u)
			slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		}
	}
	toKamailio := netip.AddrPortFrom(testTopology.Kamailio.IP, 40000)
	refused := func(id string) func(*passing) {
		return func(p *passing) {
			i := slices.IndexFunc(p.records, func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == id })
			p.records[i].Result = "error"
		}
	}
	n1 := func(p *passing) {
		p.backend = append(p.backend, fmt.Sprintf("%032x-9 %s", 2, dict("call-id", "m05n1-a", "command", "offer")))
	}
	for _, tc := range []struct {
		name   string
		keep   int // records before the cut
		change func(*passing)
		value  runjson.VerdictValue
		kinds  []string
	}{
		{"missing", missing, nil, "INVALID", voids},
		{"cut in its seal", 25, nil, "INVALID", voids},
		{"cut before c2's answer", 16, nil, "INVALID", voids},
		{"cut before the late reply to c2's answer", 17, func(p *passing) {
			p.records = slices.Insert(p.records, 16, journal.Record{Kind: journal.Unknown, ID: "r5", CallID: "m05c2-a"})
		}, "INVALID", voids},
		{"n1 at RTPengine", missing, n1, "FAIL", []string{"m05-n1"}},
		{"n1 taken by R's gate", missing, onBridge(ngDatagram(43, "R", "9_1", "offer", "m05n1-a")), "FAIL", []string{"m05-n1"}},
		{"c2's answer refused by R's gate", missing, onBridge(datagram(46, testGates["R"], toKamailio, "2_2 "+dict("error-reason", "x", "result", "error"))),
			"FAIL", []string{"m05-c2-answer"}},
		{"one copy of c2's answer refused, one accepted", missing, func(p *passing) {
			onBridge(datagram(46, testGates["R"], toKamailio, "2_2 "+dict("error-reason", "x", "result", "error")))(p)
			onBridge(datagram(46, testGates["R"], toKamailio, "2_2 "+dict("result", "ok")))(p)
		}, "INVALID", voids},
		{"no reply to c2's answer in time", missing, onBridge(datagram(46, testGates["R"], toKamailio, "2_2 "+dict("error-reason", "no NG reply within 500ms, outcome unknown", "result", "error"))),
			"INVALID", voids},
		{"n1 in the journal", 26, violations["m05-n1"], "FAIL", []string{"m05-n1"}},
		{"c1 to R2", 16, toR2, "FAIL", []string{"m05-c1-dialog"}},
		{"c1 to R2, no journal", missing, toR2, "FAIL", []string{"m05-c1-dialog"}},
		{"c2's answer not forwarded", missing, notForwarded, "FAIL", []string{"m05-c2-answer"}},
		{"c2 refused by R", missing, func(p *passing) { notOnR(p, "c2", true) }, "INVALID", slices.Insert(append(slices.Clone(voids), "m05-placement"), 4, "m05-c2-media")},
		{"c2's answer refused", 25, refused("r5"), "FAIL", []string{"m05-c2-answer", "m05-journal"}},
		{"cleaned while serving", missing, violations["m05-drain"], "FAIL", []string{"m05-drain"}},
		{"terminated", 26, func(p *passing) {
			p.records = append(p.records, journal.Record{Kind: journal.Terminated, ID: "e1", Result: "Lost"})
		}, "FAIL", []string{"m05-drain"}},
	} {
		p := passingRun()
		if tc.change != nil {
			tc.change(&p)
		}
		dir := p.write(t)
		file := filepath.Join(dir, "ng.journal")
		if tc.keep == missing {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		} else {
			cutJournal(t, file, tc.keep)
		}
		if v, kinds := verdictOf(t, dir); v.Value != tc.value || !slices.Equal(kinds, tc.kinds) || strings.Contains(fmt.Sprint(v.Reasons), "did not accept c") {
			t.Errorf("%s: verdict %s by %q: %s, want %s by %q, and not that R did not accept a call", tc.name, v.Value, kinds, v.Reasons, tc.value, tc.kinds)
		}
	}
	// A cut between two records leaves whole records only.
	for _, n := range []int{0, 16, 25} {
		dir := passingRun().write(t)
		cutJournalAt(t, filepath.Join(dir, "ng.journal"), n, true)
		if v, kinds := verdictOf(t, dir); v.Value != "INVALID" || !slices.Equal(kinds, voids) {
			t.Errorf("cut after record %d: verdict %s by %q: %s, want INVALID by %q", n, v.Value, kinds, v.Reasons, voids)
		}
	}
	// The lost seal may have come before RTPengine shut down.
	p := passingRun()
	p.steps, p.draining = 7, true
	dir := p.write(t)
	changeFile(t, filepath.Join(dir, "relay-R.log"), func(b []byte) []byte {
		return fmt.Appendf(b, "[%d.000000] INFO: [core] Version 13 shutting down\n", sec(112).Unix())
	})
	cutJournal(t, filepath.Join(dir, "ng.journal"), 25)
	if v, kinds := verdictOf(t, dir); v.Value != "INVALID" {
		t.Errorf("RTPengine shut down, no seal known: verdict %s by %q: %s, want INVALID", v.Value, kinds, v.Reasons)
	}
}

// cutJournal cuts the journal in file inside the record after the first n.
func cutJournal(t *testing.T, file string, n int) {
	t.Helper()
	cutJournalAt(t, file, n, false)
}

// cutJournalAt cuts the journal in file inside the record after the first
// n, or before it, at its edge.
func cutJournalAt(t *testing.T, file string, n int, edge bool) {
	t.Helper()
	changeFile(t, file, func(b []byte) []byte {
		for size := len(bytes.TrimRight(b, "\x00")) - 1; size > 0; size-- {
			if err := os.WriteFile(file, b[:size], 0o600); err != nil {
				t.Fatal(err)
			}
			if rs, err := journal.Records(file); (err == nil) == edge && len(rs) == n {
				return b[:size]
			}
		}
		t.Fatalf("no cut leaves %d records", n)
		return nil
	})
}

// A kamailio.log that is not whole may lack a time-out. That voids a run
// and hides no violation.
func TestM05JudgeKamailioLogCut(t *testing.T) {
	t.Parallel()
	ready := passingRun().kamailio
	for _, tc := range []struct{ log, remove, reason string }{
		{"", "", "kamailio.log is not whole: the log is empty"},
		{ready + "ERROR: rtpengine", "", "without a newline"},
		{ready + `failed to read log file "/var/log/pods/0.log": EOF` + "\n", "", "kubelet did not read all"},
		{ready, "kamailio.log.whole", "kamailio.log.whole: no such file"},
		{"NOTICE: <core> [main.c:845]: main_loop(): ready\n", "", "no G2-READY line"},
	} {
		for _, change := range []func(*passing){nil, violations["m05-n1"]} {
			p := passingRun()
			want, kinds := runjson.VerdictValue("INVALID"), []string{"gatefault-image", "m05-files", "m05-stall"}
			if change != nil {
				change(&p)
				want, kinds = "FAIL", []string{"m05-n1"}
			}
			p.kamailio = tc.log
			dir := p.write(t)
			if tc.remove != "" {
				if err := os.Remove(filepath.Join(dir, tc.remove)); err != nil {
					t.Fatal(err)
				}
			}
			v, got := verdictOf(t, dir)
			if v.Value != want || !slices.Equal(got, kinds) || change == nil && !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
				t.Errorf("%q: verdict %s by %q: %s, want %s by %q", tc.reason, v.Value, got, v.Reasons, want, kinds)
			}
		}
	}
	// The time-outs that such a log does have are named.
	p := passingRun()
	line := `ERROR: rtpengine: send_rtpp_command(): timeout waiting reply for command "offer" from RTPEngine <udp:10.77.0.11:16450>` + "\n"
	p.kamailio = ready + line + "ERR"
	if v, _ := verdictOf(t, p.write(t)); !strings.Contains(fmt.Sprint(v.Reasons), "Kamailio gave up on the offer of m05c3-b") {
		t.Errorf("a time-out in a cut log: %s, want c3's offer named", v.Reasons)
	}
	// With more time-outs than unanswered requests, any may have been the first.
	for _, end := range []string{"", "ERR"} {
		p := passingRun()
		p.kamailio = ready + line + line + end
		p.bridge = append(p.bridge, ngDatagram(20, "R2", "1_9", "offer", "m05c1-a"))
		slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		if v, kinds := verdictOf(t, p.write(t)); v.Value != "INVALID" || !slices.Contains(kinds, "m05-c1-dialog") {
			t.Errorf("two time-outs, log ends in %q, c1 on R2 before c3's offer: verdict %s by %q: %s, want INVALID by m05-c1-dialog too", end, v.Value, kinds, v.Reasons)
		}
	}
}

// Without Kamailio's log, a request that went to R2 after R left c3's
// offer unanswered may have done so as Kamailio gave up on R, and any may
// when the capture of R's bridge is not whole.
func TestM05JudgeNoKamailioLog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at    int
		cut   bool
		ahead time.Duration
	}{{35, false, 0}, {20, true, 0}, {31, false, -15 * time.Millisecond}} {
		p := passingRun()
		p.ahead = tc.ahead
		p.bridge = append(p.bridge, ngDatagram(tc.at, "R2", "1_9", "offer", "m05c1-a"))
		slices.SortStableFunc(p.bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		dir := p.write(t)
		if err := os.Remove(filepath.Join(dir, "kamailio.log")); err != nil {
			t.Fatal(err)
		}
		if tc.cut {
			changeFile(t, filepath.Join(dir, "bridge.pcap"), func(b []byte) []byte { return b[:len(b)-1] })
		}
		if v, kinds := verdictOf(t, dir); v.Value != "INVALID" || !slices.Contains(kinds, "m05-c1-dialog") {
			t.Errorf("c1 to R2 at %d s, capture cut %t: verdict %s by %q: %s, want INVALID by m05-c1-dialog too", tc.at, tc.cut, v.Value, kinds, v.Reasons)
		}
	}
}

func TestM05JudgeCutJournal(t *testing.T) {
	t.Parallel()
	readers := []string{"gatefault-image", "m05-barrier", "m05-c1-dialog", "m05-c2-answer", "m05-c3-refused", "m05-c4", "m05-drain", "m05-journal", "m05-n1"}
	for _, tc := range []struct {
		name string
		size int64 // of the journal, or -1 for none
	}{
		{"all records", 1 << 16},
		{"part of the first record", 100},
		{"empty", 0},
		{"missing", -1},
	} {
		for _, violated := range []bool{false, true} {
			p, verdict, want := passingRun(), "INVALID", readers
			if violated {
				// R's block cleaned before the drain complete.
				p.cleaning, verdict, want = 111, "FAIL", []string{"m05-drain"}
			}
			dir := p.write(t)
			file := filepath.Join(dir, "ng.journal")
			err := os.Truncate(file, max(tc.size, 0))
			if tc.size < 0 {
				err = os.Remove(file)
			}
			if err != nil {
				t.Fatal(err)
			}
			v, kinds := verdictOf(t, dir)
			reasons := fmt.Sprint(v.Reasons)
			if string(v.Value) != verdict || !slices.Equal(kinds, want) || !strings.Contains(reasons, "ng.journal") || strings.Contains(reasons, "not after the drain complete") != violated {
				t.Errorf("journal %s, violated %t: %s by %q: %s; want %s by %q", tc.name, violated, v.Value, kinds, reasons, verdict, want)
			}
		}
	}
}

// A hold.log without its hit does not say that c3 was taken after the
// cutoff, and RTPengine shuts down after the drain in a good run, though
// R's log lost the line that says when it ended.
func TestM05JudgeTornLine(t *testing.T) {
	t.Parallel()
	p := passingRun()
	p.open, p.hold = true, fmt.Sprintf("%d released gate/request-read\n", sec(41).UnixNano())
	c3Taken(&p)
	p.backend = append([]string{fmt.Sprintf("%032x-3 %s", 2, dict("call-id", "m05c3-b", "command", "offer"))}, p.backend...)
	if v, kinds := verdictOf(t, p.write(t)); v.Value != "INVALID" || !slices.Contains(kinds, "m05-c3-refused") {
		t.Errorf("no hit in hold.log: verdict %s by %q: %s, want INVALID by m05-c3-refused too", v.Value, kinds, v.Reasons)
	}
	// RTPengine shuts down after the drained line, which is torn, and before the cleaning.
	for _, tc := range []struct{ draining, unsealed, fail bool }{{false, false, false}, {false, true, false}, {true, false, false}, {true, true, true}} {
		p := passingRun()
		p.draining, p.unsealed = tc.draining, tc.unsealed
		dir := p.write(t)
		changeFile(t, filepath.Join(dir, "relay-R.log"), func(b []byte) []byte {
			b = bytes.Replace(b, []byte("level=INFO msg=drained"), []byte("level=IN["), 1)
			return fmt.Appendf(b, "[%d.000000] INFO: [core] Version 13 shutting down\n", sec(112).Unix())
		})
		v, kinds := verdictOf(t, dir)
		if ended := !tc.draining && !tc.unsealed; ended && v.Value != "INVALID" || !ended && (v.Value != "FAIL" || slices.Contains(kinds, "m05-c5-dropped") != tc.fail) {
			t.Errorf("drained line torn, %+v: verdict %s by %q: %s", tc, v.Value, kinds, v.Reasons)
		}
	}
}
