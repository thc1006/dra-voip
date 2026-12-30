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
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var ngKam, ngRelay1, ngRelay2 = netip.MustParseAddrPort("10.77.10.5:34567"),
	netip.MustParseAddrPort("10.77.10.11:25001"), netip.MustParseAddrPort("10.77.10.12:25001")

func ng(src, dst netip.AddrPort, cookie, body string) capture.UDP {
	return capture.UDP{Src: src, Dst: dst, Payload: []byte(cookie + " " + body), IfIndex: -1, CaptureInterface: -1}
}

func ngCmd(cmd string) string { return fmt.Sprintf("d7:call-id2:c17:command%d:%se", len(cmd), cmd) }

const ngOK = "d6:result2:oke"

// deleteReply is an ok delete reply whose stats string pads it to n bytes.
func deleteReply(cookie string, n int) string {
	head := cookie + " d6:result2:ok5:stats"
	pad := n - len(head) - len("e") - len("1234:") // a four-digit length
	return head + fmt.Sprintf("%d:", pad) + strings.Repeat("x", pad) + "e"
}

// ngFlow is Kamailio's NG traffic for one call through relay-1.
func ngFlow() []capture.UDP {
	return []capture.UDP{
		ng(ngKam, ngRelay1, "p1", ngCmd("ping")), ng(ngRelay1, ngKam, "p1", "d6:result4:ponge"),
		ng(ngKam, ngRelay2, "p2", ngCmd("ping")), ng(ngRelay2, ngKam, "p2", "d6:result4:ponge"),
		ng(ngKam, ngRelay1, "o1", ngCmd("offer")), ng(ngRelay1, ngKam, "o1", ngOK),
		ng(ngKam, ngRelay1, "a1", ngCmd("answer")), ng(ngRelay1, ngKam, "a1", ngOK),
		ng(ngKam, ngRelay1, "d1", ngCmd("delete")), ng(ngRelay1, ngKam, "d1", ngOK),
	}
}

const kamLog = " 0(1) ERROR: rtpengine [rtpengine.c:3264]: select_rtpp_set(): script error-invalid id_set to be selected\n" +
	" 6(13) NOTICE: <script>: G0-READY\n"

// withInvite puts the caller's INVITE of call c1 before udps.
func withInvite(udps []capture.UDP) []capture.UDP {
	s := sipSteps()[stepInvite]
	return append([]capture.UDP{{Src: s.src, Dst: s.dst, Payload: s.msg}}, udps...)
}

func checkNG(udps []capture.UDP, log string) map[string]error {
	return failed(CheckNG(withInvite(udps), topology.G0a(), m01, []byte(log)))
}

