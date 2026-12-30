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

package relay

import (
	"bufio"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
)

// deleteReply is RTPengine's reply to a delete of a call with a media for
// each of ssrcs, its received SSRCs, in bencode, with only some of the
// reply's other keys.
func deleteReply(ssrcs ...string) string {
	medias := ""
	for _, s := range ssrcs {
		medias += "d13:ingress SSRCsl" + s + "ee"
	}
	return "d4:tagsd1:ad6:mediasl" + medias + "eee6:totalsd3:RTPd7:packetsi9eee6:result2:oke"
}

// SSRC entries from the delete replies of a running RTPengine mr26.0.1.33,
// less the lowest and highest MOS: with RTCP reports, without any, and, less
// the MOS progression too, with reports of a cumulative loss of -1. ssrcCut,
// whose mean of 1.5 ms it cut to 1, has only the keys the gate reads.
const (
	ssrcReported = "d4:SSRCi1011e5:bytesi10320e7:packetsi60e18:last RTP timestampi9600e12:last RTP seqi60e" +
		"15:cumulative lossi7e11:average MOSd3:MOSi43e15:round-trip timei2694e" +
		"19:round-trip time legi1358e6:jitteri2e11:packet lossi0e7:samplesi4ee" +
		"15:MOS progressiond8:intervali0e7:entriesl" +
		"d3:MOSi0e15:round-trip timei0e19:round-trip time legi1118e6:jitteri2e11:packet lossi0e11:reported ati1798181411ee" +
		"d3:MOSi43e15:round-trip timei2593e19:round-trip time legi1364e6:jitteri3e11:packet lossi0e11:reported ati1798181413ee" +
		"d3:MOSi43e15:round-trip timei2742e19:round-trip time legi1352e6:jitteri2e11:packet lossi0e11:reported ati1798181414ee" +
		"d3:MOSi43e15:round-trip timei2728e19:round-trip time legi1350e6:jitteri3e11:packet lossi0e11:reported ati1798181415ee" +
		"d3:MOSi43e15:round-trip timei2714e19:round-trip time legi1369e6:jitteri2e11:packet lossi0e11:reported ati1798181416eeeee"
	ssrcSilent     = "d4:SSRCi1000e5:bytesi8600e7:packetsi50e18:last RTP timestampi8000e12:last RTP seqi50ee"
	ssrcDuplicates = "d4:SSRCi1010e5:bytesi17200e7:packetsi100e18:last RTP timestampi16000e12:last RTP seqi100e" +
		"15:cumulative lossi16777215e11:average MOSd3:MOSi43e15:round-trip timei2631e" +
		"19:round-trip time legi1335e6:jitteri5e11:packet lossi0e7:samplesi4eee"
	ssrcCut = "d4:SSRCi4001e7:packetsi50e15:cumulative lossi0e11:average MOSd6:jitteri1e7:samplesi6ee15:MOS progressiond7:entriesl" +
		"d3:MOSi0e6:jitteri2eed3:MOSi43e6:jitteri1eed3:MOSi43e6:jitteri2eed3:MOSi43e6:jitteri1ee" +
		"d3:MOSi43e6:jitteri2eed3:MOSi43e6:jitteri1eed3:MOSi43e6:jitteri2eeeee"
)

func TestRTPStatsAdd(t *testing.T) {
	// From a running mr26.0.1.33: 70 packets one way and 60 the other. The
	// side that sent the 70 sent RTCP XR VoIP metrics.
	xr, err := os.ReadFile("testdata/delete-xr.bencode")
	if err != nil {
		t.Fatal(err)
	}
	var s rtpStats
	for _, tc := range []struct {
		name, reply string
		want        rtpStats // the sums so far
	}{
		{"two streams, one with reports", deleteReply(ssrcReported + ssrcSilent), rtpStats{110, 7, 10, 4}},
		{"negative loss", deleteReply(ssrcDuplicates), rtpStats{210, 7, 30, 8}},
		{"no stream", deleteReply(""), rtpStats{210, 7, 30, 8}},
		{"no figures", "d6:result2:oke", rtpStats{210, 7, 30, 8}},
		{"form before mr13.4.1.1, from its source", "d4:SSRCd4:1011" + ssrcReported + "e4:tagsd1:ad6:mediasld7:streamsld" +
			"13:ingress SSRCsl" + ssrcSilent + "eeeeeeee", rtpStats{210, 7, 30, 8}},
		{"other types", deleteReply("7:packetsd7:packets1:911:average MOSi1ee"), rtpStats{210, 7, 30, 8}},
		{"other types of tags", "d4:tagsd1:al1:xe1:bd6:medias1:xe1:cd6:mediasl1:xd13:ingress SSRCsi1eeeeee", rtpStats{210, 7, 30, 8}},
		{"negative packets", deleteReply("d7:packetsi-5ee"), rtpStats{210, 7, 30, 8}},
		{"few of many reports listed", deleteReply("d11:average MOSd6:jitteri2e7:samplesi100ee15:MOS progressiond7:entriesl" +
			"d3:MOSi43e6:jitteri2eed3:MOSi43e6:jitteri3eeeeee"), rtpStats{210, 7, 280, 108}},
		{"only high ones listed", deleteReply("d11:average MOSd6:jitteri2e7:samplesi10ee15:MOS progressiond7:entriesl" +
			"d3:MOSi43e6:jitteri9eeeeee"), rtpStats{210, 7, 309, 118}},
		{"mean cut", deleteReply(ssrcCut), rtpStats{260, 7, 318, 124}},
		{"empty list", deleteReply("d11:average MOSd6:jitteri2e7:samplesi4ee15:MOS progressiond7:entriesleeee"), rtpStats{260, 7, 326, 128}},
		{"list without a MOS", deleteReply("d11:average MOSd6:jitteri2e7:samplesi4ee15:MOS progressiond7:entriesl" +
			"d3:MOSi0e6:jitteri3eeeeee"), rtpStats{260, 7, 334, 132}},
		{"an SSRC in two media", deleteReply(ssrcSilent, ssrcSilent), rtpStats{360, 7, 334, 132}},
		{"RTCP XR from one side", string(xr), rtpStats{490, 17, 354, 136}},
	} {
		_, reply, err := readNG(bufio.NewReader(strings.NewReader("k1 " + tc.reply)))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if s.add(reply); s != tc.want {
			t.Errorf("%s: sums %+v, want %+v", tc.name, s, tc.want)
		}
	}
}

