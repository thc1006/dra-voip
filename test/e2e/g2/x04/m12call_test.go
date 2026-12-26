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
)

// replayStart and replayEnd are the starts of the replay row and row 20.
var (
	replayStart = time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)
	replayEnd   = replayStart.Add(12 * time.Second)
)

func TestJudgeM12Call(t *testing.T) {
	at := func(d time.Duration, src, dst, payload string) capture.UDP {
		return capture.UDP{At: replayStart.Add(d), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: []byte(payload)}
	}
	sip := func(d time.Duration, method, call string) capture.UDP {
		return at(d, "10.77.0.21:5060", "10.77.0.10:5060", method+" sip:ua-b@10.77.0.22 SIP/2.0\r\nVia: SIP/2.0/UDP 10.77.0.21:5060;branch=z9hG4bK1\r\n"+
			"From: <sip:ua-a@10.77.0.10>;tag=f\r\nTo: <sip:ua-b@10.77.0.10>;tag=t\r\nCall-ID: "+call+"\r\nCSeq: 2 "+method+"\r\nContent-Length: 0\r\n\r\n")
	}
	ok := func(d time.Duration, method string) capture.UDP {
		return at(d, "10.77.0.10:5060", "10.77.0.21:5060",
			strings.Replace(string(sip(0, method, "call-c").Payload), method+" sip:ua-b@10.77.0.22 SIP/2.0", "SIP/2.0 200 OK", 1))
	}
	replayAt := func(d time.Duration) capture.UDP {
		return at(d, "10.77.0.10:22222", "10.77.0.11:2001", "c2 d7:command6:deletee")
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
		udps               []capture.UDP
		files              map[string]string // in place of the run's; removed when empty
	}{
		{"undisturbed", "holds", "", []capture.UDP{replayed}, nil},
		{"a BYE at row 20 and another call's INVITE", "holds", "",
			[]capture.UDP{replayed, sip(12*time.Second, "BYE", "call-c"), sip(6*time.Second, "INVITE", "call-b"), sip(6*time.Second, "ACK", "call-c")}, nil},
		{"a re-INVITE", "fail", "call c had the request INVITE", []capture.UDP{replayed, sip(6*time.Second, "INVITE", "call-c")}, nil},
		{"a BYE before the replay", "fail", "a BYE before the replay", []capture.UDP{replayed, sip(-2*time.Second, "BYE", "call-c")}, nil},
		{"an INVITE and an ACK before the replay", "holds", "", []capture.UDP{replayed, sip(-10*time.Second, "INVITE", "call-c"), sip(-8*time.Second, "ACK", "call-c")}, nil},
		{"a message that cannot be read", "void", "cannot be read", []capture.UDP{replayed, at(6*time.Second, "10.77.0.21:5060", "10.77.0.10:5060", "INVITE sip:ua-b@10.77.0.22 SIP/2.0\r\nCall-ID: ")}, nil},
		{"a BYE and a message that cannot be read", "fail", "cannot be read",
			[]capture.UDP{replayed, sip(6*time.Second, "BYE", "call-c"), at(6*time.Second, "10.77.0.21:5060", "10.77.0.10:5060", "INVITE")}, nil},
		{"a keep-alive", "holds", "", []capture.UDP{replayed, at(6*time.Second, "10.77.0.21:5060", "10.77.0.10:5060", "\r\n\r\n")}, nil},
		{"a BYE", "fail", "call c had the request BYE", []capture.UDP{replayed, sip(11*time.Second, "BYE", "call-c")}, nil},
		{"a re-INVITE, labcap failed", "fail", "call c had the request INVITE", []capture.UDP{replayed, sip(6*time.Second, "INVITE", "call-c")}, map[string]string{"labcap.exit": "1\n"}},
		{"no answer of call c", "void", "does not show call c answered", []capture.UDP{replayed}, nil},
		{"no answer of call c but a BYE", "fail", "a BYE before the replay", []capture.UDP{replayed, sip(-2*time.Second, "BYE", "call-c")}, nil},
		{"no answer of call c but to an UPDATE", "void", "does not show call c answered", []capture.UDP{replayed, ok(-9*time.Second, "UPDATE")}, nil},
		{"no answer of call c before the replay", "void", "does not show call c answered", []capture.UDP{replayed, ok(2*time.Second, "INVITE")}, nil},
		{"replies.jsonl cut", "void", "replies.jsonl", []capture.UDP{replayed},
			map[string]string{"replies.jsonl": replies(refusal(claimA, epochA), "offer", "answer", "delete") + "{"}},
		{"the replay ended with 255", "void", "the exit status of the replay", []capture.UDP{replayed}, map[string]string{"replay.exit": "255\n"}},
		{"kernel drops", "void", "kernel drops 2", []capture.UDP{replayed},
			map[string]string{"capture/bridge.json": strings.Replace(wholeStop, `"KernelDrops": 0`, `"KernelDrops": 2`, 1)}},
		{"no replay in the capture", "void", "from the last replayed request", nil, nil},
		{"the first sending only", "void", "from the last replayed request", []capture.UDP{replayAt(-2 * time.Second)}, nil},
		{"a replay 4 s before the end", "void", "from the last replayed request", []capture.UDP{replayed, replayAt(8 * time.Second)}, nil},
		{"two epochs of C", "fail", "more than one epoch", []capture.UDP{replayed}, map[string]string{epochsFile: epoch("c", "e1") + epoch("c", "e2")}},
		{"an epoch watch that stopped", "void", "watch-relayepochs.whole", []capture.UDP{replayed}, map[string]string{"watch-relayepochs.whole": ""}},
		{"a Pod watch that stopped", "void", "watch-pods-voip-ns2.whole", []capture.UDP{replayed}, map[string]string{"watch-pods-voip-ns2.whole": ""}},
		{"two epochs of C, a watch that stopped", "fail", "more than one epoch", []capture.UDP{replayed},
			map[string]string{epochsFile: epoch("c", "e1") + epoch("c", "e2"), "watch-relayepochs.whole": ""}},
		{"no epoch of C", "void", "no epoch of C's relay", []capture.UDP{replayed}, map[string]string{epochsFile: epoch("b", "e1")}},
		{"relay-c's container restarted", "fail", "more than one container", []capture.UDP{replayed}, map[string]string{podsFile: pod("relay-c", "c1") + pod("relay-c", "c2")}},
		{"no container of relay-c", "void", "no container of C's relay", []capture.UDP{replayed}, map[string]string{podsFile: pod("relay-c", "") + pod("relay-b", "c1")}},
		{"no Pod watch", "void", "C's relay is not judged", []capture.UDP{replayed}, map[string]string{podsFile: ""}},
		{"no replay row", "void", "no replay row before row 20", []capture.UDP{replayed}, map[string]string{"steps.txt": strings.Split(steps(replayStart, replayEnd), "\n")[1] + "\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			files := map[string]string{
				"labcap.exit": "0\n", "capture/bridge.json": wholeStop, "steps.txt": steps(replayStart, replayEnd),
				"watch-relayepochs.whole": "\n", "watch-pods-voip-ns2.whole": "\n",
				epochsFile: epoch("a", "e0") + epoch("c", "e1") + epoch("c", "e1"), podsFile: pod("relay-b", "c0") + pod("relay-c", "") + pod("relay-c", "c1"),
			}
			maps.Copy(files, tc.files)
			for name, content := range files {
				if content != "" {
					labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
				}
			}
			if !strings.HasPrefix(tc.name, "no answer") {
				tc.udps = append(tc.udps, ok(-9*time.Second, "INVITE"))
			}
			slices.SortStableFunc(tc.udps, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
			pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), tc.udps)
			obs, err := JudgeM12(dir)
			if err != nil || len(obs) != 7 || obs[6].Kind != "m12-c-unaffected" || string(obs[6].Result) != tc.want ||
				!strings.Contains(fmt.Sprint(obs[6].Reasons), tc.reason) {
				t.Errorf("JudgeM12() = %+v, %v; want m12-c-unaffected %s with %q", obs, err, tc.want, tc.reason)
			}
		})
	}
}
