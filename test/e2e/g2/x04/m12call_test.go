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

package x04

import (
	"encoding/binary"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// replayStart and replayEnd are the starts of the replay row and row 20.
var (
	replayStart = time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)
	replayEnd   = replayStart.Add(12 * time.Second)
)

// stream is RTP every 20 ms from 1 s before replayStart to 1 s after
// replayEnd, PCMU of tone n with ua's markers.
func stream(src, dst, ua string, n int) []capture.UDP {
	pcm := playfile.Build(playfile.Spec{UA: ua, Freq: tone.Frequencies[n], Amplitude: g0a.ToneAmplitude, Seconds: 14})
	var out []capture.UDP
	for i := range len(pcm) / 160 {
		h := make([]byte, 12, 172)
		h[0] = 0x80
		binary.BigEndian.PutUint16(h[2:], uint16(i))
		binary.BigEndian.PutUint32(h[4:], uint32(i*160))
		out = append(out, capture.UDP{At: replayStart.Add(time.Duration(i)*20*time.Millisecond - time.Second),
			Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: g711.Encode(h, pcm[i*160:(i+1)*160])})
	}
	return out
}

func TestJudgeM12Call(t *testing.T) {
	const uaA, uaB, legA, legB = "10.77.0.21:4100", "10.77.0.22:4100", "10.77.0.11:20000", "10.77.0.11:20002"
	at := func(d time.Duration, src, dst, payload string) capture.UDP {
		return capture.UDP{At: replayStart.Add(d), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: []byte(payload)}
	}
	sip := func(d time.Duration, method, call string) capture.UDP {
		return at(d, "10.77.0.21:5060", "10.77.0.10:5060", method+" sip:ua-b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bK1\r\n"+
			"From: <sip:ua-a@10.77.0.10>;tag=f\r\nTo: <sip:ua-b@10.77.0.10>;tag=t\r\nCall-ID: "+call+"\r\nCSeq: 2 "+method+"\r\nContent-Length: 0\r\n\r\n")
	}
	replayAt := func(d time.Duration) capture.UDP {
		return at(d, "10.77.0.10:22222", "10.77.0.11:2001", "c2 d7:command6:deletee")
	}
	streams := map[string][]capture.UDP{
		"a sent": stream(uaA, legA, "ua-a", 0), "b got": stream(legB, uaB, "ua-a", 0),
		"b sent": stream(uaB, legB, "ua-b", 1), "a got": stream(legA, uaA, "ua-b", 1),
	}
	// without drops the RTP of a stream from d on for l.
	without := func(name string, d, l time.Duration) map[string][]capture.UDP {
		from := replayStart.Add(d)
		return map[string][]capture.UDP{name: slices.DeleteFunc(slices.Clone(streams[name]), func(u capture.UDP) bool {
			return !u.At.Before(from) && u.At.Before(from.Add(l))
		})}
	}
	// With one packet of 14, no gap is over 300 ms, but the tone is too weak.
	sparse := map[string][]capture.UDP{}
	for i, u := range streams["a got"] {
		if i%14 == 0 {
			sparse["a got"] = append(sparse["a got"], u)
		}
	}
	itself := map[string][]capture.UDP{"a got": stream(legA, uaA, "ua-a", 0)}
	itselfGap := map[string][]capture.UDP{"a got": slices.Delete(slices.Clone(itself["a got"]), 100, 150)}
	drops := map[string]string{"capture/bridge.json": strings.Replace(wholeStop, `"KernelDrops": 0`, `"KernelDrops": 2`, 1)}
	beat := func(stall bool) string {
		var b strings.Builder
		for s := range 20 {
			if !stall || s < 5 || s > 11 {
				fmt.Fprintln(&b, replayStart.Add(time.Duration(s-5)*time.Second).UnixNano())
			}
		}
		return b.String()
	}
	const epochsFile, podsFile = "watch-relayepochs.json", "watch-pods-voip-ns2.json"
	epoch := func(claim, e string) string {
		return fmt.Sprintf(`{"type": "ADDED", "object": {"spec": {"claimUID": %q, "epoch": %q}}}`+"\n", claim, e)
	}
	pod := func(name, id string) string {
		return fmt.Sprintf(`{"type": "MODIFIED", "object": {"metadata": {"name": %q}, "status": {"containerStatuses": [{"containerID": %q}]}}}`+"\n", name, id)
	}
	steps := func(from, to time.Time) string {
		return from.Format(time.RFC3339Nano) + " row replay\n" + to.Format(time.RFC3339Nano) + " row 20\n"
	}
	replayed := replayAt(5 * time.Second)
	for _, tc := range []struct {
		name, want, reason string
		media              map[string][]capture.UDP // in place of streams
		other              []capture.UDP
		files              map[string]string // in place of the run's; removed when empty
	}{
		{"undisturbed", "holds", "", nil, []capture.UDP{replayed}, nil},
		{"a BYE at row 20 and another call's INVITE", "holds", "", nil,
			[]capture.UDP{replayed, sip(12*time.Second, "BYE", "call-c"), sip(6*time.Second, "INVITE", "call-b"), sip(6*time.Second, "ACK", "call-c")}, nil},
		{"a re-INVITE", "fail", "call c had the request INVITE", nil, []capture.UDP{replayed, sip(6*time.Second, "INVITE", "call-c")}, nil},
		{"a BYE", "fail", "call c had the request BYE", nil, []capture.UDP{replayed, sip(11*time.Second, "BYE", "call-c")}, nil},
		{"a re-INVITE, labcap failed", "fail", "call c had the request INVITE", nil, []capture.UDP{replayed, sip(6*time.Second, "INVITE", "call-c")}, map[string]string{"labcap.exit": "1\n"}},
		// 80 ms are 82.48 cycles of ua-b's tone: joined over them, it cancels.
		{"a short loss", "holds", "", without("a got", 6*time.Second, 80*time.Millisecond), []capture.UDP{replayed}, nil},
		{"ua-a hears nothing for 1 s", "fail", "ua-a got no RTP from the relay", without("a got", 6*time.Second, time.Second), []capture.UDP{replayed}, nil},
		{"ua-b hears nothing at the end", "fail", "ua-b got no RTP from the relay", without("b got", 11*time.Second, 5*time.Second), []capture.UDP{replayed}, nil},
		{"ua-b hears nothing at the start", "fail", "ua-b got no RTP from the relay", without("b got", -time.Second, 2*time.Second), []capture.UDP{replayed}, nil},
		{"nothing for 1 s, kernel drops", "void", "a hole in the capture", without("a got", 6*time.Second, time.Second), []capture.UDP{replayed}, drops},
		{"nothing for 1 s in a stall", "void", "with a stall", without("a got", 6*time.Second, time.Second), []capture.UDP{replayed}, map[string]string{"heartbeat.txt": beat(true)}},
		{"ua-b sent nothing for 1 s", "void", "ua-b sent the relay no RTP", without("b sent", 6*time.Second, time.Second), []capture.UDP{replayed}, nil},
		{"ua-a hears itself", "fail", "ua-a hears itself", itself, []capture.UDP{replayed}, nil},
		{"ua-a hears itself with a gap, kernel drops", "fail", "ua-a hears itself", itselfGap, []capture.UDP{replayed}, drops},
		{"one packet of 14", "fail", "ua-a does not hear ua-b", sparse, []capture.UDP{replayed}, nil},
		{"one packet of 14, kernel drops", "void", "ua-a does not hear ua-b", sparse, []capture.UDP{replayed}, drops},
		{"one packet of 14 in a stall", "void", "ua-a does not hear ua-b", sparse, []capture.UDP{replayed}, map[string]string{"heartbeat.txt": beat(true)}},
		{"from another block's port", "fail", "ua-a got no RTP", map[string][]capture.UDP{"a got": stream("10.77.0.11:20004", uaA, "ua-b", 1)}, []capture.UDP{replayed}, nil},
		{"no replay in the capture", "void", "after a replayed request", nil, nil, nil},
		{"a replay 4 s before the end", "void", "after a replayed request", nil, []capture.UDP{replayed, replayAt(8 * time.Second)}, nil},
		{"two epochs of C", "fail", "more than one epoch", nil, []capture.UDP{replayed}, map[string]string{epochsFile: epoch("c", "e1") + epoch("c", "e2")}},
		{"no epoch of C", "void", "no epoch of C's relay", nil, []capture.UDP{replayed}, map[string]string{epochsFile: epoch("b", "e1")}},
		{"relay-c's container restarted", "fail", "more than one container", nil, []capture.UDP{replayed}, map[string]string{podsFile: pod("relay-c", "c1") + pod("relay-c", "c2")}},
		{"no container of relay-c", "void", "no container of C's relay", nil, []capture.UDP{replayed}, map[string]string{podsFile: pod("relay-c", "") + pod("relay-b", "c1")}},
		{"no Pod watch", "void", "C's relay is not judged", nil, []capture.UDP{replayed}, map[string]string{podsFile: ""}},
		{"no replay row", "void", "no replay row before row 20", nil, []capture.UDP{replayed}, map[string]string{"steps.txt": strings.Split(steps(replayStart, replayEnd), "\n")[1] + "\n"}},
		{"no heartbeat", "void", "call c is not judged", nil, []capture.UDP{replayed}, map[string]string{"heartbeat.txt": ""}},
		{"no such block", "void", "no EndpointOwnership has block", nil, []capture.UDP{replayed}, map[string]string{"endpointownerships.json": `{"items": []}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			files := map[string]string{
				"labcap.exit": "0\n", "capture/bridge.json": wholeStop, "heartbeat.txt": beat(false), "steps.txt": steps(replayStart, replayEnd),
				epochsFile: epoch("a", "e0") + epoch("c", "e1") + epoch("c", "e1"), podsFile: pod("relay-b", "c0") + pod("relay-c", "") + pod("relay-c", "c1"),
				"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b-1", "advertisedIP": "10.77.0.11", "mediaFirst": 20000, "mediaLast": 20003}]}}]}`,
			}
			maps.Copy(files, tc.files)
			for name, content := range files {
				if content != "" {
					labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
				}
			}
			media := maps.Clone(streams)
			maps.Copy(media, tc.media)
			udps := slices.Concat(tc.other, media["a sent"], media["b sent"], media["a got"], media["b got"])
			slices.SortStableFunc(udps, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
			pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
			obs, err := JudgeM12(dir)
			if err != nil || len(obs) != 6 || obs[5].Kind != "m12-c-unaffected" || string(obs[5].Result) != tc.want ||
				!strings.Contains(fmt.Sprint(obs[5].Reasons), tc.reason) {
				t.Errorf("JudgeM12() = %+v, %v; want m12-c-unaffected %s with %q", obs, err, tc.want, tc.reason)
			}
		})
	}
}