// The gate adds the figures of each call once, when RTPengine accepts its
// delete, and none of a branch's delete or of a query.
func TestEpochGateRTPStats(t *testing.T) {
	const otherBranch = "z9hG4bKb5a.0e8c11e1e2a8d8a3b7b0e3c1f9d7a1c2.0"
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	reply := deleteReply(ssrcReported + ssrcSilent)
	commandBackend(t, backend, map[string]string{"offer": "d6:result2:oke", "answer": "d6:result2:oke", "query": reply, "delete": reply})
	eg := testEpochGate(t, gateSide)
	go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
	for i, tc := range []struct {
		cmd, call, branch string
		want              rtpStats
	}{
		{"offer", "c1", testBranch, rtpStats{}},
		{"offer", "c1", otherBranch, rtpStats{}},
		{"answer", "c1", testBranch, rtpStats{}},
		{"query", "c1", "", rtpStats{}},
		{"delete", "c1", otherBranch, rtpStats{}},
		{"delete", "c1", "", rtpStats{110, 7, 10, 4}},
		{"delete", "c1", "", rtpStats{110, 7, 10, 4}},
		{"offer", "c2", "", rtpStats{110, 7, 10, 4}},
		{"delete", "c2", "", rtpStats{220, 14, 20, 8}},
	} {
		req := withKey(withKey(withKey(testOffer, "command", tc.cmd), "call-id", tc.call), "dra-request-id", "r"+strconv.Itoa(i))
		if tc.branch != "" {
			req = withKey(req, "via-branch", tc.branch)
		}
		if reply := ask(t, k, g, string(encodeNG("k1", req))); !strings.Contains(reply, "6:result2:ok") {
			t.Fatalf("request %d: reply %q", i, reply)
		}
		eg.mu.Lock()
		got := eg.rtp
		eg.mu.Unlock()
		if got != tc.want {
			t.Errorf("after request %d, %s of %s: sums %+v, want %+v", i, tc.cmd, tc.call, got, tc.want)
		}
	}
}

// The sums have the figures in the reply to the gate's own delete too, and
// none of a delete that RTPengine answered with a warning.
func TestEpochGateRTPStatsOwnDelete(t *testing.T) {
	// An offer's reply over maxReply has the gate delete the call.
	over := "d6:result2:ok3:sdp" + strconv.Itoa(maxReply) + ":" + strings.Repeat("x", maxReply) + "e"
	reply := deleteReply(ssrcReported)
	warned := strings.TrimSuffix(reply, "e") + "7:warning12:no such calle"
	for _, tc := range []struct {
		name, offer, del string
		reply            string // to Kamailio's delete
		want             rtpStats
	}{
		{"the gate's own", over, reply, "d6:result2:oke", rtpStats{60, 7, 10, 4}},
		{"with a warning", "d6:result2:oke", warned, warned, rtpStats{}},
	} {
		g, k := udp(t), udp(t)
		gateSide, backend := net.Pipe()
		commandBackend(t, backend, map[string]string{"offer": tc.offer, "delete": tc.del})
		eg := testEpochGate(t, gateSide)
		go func() { _ = serveNG(g, eg.backend.log, eg.deadline, eg.handle) }()
		ask(t, k, g, string(encodeNG("k1", testOffer)))
		// After the gate's own delete this one gets that one's outcome.
		del := withKey(withKey(testOffer, "command", "delete"), "dra-request-id", "r2")
		if got, want := ask(t, k, g, string(encodeNG("k2", del))), "k2 "+tc.reply; got != want {
			t.Fatalf("%s: delete: reply %q, want %q", tc.name, got, want)
		}
		eg.mu.Lock()
		got := eg.rtp
		eg.mu.Unlock()
		if got != tc.want {
			t.Errorf("%s: sums %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
