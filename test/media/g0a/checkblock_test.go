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
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	blockT0   = time.Unix(1764806400, 0).UTC()
	blockEMin = blockT0.Add(10 * time.Second)
	blockEMax = blockEMin.Add(500 * time.Microsecond)
)

// blockFlow is a 20 s call of sipSteps' legs with the block at 10 s:
// every 20 ms a packet on each leg, relay-1 forwarding each 1 ms after it
// got it, but nothing ua-a sent after the block, up to 20.08 s; the BYE
// is at 20.1 s. drop leaves out the packets it is true for.
func blockFlow(drop func(u capture.UDP) bool) []capture.UDP {
	var out []capture.UDP
	at := func(u capture.UDP, t time.Time) capture.UDP {
		u.At = t
		return u
	}
	steps := sipSteps()
	for i, s := range steps[:7] {
		out = append(out, at(capture.UDP{Src: s.src, Dst: s.dst, Payload: s.msg, IfIndex: -1, CaptureInterface: -1}, blockT0.Add(time.Duration(i)*time.Millisecond)))
	}
	l := rtpLegs
	for seq := range uint16(1000) {
		t := blockT0.Add(100*time.Millisecond + time.Duration(seq)*20*time.Millisecond)
		out = append(out, at(rtpUDP(l.Caller, l.RelayForCaller, 0, 1, seq), t), at(rtpUDP(l.Callee, l.RelayForCallee, 0, 3, seq), t))
		if t.Before(blockEMax) {
			out = append(out, at(rtpUDP(l.RelayForCallee, l.Callee, 0, 1, seq), t.Add(time.Millisecond)))
		}
		out = append(out, at(rtpUDP(l.RelayForCaller, l.Caller, 0, 3, seq), t.Add(time.Millisecond)))
	}
	for i, s := range steps[7:] {
		out = append(out, at(capture.UDP{Src: s.src, Dst: s.dst, Payload: s.msg, IfIndex: -1, CaptureInterface: -1}, blockT0.Add(20100*time.Millisecond+time.Duration(i)*time.Millisecond)))
	}
	if drop != nil {
		out = slices.DeleteFunc(out, drop)
	}
	slices.SortStableFunc(out, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	return out
}

func blockInjections() []runjson.Injection {
	return []runjson.Injection{{ID: "block", Kind: "port-block", Observed: true, EMin: &blockEMin, EMax: &blockEMax,
		WidthMs: new(0.5), NFTCounter: &runjson.NFTCounter{After: 495}}}
}

func blockChecks(udps []capture.UDP, injs []runjson.Injection) map[string]error {
	return failed(portBlockChecks(udps, topology.G0a(), m01, injs))
}

func TestPortBlockChecksClean(t *testing.T) {
	checks := portBlockChecks(blockFlow(nil), topology.G0a(), m01, blockInjections())
	if f := failed(checks); len(checks) != 3 || len(f) > 0 {
		t.Errorf("%d checks %+v, want 3 ok", len(checks), checks)
	}
}

func TestPortBlockChecksLeak(t *testing.T) {
	// relay-1 forwards ua-a's packet 600, sent 2 s after the block.
	udps := blockFlow(nil)
	u := rtpUDP(rtpLegs.RelayForCallee, rtpLegs.Callee, 0, 1, 600)
	u.At = blockT0.Add(100*time.Millisecond + 600*20*time.Millisecond + time.Millisecond)
	udps = append(udps, u)
	slices.SortStableFunc(udps, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	wantFailed(t, blockChecks(udps, blockInjections()), "no leak to ua-b", "seq 600")
}

func TestPortBlockChecksNoMatch(t *testing.T) {
	// A relay that changed the SSRC leaves nothing to match: not a pass.
	udps := blockFlow(func(u capture.UDP) bool { return u.Src == rtpLegs.RelayForCallee })
	wantFailed(t, blockChecks(udps, blockInjections()), "no leak to ua-b", "matched")
}

func TestPortBlockChecksCalleeGap(t *testing.T) {
	// relay-1 stops ua-b's media to ua-a for 300 ms, 2 s after the block.
	gapFrom, gapTo := blockT0.Add(12*time.Second), blockT0.Add(12300*time.Millisecond)
	udps := blockFlow(func(u capture.UDP) bool {
		return u.Src == rtpLegs.RelayForCaller && !u.At.Before(gapFrom) && u.At.Before(gapTo)
	})
	wantFailed(t, blockChecks(udps, blockInjections()), "ua-b to ua-a after the block", "ms with no packet")
	// The same gap before E_max + 1 s is not checked.
	gapFrom, gapTo = blockT0.Add(10200*time.Millisecond), blockT0.Add(10500*time.Millisecond)
	if f := blockChecks(blockFlow(func(u capture.UDP) bool {
		return u.Src == rtpLegs.RelayForCaller && !u.At.Before(gapFrom) && u.At.Before(gapTo)
	}), blockInjections()); len(f) > 0 {
		t.Errorf("a gap within a second of the block failed %v", f)
	}
}

func TestPortBlockChecksInjection(t *testing.T) {
	injs := blockInjections()
	injs[0].NFTCounter.After = 0
	wantFailed(t, blockChecks(blockFlow(nil), injs), "inject block", "dropped nothing")
	injs = blockInjections()
	injs[0].Observed, injs[0].EMax, injs[0].NotObservedReason = false, nil, "Error: Could not process rule"
	f := blockChecks(blockFlow(nil), injs)
	if len(f) != 3 || f["inject block"] == nil {
		t.Errorf("failed %v, want all three for an injection without E_max", f)
	}
}

func TestPortBlockChecksFile(t *testing.T) {
	dir := t.TempDir()
	p := newPcapFileAt(t, filepath.Join(dir, "bridge.pcap"))
	for _, u := range blockFlow(nil) {
		p.at = u.At.Add(-20 * time.Millisecond) // udp adds 20 ms
		p.udp(u.Src, u.Dst, u.Payload)
	}
	if err := p.f.Sync(); err != nil {
		t.Fatal(err)
	}
	if f := failed(PortBlockChecks(p.path, topology.G0a(), m01, blockInjections())); len(f) > 0 {
		t.Errorf("failed %v", f)
	}
}
