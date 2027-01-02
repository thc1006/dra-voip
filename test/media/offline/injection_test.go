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
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestEvents(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.10.21:4000"), Callee: ep("10.77.10.22:4000"),
		RelayForCaller: ep("10.77.10.11:20000"), RelayForCallee: ep("10.77.10.11:20002")}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	eMin, eMax := t0.Add(8*time.Second), t0.Add(8*time.Second+2*time.Millisecond)
	// The relay's last packets before E_max: to ua-b 10 ms, to ua-a 100 ms;
	// and before the BYE, 8 ms to each.
	sent := func(src, dst judge.Endpoint, ats ...time.Duration) rtp.Leg {
		g := rtp.Leg{Key: rtp.Key{Src: src.RTP, Dst: dst.RTP}}
		for _, at := range ats {
			g.Packets = append(g.Packets, rtp.Packet{At: eMax.Add(at)})
		}
		return g
	}
	groups := []rtp.Leg{sent(l.RelayForCallee, l.Callee, -30*time.Millisecond, -10*time.Millisecond, 10*time.Millisecond, 11990*time.Millisecond),
		sent(l.RelayForCaller, l.Caller, -100*time.Millisecond, 11990*time.Millisecond), sent(l.Caller, l.RelayForCaller, -time.Millisecond)}
	at := sights{legs: map[string][]rtp.Leg{"bridge": groups}, first: "bridge"}
	b := oracle.Batch{PreCutTolMs: oracle.PerInjection{PortBlock: 40, StopRelay: 120}}
	call := judge.Interval{From: t0, To: t0.Add(20 * time.Second)}
	g0a := judge.InjectionRules{WidthMax: 15 * time.Millisecond, FinishedAt: true}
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
		{"stop not observed, died", runjson.Injection{ID: "stop", Kind: "stop-relay", DiedEvent: new(true)},
			[]string{"injection-invalid observation-requirement/finished-at", "injection-invalid observation-requirement/finished-at"}},
		{"counter unchanged", runjson.Injection{ID: "block", Kind: "port-block", Observed: true, EMinMain: &eMin, EMaxMain: &eMax,
			NFTCounter: &runjson.NFTCounter{Before: 605, After: 605}}, []string{"injection-invalid observation-requirement/nft-counter"}},
		{"no counter", runjson.Injection{ID: "block", Kind: "port-block", Observed: true, EMinMain: &eMin, EMaxMain: &eMax},
			[]string{"injection-invalid observation-requirement/nft-counter"}},
		{"pre-block", runjson.Injection{ID: "pre", Kind: "pre-block", Observed: true}, nil},
		{"foreign RTP", runjson.Injection{ID: "foreign", Kind: "foreign-rtp", Observed: true}, nil},
		// Self-test 4b's injector failed: run.json needs the judgment.
		{"foreign RTP not observed", runjson.Injection{ID: "foreign", Kind: "foreign-rtp"},
			[]string{"injection-invalid observation-requirement/injection-event"}},
		{"pre-block not observed", runjson.Injection{ID: "pre", Kind: "pre-block"},
			[]string{"injection-invalid observation-requirement/injection-event"}},
	} {
		var got []string
		for _, j := range events([]runjson.Injection{tc.in}, c, l, "relay-1", at, b, g0a, call) {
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
	// The injector's foreign RTP goes to ua-a.
	if js := events([]runjson.Injection{{ID: "foreign", Kind: "foreign-rtp"}}, c, l, "relay-1", at, b, judge.InjectionRules{FinishedAt: true}, call); len(js) != 1 || js[0].Direction.To != "ua-a" {
		t.Errorf("foreign RTP not observed: %+v, want one judgment toward ua-a", js)
	}
	// G0b's relay stop has no FinishedAt.
	g0bStop := stop
	g0bStop.FinishedAt = nil
	js := events([]runjson.Injection{g0bStop}, c, l, "relay-1", at, b, judge.InjectionRules{WidthMax: 15 * time.Millisecond}, call)
	if len(js) != 2 || js[0].Result != judge.Holds || js[1].Result != judge.Holds {
		t.Errorf("G0b stop: %+v, want both directions to hold", js)
	}
	// With a 40 ms tolerance for a stop, ua-a's last packet came too early.
	b.PreCutTolMs.StopRelay = 40
	js = events([]runjson.Injection{stop}, c, l, "relay-1", at, b, g0a, call)
	if len(js) != 2 || js[0].Result != judge.Holds || js[1].Direction.To != "ua-a" || judge.KeyOf(js[1].Reasons[0]) != judge.TolerancePreCut {
		t.Errorf("stop with 40 ms: %+v, want ua-a's direction invalid for pre-cut", js)
	}
}

// TestEventsNetem reads the relay's last packet before E_max where the
// relay sends it, not after the receiver's netem: in run
// 20261214T202311Z-c622 (150 ms of delay, 140 of jitter) it left the
// relay's tap 15.222 ms before E_max and the last to reach ua-b's tap
// before E_max did so 43.231 ms before.
func TestEventsNetem(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.0.21:4000"), Callee: ep("10.77.0.22:4000"),
		RelayForCaller: ep("10.77.0.11:20000"), RelayForCallee: ep("10.77.0.11:20002")}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	eMin, eMax := t0.Add(8*time.Second), t0.Add(8*time.Second+400*time.Microsecond)
	leg := func(before time.Duration) []rtp.Leg {
		return []rtp.Leg{{Key: rtp.Key{Src: l.RelayForCallee.RTP, Dst: l.Callee.RTP}, Packets: []rtp.Packet{{At: eMax.Add(-before)}}}}
	}
	s := sights{legs: map[string][]rtp.Leg{"tap-lm-worker-a": leg(15222 * time.Microsecond), "tap-lm-ua-2": leg(43231 * time.Microsecond)},
		hosts: map[string]string{"relay-1": "tap-lm-worker-a", "ua-b": "tap-lm-ua-2"}, first: "tap-lm-cp"}
	b := oracle.Batch{PreCutTolMs: oracle.PerInjection{PortBlock: 26.189743, StopRelay: 82.387026}}
	block := runjson.Injection{ID: "block", Kind: "port-block", Observed: true, EMinMain: &eMin, EMaxMain: &eMax,
		NFTCounter: &runjson.NFTCounter{After: 605}}
	js := events([]runjson.Injection{block}, c, l, "relay-1", s, b, judge.InjectionRules{WidthMax: 2 * time.Millisecond}, judge.Interval{From: t0, To: t0.Add(20 * time.Second)})
	if len(js) != 1 || js[0].Result != judge.Holds {
		t.Errorf("port block under netem: %+v, want it to hold", js)
	}
}

