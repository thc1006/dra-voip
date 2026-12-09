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

package offline

import (
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestEvents(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.10.21:4000"), Callee: ep("10.77.10.22:4000"),
		RelayForCaller: ep("10.77.10.11:20000"), RelayForCallee: ep("10.77.10.11:20002")}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	eMin, eMax := t0.Add(8*time.Second), t0.Add(8*time.Second+2*time.Millisecond)
	// The relay's last packets before E_max: to ua-b 10 ms, to ua-a 100 ms.
	sent := func(src, dst judge.Endpoint, ats ...time.Duration) rtp.Leg {
		g := rtp.Leg{Key: rtp.Key{Src: src.RTP, Dst: dst.RTP}}
		for _, at := range ats {
			g.Packets = append(g.Packets, rtp.Packet{At: eMax.Add(at)})
		}
		return g
	}
	groups := []rtp.Leg{sent(l.RelayForCallee, l.Callee, -30*time.Millisecond, -10*time.Millisecond, 10*time.Millisecond),
		sent(l.RelayForCaller, l.Caller, -100*time.Millisecond), sent(l.Caller, l.RelayForCaller, -time.Millisecond)}
	b := oracle.Batch{PreCutTolMs: oracle.PerInjection{PortBlock: 40, StopRelay: 120}}
	call := judge.Interval{From: t0, To: t0.Add(20 * time.Second)}
	block := runjson.Injection{ID: "block", Kind: "port-block", Observed: true, EMinMain: &eMin, EMaxMain: &eMax,
		NFTCounter: &runjson.NFTCounter{After: 605}}
	stop := runjson.Injection{ID: "stop", Kind: "stop-relay", Observed: true, EMinMain: &eMin, EMaxMain: &eMax,
		FinishedAt: &runjson.FinishedAt{Value: eMin, StartedAt: t0}}
	for _, tc := range []struct {
		name string
		in   runjson.Injection
		want []string // per direction: the result and the first reason's key
	}{
		{"port block", block, []string{"holds"}},
		{"stop", stop, []string{"holds", "holds"}},
		{"stop not observed", runjson.Injection{ID: "stop", Kind: "stop-relay"},
			[]string{"injection-invalid observation-requirement/injection-event", "injection-invalid observation-requirement/injection-event"}},
		{"counter unchanged", runjson.Injection{ID: "block", Kind: "port-block", Observed: true, EMinMain: &eMin, EMaxMain: &eMax,
			NFTCounter: &runjson.NFTCounter{Before: 605, After: 605}}, []string{"injection-invalid observation-requirement/nft-counter"}},
		{"no counter", runjson.Injection{ID: "block", Kind: "port-block", Observed: true, EMinMain: &eMin, EMaxMain: &eMax},
			[]string{"injection-invalid observation-requirement/nft-counter"}},
		{"pre-block", runjson.Injection{ID: "pre", Kind: "pre-block", Observed: true}, nil},
	} {
		var got []string
		for _, j := range events([]runjson.Injection{tc.in}, c, l, groups, b, 15*time.Millisecond, call) {
			s := string(j.Result)
			if len(j.Reasons) > 0 {
				s += " " + string(judge.KeyOf(j.Reasons[0]))
			}
			got = append(got, s)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// With a 40 ms tolerance for a stop, ua-a's last packet came too early.
	b.PreCutTolMs.StopRelay = 40
	js := events([]runjson.Injection{stop}, c, l, groups, b, 15*time.Millisecond, call)
	if len(js) != 2 || js[0].Result != judge.Holds || js[1].Direction.To != "ua-a" || judge.KeyOf(js[1].Reasons[0]) != judge.TolerancePreCut {
		t.Errorf("stop with 40 ms: %+v, want ua-a's direction invalid for pre-cut", js)
	}
}