func TestCheckNGGood(t *testing.T) {
	checks := CheckNG(withInvite(ngFlow()), topology.G0a(), m01, []byte(kamLog))
	if len(checks) != 5 {
		t.Errorf("%d checks, want 5", len(checks))
	}
	if f := failed(checks); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckNGRetransmit(t *testing.T) {
	udps := slices.Insert(ngFlow(), 5, ng(ngKam, ngRelay1, "o1", ngCmd("offer")))
	if f := checkNG(udps, kamLog); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckNGTwoOffers(t *testing.T) {
	udps := append(ngFlow(), ng(ngKam, ngRelay1, "o2", ngCmd("offer")), ng(ngRelay1, ngKam, "o2", ngOK))
	wantFailed(t, checkNG(udps, kamLog), "ng offer", "2")
}

func TestCheckNGDeleteFailed(t *testing.T) {
	udps := ngFlow()
	udps[len(udps)-1] = ng(ngRelay1, ngKam, "d1", "d6:result5:errore")
	wantFailed(t, checkNG(udps, kamLog), "ng delete", "d1")
	wantFailed(t, checkNG(ngFlow()[:len(udps)-1], kamLog), "ng delete", "d1")
}

func TestCheckNGNoAnswer(t *testing.T) {
	udps := slices.Delete(ngFlow(), 6, 8)
	wantFailed(t, checkNG(udps, kamLog), "ng answer")
}

func TestCheckNGAnswerAfterDelete(t *testing.T) {
	udps := append(ngFlow(), ng(ngKam, ngRelay1, "a2", ngCmd("answer")), ng(ngRelay1, ngKam, "a2", ngOK))
	wantFailed(t, checkNG(udps, kamLog), "ng answer", "after the delete: a2")
	// The answer sent before the delete, retransmitted after it.
	if f := checkNG(append(ngFlow(), ng(ngKam, ngRelay1, "a1", ngCmd("answer"))), kamLog); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckNGOtherRelay(t *testing.T) {
	udps := append(ngFlow(), ng(ngKam, ngRelay2, "o3", ngCmd("offer")))
	wantFailed(t, checkNG(udps, kamLog), "ng other relays", "10.77.10.12", "offer")
}

func TestCheckNGNoInvite(t *testing.T) {
	wantOnly(t, failed(CheckNG(ngFlow(), topology.G0a(), m01, []byte(kamLog))), "ng offer", "ng answer", "ng delete", "ng other relays")
}

func TestCheckNGParsed(t *testing.T) {
	// A delete with the bytes of an offer command in another value, and a
	// reply with nested values like RTPengine's.
	udps := ngFlow()
	udps[8] = ng(ngKam, ngRelay1, "d1", "d7:call-id2:c17:command6:delete4:note16:7:command5:offere")
	udps[9] = ng(ngRelay1, ngKam, "d1", "d6:result2:ok6:totalsd3:RTPd7:packetsi12eee4:listl1:ai-3eee")
	if f := checkNG(udps, kamLog); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
	// An error reply with the bytes of ok in another value.
	udps = ngFlow()
	udps[9] = ng(ngRelay1, ngKam, "d1", "d6:result5:error7:warning12:6:result2:oke")
	wantFailed(t, checkNG(udps, kamLog), "ng delete", "d1")
	// Requests that do not parse: no dictionary, a cut string, bytes after
	// the dictionary, nesting past the bound, a repeated key at the top and
	// in a nested dictionary, a bad nested integer, a seven-digit length.
	for _, body := range []string{"l4:pinge", "d7:call-id9:c1e", ngCmd("offer") + "x", "d1:a" + strings.Repeat("l", 40) + strings.Repeat("e", 41),
		"d7:command5:offer7:command6:deletee", "d1:ald1:bixeeee",
		"d1:ad1:bi1e1:bi2eee", "d7:call-id1234567:c1e"} {
		f := checkNG(append(ngFlow(), ng(ngKam, ngRelay1, "o2", body)), kamLog)
		wantOnly(t, f, "ng offer", "ng answer", "ng delete", "ng other relays")
		for _, name := range []string{"ng offer", "ng answer", "ng delete", "ng other relays"} {
			if err := f[name]; err != nil && !strings.Contains(err.Error(), "did not parse: 1") {
				t.Errorf("%q: %s: %v, want the count of datagrams that did not parse", body, name, err)
			}
		}
	}
}

func TestCheckNGUnparsedElsewhere(t *testing.T) {
	// Datagrams that do not parse between the injector and a relay's NG
	// port carry no command or reply of Kamailio's.
	injector := netip.MustParseAddrPort("10.77.10.30:9999")
	udps := append(ngFlow(), ng(injector, ngRelay2, "x", "not bencode"), ng(ngRelay1, injector, "x", "not bencode"))
	if f := checkNG(udps, kamLog); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
	// One from a relay to another port of Kamailio's counts.
	udps = append(ngFlow(), ng(ngRelay1, netip.MustParseAddrPort("10.77.10.5:40000"), "x", "not bencode"))
	wantOnly(t, checkNG(udps, kamLog), "ng offer", "ng answer", "ng delete", "ng other relays")
}

func TestCheckNGReplyOf(t *testing.T) {
	// The ok reply comes from another relay, goes to another port than the
	// delete came from, or comes before the delete.
	udps := ngFlow()
	udps[9] = ng(ngRelay2, ngKam, "d1", ngOK)
	wantFailed(t, checkNG(udps, kamLog), "ng delete", "d1")
	udps = ngFlow()
	udps[9] = ng(ngRelay1, netip.MustParseAddrPort("10.77.10.5:40000"), "d1", ngOK)
	wantFailed(t, checkNG(udps, kamLog), "ng delete", "d1")
	udps = ngFlow()
	udps[8], udps[9] = udps[9], udps[8]
	wantFailed(t, checkNG(udps, kamLog), "ng delete", "d1")
	// A retransmitted delete answered once.
	if f := checkNG(slices.Insert(ngFlow(), 9, ngFlow()[8]), kamLog); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckNGNotFromKamailio(t *testing.T) {
	// An offer with this call's call-id from a UA, not Kamailio.
	ua := netip.MustParseAddrPort("10.77.10.21:5000")
	udps := append(ngFlow(), ng(ua, ngRelay1, "o7", ngCmd("offer")), ng(ua, ngRelay2, "o8", ngCmd("offer")))
	if f := checkNG(udps, kamLog); len(f) > 0 {
		t.Errorf("commands not from Kamailio counted: %v", f)
	}
}

func TestCheckNGOtherCall(t *testing.T) {
	offer := ng(ngKam, ngRelay1, "o9", "d7:call-id2:c27:command5:offere")
	other := []capture.UDP{offer, ng(ngRelay1, ngKam, "o9", ngOK)}
	offer.Dst = ngRelay2
	other = append(other, offer, ng(ngRelay2, ngKam, "o9", ngOK))
	if f := checkNG(append(ngFlow(), other...), kamLog); len(f) > 0 {
		t.Errorf("another call's offers counted: %v", f)
	}
}

func TestCheckNGKamailioLog(t *testing.T) {
	wantFailed(t, checkNG(ngFlow(), kamLog+" 7(14) ERROR: <script>: G0-FAIL answer ci=c1\n"), "kamailio log", "G0-FAIL answer")
	// A line of no call counts for every call.
	for _, ci := range []string{"", "<null>"} {
		wantFailed(t, checkNG(ngFlow(), kamLog+" 7(14) ERROR: <script>: G0-FAIL sanity BYE ci="+ci+"\n"), "kamailio log", "G0-FAIL sanity")
	}
	// c11 starts with c1, c with c1's first letter.
	for _, ci := range []string{"c11", "c"} {
		if f := checkNG(ngFlow(), kamLog+" 7(14) ERROR: <script>: G0-FAIL delete ci="+ci+"\n"); len(f) > 0 {
			t.Errorf("G0-FAIL of call %s failed call c1: %v", ci, f)
		}
	}
	// Without the INVITE, the call's Call-ID is unknown.
	f := failed(CheckNG(ngFlow(), topology.G0a(), m01, []byte(kamLog+" 7(14) ERROR: <script>: G0-FAIL delete ci=c11\n")))
	if err := f["kamailio log"]; err == nil || !strings.Contains(err.Error(), "G0-FAIL delete") {
		t.Errorf("kamailio log of a call without its INVITE: %v, want another call's G0-FAIL", err)
	}
	wantFailed(t, checkNG(ngFlow(), ""), "kamailio log", "empty")
	// Cut before Kamailio was ready, or the ready line of something else.
	for _, log := range []string{" 0(1) INFO: <core> [core/sctp_core.c:53]: sctp_core_init(): SCTP API not enabled\n",
		" 6(13) NOTICE: <script>: G0-READY to go\n"} {
		wantFailed(t, checkNG(ngFlow(), log), "kamailio log", "no G0-READY")
	}
}

// fragments splits an IPv4 UDP datagram into IPv4 fragments of at most mtu
// bytes, as the relay's kernel does.
func fragments(t *testing.T, src, dst netip.AddrPort, payload []byte, mtu int) [][]byte {
	t.Helper()
	ip := &layers.IPv4{Version: 4, IHL: 5, TTL: 64, Id: 0x4242, Protocol: layers.IPProtocolUDP, SrcIP: src.Addr().AsSlice(), DstIP: dst.Addr().AsSlice()}
	u := &layers.UDP{SrcPort: layers.UDPPort(src.Port()), DstPort: layers.UDPPort(dst.Port())}
	if err := u.SetNetworkLayerForChecksum(ip); err != nil {
		t.Fatal(err)
	}
	buf := gopacket.NewSerializeBuffer()
	if err := gopacket.SerializeLayers(buf, gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}, ip, u, gopacket.Payload(payload)); err != nil {
		t.Fatal(err)
	}
	whole := buf.Bytes()
	data, step := whole[20:], (mtu-20)&^7
	var out [][]byte
	for off := 0; off < len(data); off += step {
		end := min(off+step, len(data))
		f := append(slices.Clone(whole[:20]), data[off:end]...)
		binary.BigEndian.PutUint16(f[2:], uint16(len(f)))
		fo := uint16(off / 8)
		if end < len(data) {
			fo |= 0x2000 // more fragments
		}
		binary.BigEndian.PutUint16(f[6:], fo)
		out = append(out, f)
	}
	return out
}

func TestCheckNGFragmentedReply(t *testing.T) {
	reply := deleteReply("d1", 7385)
	frags := fragments(t, ngRelay1, ngKam, []byte(reply), 1500)
	if len(reply) != 7385 || len(frags) != 5 {
		t.Fatalf("%d-byte reply in %d fragments, want 7385 in 5", len(reply), len(frags))
	}
	for _, tc := range []struct {
		name    string
		skip    int
		dropped int
		wantOK  bool
	}{{"all fragments", -1, 0, true}, {"third missing", 2, 4, false}} {
		p := newPcapFile(t)
		for _, u := range ngFlow()[:len(ngFlow())-1] {
			p.udp(u.Src, u.Dst, u.Payload)
		}
		for i, f := range frags {
			if i != tc.skip {
				p.ipFrame(f)
			}
		}
		udps, st, err := capture.ReadUDP(p.path)
		if err != nil {
			t.Fatal(err)
		}
		f := checkNG(udps, kamLog)
		if (len(f) == 0) != tc.wantOK || st.FragmentsDropped != tc.dropped {
			t.Errorf("%s: failed %v, FragmentsDropped %d", tc.name, f, st.FragmentsDropped)
		}
		if !tc.wantOK && f["ng delete"] == nil {
			t.Errorf("%s: ng delete passed", tc.name)
		}
	}
}

func TestChosenRelay(t *testing.T) {
	r, _, err := ChosenRelay(withInvite(ngFlow()), topology.G0a(), m01)
	if err != nil || r.Name != "relay-1" {
		t.Errorf("ChosenRelay() = %s, %v; want relay-1", r.Name, err)
	}
	// Only relay-2 got the offer, though ua-a's set is relay-1's; its keys
	// are the gate's.
	offer := "d7:call-id2:c17:command5:offer8:from-tag2:f113:dra-claim-uid2:u115:dra-relay-epoch2:e1e"
	udps := withInvite([]capture.UDP{ng(ngKam, ngRelay2, "o1", offer), ng(ngRelay2, ngKam, "o1", ngOK)})
	r, keys, err := ChosenRelay(udps, topology.G0a(), m01)
	if err != nil || r.Name != "relay-2" || keys["from-tag"] != "f1" || keys["dra-claim-uid"] != "u1" || keys["dra-relay-epoch"] != "e1" {
		t.Errorf("ChosenRelay() of an offer to relay-2 = %s, %v, %v; want relay-2 and its keys", r.Name, keys, err)
	}
	// relay-1 refused the offer, though it answered another request, and
	// Kamailio sent the offer to relay-2.
	refused := "d6:result5:error12:error-reason7:refusede"
	udps = withInvite([]capture.UDP{ng(ngKam, ngRelay1, "o1", ngCmd("offer")), ng(ngRelay1, ngKam, "o1", refused), ng(ngRelay1, ngKam, "x1", ngOK),
		ng(ngKam, ngRelay2, "o2", ngCmd("offer")), ng(ngRelay2, ngKam, "o2", ngOK)})
	if r, _, err := ChosenRelay(udps, topology.G0a(), m01); err != nil || r.Name != "relay-2" {
		t.Errorf("ChosenRelay() after relay-1 refused = %s, %v; want relay-2", r.Name, err)
	}
	for name, udps := range map[string][]capture.UDP{
		"no invite":       ngFlow(),
		"no offer":        withInvite(ngFlow()[:4]),
		"offer refused":   withInvite([]capture.UDP{ng(ngKam, ngRelay1, "o1", ngCmd("offer")), ng(ngRelay1, ngKam, "o1", refused)}),
		"reply elsewhere": withInvite([]capture.UDP{ng(ngKam, ngRelay1, "o1", ngCmd("offer")), ng(ngRelay2, ngKam, "o1", ngOK)}),
	} {
		if _, _, err := ChosenRelay(udps, topology.G0a(), m01); err == nil {
			t.Errorf("%s: ChosenRelay() passed", name)
		}
	}
}

// OfferedRelay is relay-1, which did not answer, though relay-2 took the
// call.
func TestOfferedRelay(t *testing.T) {
	udps := withInvite([]capture.UDP{ng(ngKam, ngRelay1, "o1", ngCmd("offer")), ng(ngKam, ngRelay2, "o2", ngCmd("offer")), ng(ngRelay2, ngKam, "o2", ngOK)})
	if r, keys, err := OfferedRelay(udps, topology.G0a(), m01); err != nil || r.Name != "relay-1" || keys["call-id"] == "" {
		t.Errorf("OfferedRelay() = %s, %v, %v; want relay-1 and the offer's keys", r.Name, keys, err)
	}
	if r, _, err := ChosenRelay(udps, topology.G0a(), m01); err != nil || r.Name != "relay-2" {
		t.Errorf("ChosenRelay() = %s, %v; want relay-2", r.Name, err)
	}
	if _, _, err := OfferedRelay(withInvite(ngFlow()[:4]), topology.G0a(), m01); err == nil {
		t.Error("OfferedRelay() without an offer passed")
	}
}

func TestCheckKamailioLogG2(t *testing.T) {
	g2Log := " 6(13) NOTICE: <script>: G2-READY\n 7(14) NOTICE: <script>: G2-DROP set=5 ci=c1\n"
	for _, tc := range []struct {
		name, log string
		g2        bool
		want      string // in the error; "" for none
	}{
		{name: "g2.cfg", log: g2Log, g2: true},
		{name: "a warning of the call", log: g2Log + " 7(14) WARNING: <script>: G2-EVIDENCE-SOURCE item=cb ci=c1\n", g2: true, want: "G2-EVIDENCE-SOURCE item=cb ci=c1"},
		{name: "an alert of no call", log: g2Log + " 7(14) ALERT: <script>: G2-DELETE-BACKLOG n=3\n", g2: true, want: "G2-DELETE-BACKLOG"},
		{name: "a delete not recorded", log: g2Log + " 7(14) ALERT: <script>: G2 pending delete not recorded set=5 ci=c1\n", g2: true,
			want: "G2 pending delete not recorded set=5 ci=c1"},
		{name: "another script's alert", log: g2Log + " 7(14) ALERT: <script>: G2X n=1\n", g2: true},
		{name: "an error of another call", log: g2Log + " 7(14) ERROR: <script>: G2-RESTORE-FAILED rc=-1 set=5 ci=c2\n", g2: true},
		{name: "an error of the call", log: g2Log + " 7(14) ERROR: <script>: G2-RESTORE-FAILED rc=-1 set=5 ci=c1\n", g2: true, want: "G2-RESTORE-FAILED rc=-1"},
		{name: "a short line", log: g2Log + "\n", g2: true},
		{name: "no G2-READY", log: " 7(14) NOTICE: <script>: G2-DROP ci=c1\n", g2: true, want: "no G2-READY"},
		{name: "g0.cfg's ready line", log: kamLog, g2: true, want: "no G2-READY"},
		{name: "g2.cfg's log for g0.cfg", log: g2Log, want: "no G0-READY"},
	} {
		err := checkKamailioLog([]byte(tc.log), "c1", tc.g2)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: checkKamailioLog() = %v, want %q", tc.name, err, tc.want)
		}
	}
}