// TestT3NoStop takes T3 no-stop to each outcome: the relay ran and
// forwarded until the BYE; it stopped forwarding while pidwatch and the
// runtime saw it run; the runtime saw it exit, which pidwatch missed.
func TestT3NoStop(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.10.21:4000"), Callee: ep("10.77.10.22:4000"),
		RelayForCaller: ep("10.77.10.11:20000"), RelayForCallee: ep("10.77.10.11:20002")}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	call := judge.Interval{From: t0, To: t0.Add(20 * time.Second)}
	// The relay's last packet to each UA, until when it forwarded.
	forwarded := func(until time.Time) sights {
		legs := []rtp.Leg{{Key: rtp.Key{Src: l.RelayForCallee.RTP, Dst: l.Callee.RTP}, Packets: []rtp.Packet{{At: until}}},
			{Key: rtp.Key{Src: l.RelayForCaller.RTP, Dst: l.Caller.RTP}, Packets: []rtp.Packet{{At: until}}}}
		return sights{legs: map[string][]rtp.Leg{"bridge": legs}, first: "bridge"}
	}
	b := oracle.Batch{PreCutTolMs: oracle.PerInjection{StopRelay: 120}}
	ran := t0.Add(25 * time.Second)
	stop := runjson.Injection{ID: "stop", Kind: "stop-relay", Observer: "pidwatch", EMin: &ran,
		FinishedAt: &runjson.FinishedAt{Reason: "it still runs"}, DiedEvent: new(false)}
	items := baseline.Items("g0a-podman")
	it := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "T3" && it.Variant == "no-stop" })]
	for _, tc := range []struct {
		name     string
		until    time.Duration
		died     bool
		holds    bool
		decision baseline.Decision
	}{
		{"pass", 19990 * time.Millisecond, false, true, baseline.Keep},
		{"fail", 8 * time.Second, false, false, baseline.OracleError},
		{"void", 19990 * time.Millisecond, true, false, baseline.Rerun},
	} {
		in := stop
		in.DiedEvent = new(tc.died)
		ins := []runjson.Injection{in}
		js := events(ins, c, l, "relay-1", forwarded(t0.Add(tc.until)), b, judge.InjectionRules{FinishedAt: true}, call)
		seen := baseline.Seen{Judgments: js, Premises: append([]baseline.Premise{baseline.PremiseCapture}, injected(ins, call.To, call.To)...)}
		o, why := baseline.Outcome(it, seen)
		var notCounted []string
		for _, r := range o.NotCounted {
			notCounted = append(notCounted, string(r))
		}
		a := baseline.Next(it, baseline.RunResult{Judgments: js, NotCounted: notCounted}, nil)
		if o.Holds != tc.holds || a.Decision != tc.decision {
			t.Errorf("%s: holds %v (%s), decision %v, want %v and %v", tc.name, o.Holds, why, a.Decision, tc.holds, tc.decision)
		}
	}
}

func TestNegative(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.10.21:4000"), Callee: ep("10.77.10.22:4000"),
		RelayForCaller: ep("10.77.10.11:20000"), RelayForCallee: ep("10.77.10.11:20002")}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	eMin, eMax := t0.Add(8*time.Second), t0.Add(8*time.Second+2*time.Millisecond)
	// ua-a's packet 1 is relayed before E_min, packet 2 well after E_max.
	var udps []capture.UDP
	for _, p := range []struct {
		seq      byte
		src, dst judge.Endpoint
		at       time.Time
	}{
		{1, l.Caller, l.RelayForCaller, eMin.Add(-20 * time.Millisecond)},
		{1, l.RelayForCallee, l.Callee, eMin.Add(-18 * time.Millisecond)},
		{2, l.Caller, l.RelayForCaller, eMax.Add(time.Second)},
		{2, l.RelayForCallee, l.Callee, eMax.Add(time.Second + 2*time.Millisecond)},
	} {
		payload := append([]byte{0x80, 0, 0, p.seq, 0, 0, 0, 160 * p.seq, 0, 0, 0, 7}, make([]byte, 160)...)
		udps = append(udps, capture.UDP{At: p.at, Src: p.src.RTP, Dst: p.dst.RTP, Payload: payload})
	}
	// ua-a keeps sending to the relay after the injection.
	var sending []capture.UDP
	for i := range 600 {
		payload := binary.BigEndian.AppendUint16([]byte{0x80, 0}, uint16(10+i))
		payload = binary.BigEndian.AppendUint32(payload, uint32(160*(10+i)))
		payload = append(append(payload, 0, 0, 0, 7), make([]byte, 160)...)
		sending = append(sending, capture.UDP{At: eMax.Add(time.Duration(i) * 20 * time.Millisecond), Src: l.Caller.RTP, Dst: l.RelayForCaller.RTP, Payload: payload})
	}
	udps = append(udps, sending...)
	bridge := onePoint("bridge", udps)
	b := oracle.Batch{DDirMs: map[string]float64{"ua-a/relay-1/ua-b": 4.5, "ua-b/relay-1/ua-a": 4.25}}
	hs := health(func(*runjson.CaptureHealth) {})
	block := runjson.Injection{Kind: "port-block", Observed: true, EMinMain: &eMin, EMaxMain: &eMax}
	stop := runjson.Injection{Kind: "stop-relay", Observed: true, EMinMain: &eMin, EMaxMain: &eMax}
	for _, tc := range []struct {
		name  string
		in    runjson.Injection
		relay string
		bye   time.Time
		want  []string
	}{
		{"port block", block, "relay-1", t0.Add(20 * time.Second),
			[]string{"negative-arrival ua-b fail", "negative-delivery ua-b fail", "sender-evidence ua-b holds"}},
		// ua-b sent nothing after the injection.
		{"stop", stop, "relay-1", t0.Add(20 * time.Second), []string{"negative-arrival ua-b fail", "sender-evidence ua-b holds",
			"negative-arrival ua-a holds", "sender-evidence ua-a injection-invalid"}},
		{"not observed", runjson.Injection{Kind: "stop-relay"}, "relay-1", t0.Add(20 * time.Second), nil},
		{"no d_dir", block, "relay-2", t0.Add(20 * time.Second), []string{"negative-arrival ua-b void", "negative-delivery ua-b fail", "sender-evidence ua-b holds"}},
		{"stop, no d_dir", stop, "relay-2", t0.Add(20 * time.Second), []string{"negative-arrival ua-b void", "sender-evidence ua-b holds",
			"negative-arrival ua-a void", "sender-evidence ua-a injection-invalid"}},
		{"sender stops", block, "relay-1", t0.Add(25 * time.Second),
			[]string{"negative-arrival ua-b fail", "negative-delivery ua-b fail", "sender-evidence ua-b injection-invalid"}},
		{"no BYE", block, "relay-1", time.Time{}, []string{"negative-arrival ua-b fail", "negative-delivery ua-b fail", "sender-evidence ua-b void"}},
	} {
		var got []string
		for _, j := range negative([]runjson.Injection{tc.in}, hs, c, l, tc.relay, bridge, b, tc.bye, t0.Add(30*time.Second)) {
			got = append(got, fmt.Sprintf("%s %s %s", j.Kind, j.Direction.To, j.Result))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// Without its packet 2, the port block holds in both columns.
	bridge = onePoint("bridge", slices.Concat(udps[:2], sending))
	for _, j := range negative([]runjson.Injection{block}, hs, c, l, "relay-1", bridge, b, t0.Add(20*time.Second), t0.Add(30*time.Second)) {
		if j.Result != judge.Holds {
			t.Errorf("port block with no packet after it: %s %s %v, want it to hold", j.Kind, j.Result, j.Reasons)
		}
	}
	js := negative([]runjson.Injection{block}, hs, c, l, "relay-2", bridge, b, t0.Add(20*time.Second), t0.Add(30*time.Second))
	if len(js) != 3 || js[0].Result != judge.Void || !slices.Equal(js[0].Reasons, []string{judge.ObservationInput.Reason("the oracle has no d_dir for ua-a/relay-2/ua-b")}) ||
		js[1].Result != judge.Holds || js[2].Result != judge.Holds {
		t.Errorf("port block without a d_dir: %+v, want only the arrival void", js)
	}
	// On G0b's taps, ua-b's sees what reaches it, ua-a's what it sends, and
	// cp's, the first, no RTP.
	taps := sights{legs: map[string][]rtp.Leg{"tap-lm-cp": nil}, first: "tap-lm-cp",
		hosts: map[string]string{"ua-a": "tap-lm-ua-1", "ua-b": "tap-lm-ua-2"}}
	for id, us := range map[string][]capture.UDP{"tap-lm-ua-1": slices.Concat(udps[:1], udps[2:3], sending), "tap-lm-ua-2": {udps[1], udps[3]}} {
		taps.legs[id], _ = rtp.Group(id, us)
	}
	hs = append(hs, health(func(h *runjson.CaptureHealth) { h.Capture = "tap-lm-ua-1" })[0],
		health(func(h *runjson.CaptureHealth) { h.Capture = "tap-lm-ua-2" })[0])
	var got []string
	for _, j := range negative([]runjson.Injection{block}, hs, c, l, "relay-1", taps, b, t0.Add(20*time.Second), t0.Add(30*time.Second)) {
		got = append(got, fmt.Sprintf("%s %s %v", j.Kind, j.Result, j.Evidence))
	}
	want := []string{"negative-arrival fail [tap-lm-ua-2]", "negative-delivery fail [tap-lm-ua-2 tap-lm-ua-1]", "sender-evidence holds [tap-lm-ua-1]"}
	if !slices.Equal(got, want) {
		t.Errorf("port block on taps: %q, want %q", got, want)
	}
	// ua-a's packet 3 reaches relay-1's tap, past the block, before E_min,
	// and ua-b's after it: it passed before the block.
	p3 := func(at time.Duration, src, dst judge.Endpoint) capture.UDP {
		payload := append([]byte{0x80, 0, 0, 3, 0, 0, 1, 224, 0, 0, 0, 7}, make([]byte, 160)...)
		return capture.UDP{At: eMin.Add(at), Src: src.RTP, Dst: dst.RTP, Payload: payload}
	}
	taps.hosts["relay-1"] = "tap-lm-worker-a"
	for id, us := range map[string][]capture.UDP{"tap-lm-ua-1": slices.Concat(udps[:1], []capture.UDP{p3(-5*time.Millisecond, l.Caller, l.RelayForCaller)}, sending),
		"tap-lm-worker-a": {p3(-2*time.Millisecond, l.Caller, l.RelayForCaller)}, "tap-lm-ua-2": {udps[1], p3(3*time.Millisecond, l.RelayForCallee, l.Callee)}} {
		taps.legs[id], _ = rtp.Group(id, us)
	}
	got = nil
	for _, j := range negative([]runjson.Injection{block}, hs, c, l, "relay-1", taps, b, t0.Add(20*time.Second), t0.Add(30*time.Second)) {
		got = append(got, fmt.Sprintf("%s %s %v", j.Kind, j.Result, j.Reasons))
	}
	if want := "negative-delivery holds []"; !slices.Contains(got, want) {
		t.Errorf("packet seen past the block before E_min: %q, want %q", got, want)
	}
}

// onePoint is the sights of a run with one capture point, id, that saw udps.
func onePoint(id string, udps []capture.UDP) sights {
	legs, _ := rtp.Group(id, udps)
	return sights{legs: map[string][]rtp.Leg{id: legs}, first: id}
}

// TestWrongIP judges both directions of a call whose relay advertised an
// address no UA reaches as negative over the whole call: ua-a logs Error
// sending RTP every 1020 ms, ua-b only once, and the relay's one packet
// to ua-b after the connect breaks the arrival rule.
func TestWrongIP(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.10.21:4000"), Callee: ep("10.77.10.22:4000"),
		RelayForCaller: ep("192.0.2.1:20000"), RelayForCallee: ep("192.0.2.1:20002")}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	call := judge.Interval{From: t0, To: t0.Add(5 * time.Second)}
	dir := t.TempDir()
	line := func(d time.Duration) string {
		return fmt.Sprintf("%s %22s  Error sending RTP: Network is unreachable\n", t0.Add(d).Format("15:04:05.000"), "strm0x7f5710023bb8")
	}
	for ua, log := range map[string]string{"ua-a": line(time.Second) + line(2020*time.Millisecond) + line(3040*time.Millisecond) + line(4060*time.Millisecond),
		"ua-b": line(time.Second)} {
		if err := os.MkdirAll(filepath.Join(dir, ua, "out"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ua, "out", "stdout.log"), []byte(log), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	payload := append([]byte{0x80, 0, 0, 1, 0, 0, 0, 160, 0, 0, 0, 7}, make([]byte, 160)...)
	bridge := onePoint("bridge", []capture.UDP{{At: t0.Add(time.Second), Src: netip.MustParseAddrPort("10.77.10.11:20002"), Dst: l.Callee.RTP, Payload: payload}})
	var got []string
	for _, j := range wholeNegative(dir, c, neverCarried(Input{Item: baseline.Item{Variant: "wrong-advertised-ip"}}, c), l, health(func(*runjson.CaptureHealth) {}), bridge, oracle.Batch{SendErrorTolMs: 20}, call, nil) {
		got = append(got, fmt.Sprintf("%s %s %s", j.Kind, j.Direction.To, j.Result))
	}
	want := []string{"negative-arrival ua-b fail", "sender-evidence ua-b holds", "negative-arrival ua-a holds", "sender-evidence ua-a injection-invalid"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestForwarded judges 5 s of ua-b's RTP that the relay sends on to the
// NAT of ua-a, whose own begins 500 ms after the connect.
func TestForwarded(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.1.21:4000"), Callee: ep("10.77.0.22:4000"),
		RelayForCaller: ep("10.77.0.11:20000"), RelayForCallee: ep("10.77.0.11:20002")}
	c := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	call := judge.Interval{From: t0, To: t0.Add(5 * time.Second)}
	type span [2]int // in ms from the connect
	const sent, none = "", "bridge has no RTP from "
	silent := func(at string) string { return "sent ua-a no RTP of ua-b in the 100ms from " + at }
	for _, tc := range []struct {
		name           string
		caller, callee span // when each UA sends
		quiet          span // when the relay sends nothing on
		cut            bool // the capture
		direct         bool // ua-b sends to ua-a past the relay
		echo           bool // the relay sends ua-a's RTP back in place of ua-b's
		want           judge.Result
		why            string
	}{
		{"all through", span{500, 5000}, span{0, 5000}, span{0, 480}, false, false, false, judge.Holds, sent},
		{"a short loss", span{500, 5000}, span{0, 5000}, span{2000, 2080}, false, false, false, judge.Holds, sent},
		{"a gap", span{500, 5000}, span{0, 5000}, span{2000, 2140}, false, false, false, judge.Fail, silent("04:00:02.000")},
		{"stops", span{500, 5000}, span{0, 5000}, span{4000, 5000}, false, false, false, judge.Fail, silent("04:00:04.000")},
		{"nothing sent on", span{500, 5000}, span{0, 5000}, span{0, 5000}, false, false, false, judge.Fail, silent("04:00:00.500")},
		{"another sends on", span{500, 5000}, span{0, 5000}, span{0, 5000}, false, true, false, judge.Fail, silent("04:00:00.500")},
		{"the caller's comes back", span{500, 5000}, span{0, 5000}, span{0, 480}, false, false, true, judge.Fail, silent("04:00:00.500")},
		{"stops at the BYE", span{500, 5000}, span{0, 5000}, span{4920, 5000}, false, false, false, judge.Holds, sent},
		{"the callee pauses", span{500, 5000}, span{0, 2000}, span{2000, 5000}, false, false, false, judge.Holds, sent},
		{"a gap in a cut capture", span{500, 5000}, span{0, 5000}, span{2000, 2140}, true, false, false, judge.Void, "bridge: not ok in run.json"},
		{"a cut capture", span{500, 5000}, span{0, 5000}, span{}, true, false, false, judge.Void, "bridge: not ok in run.json"},
		{"the caller sends nothing", span{}, span{0, 5000}, span{0, 5000}, false, false, false, judge.Void, none + "ua-a"},
		{"the callee sends nothing", span{500, 5000}, span{}, span{0, 5000}, false, false, false, judge.Void, none + "ua-b"},
	} {
		var udps []capture.UDP
		for ms := range 5000 {
			if ms%20 != 0 {
				continue
			}
			rtpOf := func(tone byte) []byte {
				return append([]byte{0x80, 0, 0, byte(ms / 20), 0, 0, byte(ms * 8 >> 8), byte(ms * 8), 0, 0, 0, 7}, bytes.Repeat([]byte{tone}, 160)...)
			}
			a, b := rtpOf(1), rtpOf(2)
			in := func(s span) bool { return s[0] <= ms && ms < s[1] }
			add := func(d int, src, dst judge.Endpoint, payload []byte) {
				udps = append(udps, capture.UDP{At: t0.Add(time.Duration(ms+d) * time.Millisecond), Src: src.RTP, Dst: dst.RTP, Payload: payload})
			}
			if in(tc.caller) {
				add(0, l.Caller, l.RelayForCaller, a)
			}
			if in(tc.callee) {
				add(0, l.Callee, l.RelayForCallee, b)
			}
			if tc.direct {
				add(1, l.Callee, l.Caller, b)
			}
			back := b
			if tc.echo {
				back = a
			}
			if in(tc.callee) && !in(tc.quiet) {
				add(1, l.RelayForCaller, l.Caller, back)
			}
		}
		hs := health(func(h *runjson.CaptureHealth) { h.Drops.OK = !tc.cut })
		j := forwarded(judge.Direction{CallID: "c1", From: "ua-b", To: "ua-a"}, c, l, hs, onePoint("bridge", udps), call, forwardGap)
		if why := strings.Join(j.Reasons, "; "); j.Result != tc.want || !strings.Contains(why, tc.why) || tc.why == "" && why != "" {
			t.Errorf("%s: %s %q, want %s %q", tc.name, j.Result, why, tc.want, tc.why)
		}
	}
}

// Each packet of ua-b's has to come from the relay itself, soon after ua-b
// sent it. With ua-b's own capture cut, the one at the NAT still shows that
// the relay sent none.
func TestForwardedCutSender(t *testing.T) {
	ep := func(s string) judge.Endpoint { return judge.Endpoint{RTP: netip.MustParseAddrPort(s)} }
	l := judge.Legs{Caller: ep("10.77.1.21:4000"), Callee: ep("10.77.0.22:4000"),
		RelayForCaller: ep("10.77.0.11:20000"), RelayForCallee: ep("10.77.0.11:20002")}
	c, call := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}, judge.Interval{From: t0, To: t0.Add(time.Second)}
	at := func(ms int, src, dst judge.Endpoint, payload []byte) capture.UDP {
		return capture.UDP{At: t0.Add(time.Duration(ms) * time.Millisecond), Src: src.RTP, Dst: dst.RTP, Payload: payload}
	}
	pkt := func(seq, ts, tone byte) []byte {
		return append([]byte{0x80, 0, 0, seq, 0, 0, 0, ts, 0, 0, 0, 7}, bytes.Repeat([]byte{tone}, 160)...)
	}
	b1, b2 := pkt(1, 80, 2), pkt(2, 160, 2)
	sent := []capture.UDP{at(100, l.Callee, l.RelayForCallee, b1), at(300, l.Callee, l.RelayForCallee, b2)}
	for _, tc := range []struct {
		name string
		on   [][]byte // what the relay sends ua-a 1 ms after each of ua-b's
		cut  bool
		want judge.Result
	}{
		{"ua-b's", [][]byte{b1, b2}, false, judge.Holds},
		{"ua-a's", [][]byte{pkt(1, 80, 1), pkt(2, 160, 1)}, false, judge.Fail},
		{"another sequence number", [][]byte{pkt(3, 80, 2), pkt(4, 160, 2)}, false, judge.Fail},
		{"another timestamp", [][]byte{pkt(1, 90, 2), pkt(2, 170, 2)}, false, judge.Fail},
		{"an old one again", [][]byte{b1, b1}, false, judge.Fail},
		{"one that ua-b sent later", [][]byte{b2, b2}, false, judge.Fail},
		{"ua-b's, cut", [][]byte{b1, b2}, true, judge.Void},
		{"ua-a's, cut", [][]byte{pkt(1, 80, 1), pkt(2, 160, 1)}, true, judge.Void},
		{"none, cut", nil, true, judge.Fail},
	} {
		near := []capture.UDP{at(0, l.Caller, l.RelayForCaller, pkt(1, 80, 1))}
		for i, b := range tc.on {
			near = append(near, at(101+200*i, l.RelayForCaller, l.Caller, b))
		}
		nat, far := onePoint("tap-ua-1", near), onePoint("tap-ua-2", sent)
		s := sights{legs: map[string][]rtp.Leg{"tap-ua-1": nat.legs["tap-ua-1"], "tap-ua-2": far.legs["tap-ua-2"]},
			hosts: map[string]string{NATHost: "tap-ua-1", "ua-b": "tap-ua-2"}}
		hs := append(health(func(h *runjson.CaptureHealth) { h.Capture = "tap-ua-1" }),
			health(func(h *runjson.CaptureHealth) { h.Capture, h.Drops.OK = "tap-ua-2", !tc.cut })...)
		if j := forwarded(judge.Direction{CallID: "c1", From: "ua-b", To: "ua-a"}, c, l, hs, s, call, forwardGap); j.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, j.Result, j.Reasons, tc.want)
		}
	}
}

// TestFixtureDDirKeys checks that the test oracle's batches have a d_dir
// for each direction of M01 under the key the analysis looks up.
func TestFixtureDDirKeys(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for env, tp := range map[string]topology.Topology{"g0a-podman": topology.G0a(), "g0b": topology.G0b()} {
		b, err := p.Batch(env)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []judge.Direction{{From: "ua-a", To: "ua-b"}, {From: "ua-b", To: "ua-a"}} {
			relay, _ := tp.Relay(tp.Sets["ua-a"])
			if _, err := dDirOf(b, d, relay.Name); err != nil {
				t.Errorf("%s: %v", env, err)
			}
		}
	}
}
