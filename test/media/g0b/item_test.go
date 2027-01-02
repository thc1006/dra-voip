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

package g0b

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestUAArgs(t *testing.T) {
	tp := topology.G0b()
	m01Caller, m01Callee, _ := uaArgs(tp, m01, setup{})
	for _, tc := range []struct {
		caseID, variant string
		callee          []string
		env             map[string]string
		killed          bool
	}{
		{"T6", "no-auto-rec", slices.DeleteFunc(slices.Clone(m01Callee), func(a string) bool { return a == "--auto-rec" }), nil, false},
		{"T6", "kill", m01Callee, g0a.KillEnv(m01), true},
		{"T8", "1.5s", m01Callee, g0a.PauseEnv(m01), false},
		{"T8", "400ms", m01Callee, g0a.BlockPauseEnv(), false},
		{"T1", "0ms", m01Callee, nil, false},
		{"M01", "", m01Callee, nil, false},
	} {
		su, err := setupOf(&Item{Item: baseline.Item{CaseID: tc.caseID, Variant: tc.variant}}, tp, m01)
		if err != nil {
			t.Fatal(err)
		}
		caller, callee, err := uaArgs(tp, m01, su)
		if err != nil || !slices.Equal(caller, m01Caller) || !slices.Equal(callee, tc.callee) || !maps.Equal(su.calleeEnv, tc.env) || su.killed != tc.killed {
			t.Errorf("%s %s: caller %q, callee %q, env %v, killed %v, %v; want callee %q, env %v", tc.caseID, tc.variant, caller, callee, su.calleeEnv, su.killed, err, tc.callee, tc.env)
		}
	}
}

// TestT8Pause pins each T8 pause, which the wrapper counts from the
// connect: 400ms's starts 200 ms before to 300 ms after the port block,
// 1.5s's mid-call.
func TestT8Pause(t *testing.T) {
	for _, tc := range []struct {
		variant string
		lo, hi  time.Duration
	}{
		{"400ms", g0a.InjectAfter - 200*time.Millisecond, g0a.InjectAfter + 300*time.Millisecond},
		{"1.5s", m01.Duration / 2, m01.Duration / 2},
	} {
		su, err := setupOf(&Item{Item: baseline.Item{CaseID: "T8", Variant: tc.variant}}, topology.G0b(), m01)
		at, perr := strconv.Atoi(su.calleeEnv["PJSUA_PAUSE_AT_MS"])
		if d := time.Duration(at) * time.Millisecond; err != nil || perr != nil || d < tc.lo || d > tc.hi {
			t.Errorf("T8 %s: pause at %v after the connect (%v, %v), want %v to %v", tc.variant, d, err, perr, tc.lo, tc.hi)
		}
	}
}

// TestUAArgsJitterBuffer gives both UAs of G0b the jitter buffer options,
// before the URI the caller calls.
func TestUAArgsJitterBuffer(t *testing.T) {
	tp := topology.G0b()
	caller, callee, err := uaArgs(tp, m01, setup{})
	if err != nil {
		t.Fatal(err)
	}
	g0aCaller, _ := g0a.CallerArgs(tp, m01)
	g0aCallee, _ := g0a.CalleeArgs(tp, m01)
	want := []string{"--jb-init=40", "--jb-min-pre=40", "--jb-discard=0"}
	if w := slices.Insert(slices.Clone(g0aCaller), len(g0aCaller)-1, want...); !slices.Equal(caller, w) {
		t.Errorf("caller %q, want %q", caller, w)
	}
	if w := append(slices.Clone(g0aCallee), want...); !slices.Equal(callee, w) {
		t.Errorf("callee %q, want %q", callee, w)
	}
}

// TestJBArgsSeedOracle keeps jbArgs equal to the jitter buffer settings
// of the seed oracle's g0b batch, in ms of whole frames.
func TestJBArgsSeedOracle(t *testing.T) {
	p, _, err := oracle.Load("../oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0b")
	if err != nil {
		t.Fatal(err)
	}
	m := p.BatchPjmedia(b)
	discard := map[string]int{"PJMEDIA_JB_DISCARD_NONE": 0, "PJMEDIA_JB_DISCARD_STATIC": 1, "PJMEDIA_JB_DISCARD_PROGRESSIVE": 2}
	want := []string{
		fmt.Sprintf("--jb-init=%d", m.JBInitFrames.Value*m.FrameMs.Value),
		fmt.Sprintf("--jb-min-pre=%d", m.JBMinPreFrames.Value*m.FrameMs.Value),
		fmt.Sprintf("--jb-discard=%d", discard[m.JBDiscard.Value]),
	}
	if !slices.Equal(jbArgs, want) || m.JBMaxPreFrames != p.Pjmedia.JBMaxPreFrames {
		t.Errorf("jbArgs %q, want %q from the g0b batch, which keeps the default maximum prefetch", jbArgs, want)
	}
}

// TestFormalJitterBuffer gives every UA of a formal run a jitter buffer
// that covers its netem, as started and as run.json records it, and leaves
// the buffers of other runs as they are. No buffer is over 500 ms.
func TestFormalJitterBuffer(t *testing.T) {
	formal := lab.Netem{DelayMs: 150, JitterMs: 70}
	for _, tc := range []struct {
		caseID, variant string
		purpose         runjson.Purpose
		netem           lab.Netem
		uas             int
		want            string
	}{
		{"M01", "", "formal", formal, 2, "160"},
		{"N01", "preserve", "formal", formal, 2, "160"},
		{"X01", "first", "formal", formal, 3, "160"},
		{"X01", "second", "formal", formal, 3, "160"},
		{"M15-P2", "update", "formal", formal, 2, "160"},
		{"crosstalk", "different-relay", "formal", formal, 4, "160"},
		{"M20", "stop-relay", "formal", formal, 4, "160"},
		{"M01", "", "formal", lab.Netem{DelayMs: 150, JitterMs: 20}, 2, "40"},
		{"M01", "", "formal", lab.Netem{DelayMs: 100, JitterMs: 70}, 2, "40"},
		{"M01", "", "check", formal, 2, "40"},
		{"M20", "stop-relay", "robustness", formal, 4, "40"},
	} {
		item, ok := baseline.Find("g0b", tc.caseID, tc.variant)
		if !ok {
			t.Fatalf("no item %s %s", tc.caseID, tc.variant)
		}
		it := &Item{Item: item, Purpose: tc.purpose, Netem: &tc.netem}
		d := testDeps(t, newLabFake(t))
		d.Topology.G2 = tc.purpose == "formal"
		uas, err := uaRuns(d.Topology, RunContext{RunID: testRunID, Item: it}, m01)
		if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		recorded, _, err := processes(d, m01, it, func(id string) runjson.ID { return runjson.ID(id) })
		if err != nil || len(uas) != tc.uas || len(recorded) != tc.uas {
			t.Fatalf("%+v: %d UAs, %d recorded, %v", tc, len(uas), len(recorded), err)
		}
		args := map[string][]string{}
		for _, ua := range uas {
			args["started "+ua.name] = ua.spec.Args
		}
		for _, ua := range recorded {
			args["recorded "+string(ua.Name)] = ua.Argv
		}
		// The judge's bounds on a packet's wait take the buffer to be 500 ms.
		want := []string{"--jb-max-size=500", "--jb-init=" + tc.want, "--jb-min-pre=" + tc.want, "--jb-discard=0"}
		for ua, argv := range args {
			got := slices.DeleteFunc(slices.Clone(argv), func(a string) bool {
				return !strings.HasPrefix(a, "--jb-")
			})
			if !slices.Equal(got, want) {
				t.Errorf("%+v: %s with %q, want %q", tc, ua, got, want)
			}
		}
	}
}

func TestCallArgs(t *testing.T) {
	tp := topology.G0b()
	it := &Item{Item: baseline.Item{CaseID: "crosstalk", Variant: "different-relay"}}
	beside := g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: m01.Duration}
	if got := it.calls(m01); !slices.Equal(got, []g0a.Call{m01, beside}) {
		t.Fatalf("calls %+v, want m01 and %+v", got, beside)
	}
	args, err := callArgs(tp, it, m01, setup{noAutoRec: true})
	if err != nil || len(args) != 4 {
		t.Fatalf("args %q, %v; want four UAs", args, err)
	}
	for ua, rec := range map[string]bool{"ua-a": true, "ua-b": false, "ua-c": true, "ua-d": true} {
		if got := slices.Contains(args[ua], "--auto-rec"); got != rec || !slices.ContainsFunc(args[ua], func(a string) bool { return strings.HasPrefix(a, "--id=sip:"+ua+"@") }) {
			t.Errorf("%s: argv %q, --auto-rec %v; want %v", ua, args[ua], got, rec)
		}
	}
}

func TestWrapperReads(t *testing.T) {
	_, d, _ := evidenceRun(t)
	kill := g0a.KillEnv(m01)
	if err := wrapperReads(d, nil); err != nil {
		t.Errorf("no settings: %v", err)
	}
	if err := wrapperReads(d, kill); err == nil {
		t.Error("no pjsua archive: nil, want an error")
	}
	pj := &d.Build.Images[0]
	for _, tc := range []struct {
		wrapper string
		ok      bool
	}{{"", false}, {`after "$PJSUA_PAUSE_AT_MS"`, false}, {`after "$PJSUA_KILL_AT_MS" && send KILL`, true}} {
		pj.Kind, pj.Archive, pj.ConfigDigest = "archive", "pjsua.tar", pjsuaArchive(t, d, nil, tc.wrapper)
		if err := wrapperReads(d, kill); (err == nil) != tc.ok {
			t.Errorf("wrapper %q: %v, want ok %v", tc.wrapper, err, tc.ok)
		}
	}
}

func TestUARuns(t *testing.T) {
	tp := topology.G0b()
	for _, tc := range []struct {
		item *Item
		env  map[string]string
		exit int
	}{
		{nil, nil, 0},
		{&Item{Item: baseline.Item{CaseID: "T8", Variant: "1.5s"}}, g0a.PauseEnv(m01), 0},
		{&Item{Item: baseline.Item{CaseID: "T6", Variant: "kill"}}, g0a.KillEnv(m01), 128 + 9},
	} {
		uas, err := uaRuns(tp, RunContext{RunID: testRunID, Item: tc.item}, m01)
		if err != nil || len(uas) != 2 || uas[0].name != "ua-b" || uas[1].name != "ua-a" {
			t.Fatalf("%v: %+v, %v", tc.item, uas, err)
		}
		callee, caller := uas[0], uas[1]
		stop := map[bool]uintptr{false: reflect.ValueOf(StopUA).Pointer(), true: reflect.ValueOf(g0a.WaitUAExit).Pointer()}
		if killed := tc.exit != 0; reflect.ValueOf(callee.stop).Pointer() != stop[killed] || reflect.ValueOf(caller.stop).Pointer() != stop[false] {
			t.Errorf("%v: the callee is stopped by its wrapper's kill %v, the caller by q %v; want the callee waited for %v",
				tc.item, reflect.ValueOf(callee.stop).Pointer() == stop[true], reflect.ValueOf(caller.stop).Pointer() == stop[false], killed)
		}
		// The wrapper counts the schedule from the connect, which call writes.
		if tc.env != nil {
			tc.env[g0a.ConnectFileEnv] = "/in/connect"
		}
		if !maps.Equal(callee.spec.Env, tc.env) || callee.exit != tc.exit || caller.spec.Env != nil || caller.exit != 0 ||
			callee.spec.Name != "dravoip-g0b-ua-b" || !slices.Contains(callee.spec.Args, "--auto-rec") {
			t.Errorf("%v: callee env %v, exit %d, name %s; caller env %v, exit %d; want env %v, exit %d",
				tc.item, callee.spec.Env, callee.exit, callee.spec.Name, caller.spec.Env, caller.exit, tc.env, tc.exit)
		}
	}
}

func TestUARunsTwoCalls(t *testing.T) {
	for _, v := range []string{"different-relay", "same-relay"} {
		it := &Item{Item: baseline.Item{CaseID: "crosstalk", Variant: v}, Seed: 1351}
		uas, err := uaRuns(it.Topology(topology.G0b()), RunContext{RunID: testRunID, Item: it}, m01)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		var got []string
		for _, ua := range uas {
			got = append(got, fmt.Sprintf("%s %v", ua.name, ua.after))
		}
		// 1351 % 501 ms.
		if want := []string{"ua-b 0s", "ua-d 0s", "ua-a 0s", "ua-c 349ms"}; !slices.Equal(got, want) {
			t.Errorf("%s: UAs in start order %q, want %q", v, got, want)
		}
		s, _ := runFakeItem(t, &fakeOps{}, it)
		for _, ua := range []string{"ua-c", "ua-d"} {
			if _, err := os.Stat(filepath.Join(s.Dir, ua, "in", "tone.wav")); err != nil {
				t.Errorf("%s, %s: no play file: %v", v, ua, err)
			}
		}
	}
}

// N01's caller runs in the namespace behind the NAT, at its address there,
// and calls the callee's URI as M01's does.
func TestUARunsNAT(t *testing.T) {
	it := &Item{Item: baseline.Item{CaseID: "N01", Variant: "preserve"}}
	uas, err := uaRuns(topology.G0b(), RunContext{RunID: testRunID, Item: it}, m01)
	if err != nil {
		t.Fatal(err)
	}
	callee, caller := uas[0].spec, uas[1].spec
	if uas[1].name != "ua-a" || caller.HostNetwork || caller.Netns != lab.UANatNetns || !callee.HostNetwork || callee.Netns != "" {
		t.Errorf("UAs %+v, want ua-a alone in %s", uas, lab.UANatNetns)
	}
	for _, a := range []string{"--bound-addr=10.77.1.21", "--ip-addr=10.77.1.21", "sip:ua-b@10.77.0.22"} {
		if !slices.Contains(caller.Args, a) {
			t.Errorf("ua-a's arguments %q lack %s", caller.Args, a)
		}
	}
	long, short := fmt.Sprintf("--duration=%d", int(m01.Duration.Seconds())+10), fmt.Sprintf("--duration=%d", int(m01.Duration.Seconds()))
	if !slices.Contains(caller.Args, long) || !slices.Contains(callee.Args, short) {
		t.Errorf("ua-a's arguments %q, ua-b's %q; want %s and %s, so that ua-b hangs up", caller.Args, callee.Args, long, short)
	}
	if _, err := runM01(t.Context(), &fakeOps{t: t}, testDeps(t, newLabFake(t)), RunContext{RunID: testRunID, Dir: t.TempDir(), Item: it}, m01); err == nil || !strings.Contains(err.Error(), "only on the G2 path") {
		t.Errorf("a run off the G2 path: %v, want it refused", err)
	}
}

func TestUARunsFork(t *testing.T) {
	for _, tc := range []struct {
		variant string
		want    []string
	}{
		{"first", []string{"ua-b 200", "ua-d 180", "ua-a "}},
		{"second", []string{"ua-b 180", "ua-d 200", "ua-a "}},
	} {
		it := &Item{Item: baseline.Item{CaseID: "X01", Variant: tc.variant}}
		uas, err := uaRuns(topology.G0b(), RunContext{RunID: testRunID, Item: it}, m01)
		if err != nil {
			t.Fatalf("%s: %v", tc.variant, err)
		}
		answer := func(args []string) string {
			var v string
			for _, a := range args {
				if s, ok := strings.CutPrefix(a, "--auto-answer="); ok {
					v = s
				}
			}
			return v
		}
		var got []string
		for _, ua := range uas {
			got = append(got, ua.name+" "+answer(ua.spec.Args))
			if ua.name == "ua-d" && !slices.Equal(ua.spec.Args[len(ua.spec.Args)-len(jbArgs):], jbArgs) {
				t.Errorf("%s: ua-d's arguments %q do not end with %q", tc.variant, ua.spec.Args, jbArgs)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: UAs in start order with their answer %q, want %q", tc.variant, got, tc.want)
		}
		ps, _, err := processes(testDeps(t, newLabFake(t)), m01, it, func(id string) runjson.ID { return runjson.ID(id) })
		i := slices.IndexFunc(ps, func(u runjson.UA) bool { return u.Name == "ua-d" })
		if err != nil || i < 0 || "ua-d "+answer(ps[i].Argv) != tc.want[1] {
			t.Errorf("%s: processes %+v, %v; want ua-d with %q", tc.variant, ps, err, tc.want[1])
		}
		if got, want := it.uas(m01), []string{"ua-a", "ua-b", "ua-d"}; !slices.Equal(got, want) {
			t.Errorf("%s: uas %q, want %q", tc.variant, got, want)
		}
		rc := RunContext{Item: it}
		if !slices.Contains(evidenceFiles(rc, m01, true), fileEntry{"ua-d-wav", "wav", "ua-d/out/rec.wav"}) {
			t.Errorf("%s: no evidence file of ua-d's recording", tc.variant)
		}
		s, _ := runFakeItem(t, &fakeOps{g2: true}, it)
		if _, err := os.Stat(filepath.Join(s.Dir, "ua-d", "in", "tone.wav")); err != nil {
			t.Errorf("%s: ua-d has no play file: %v", tc.variant, err)
		}
		if _, err := runM01(t.Context(), &fakeOps{t: t}, testDeps(t, newLabFake(t)), RunContext{RunID: testRunID, Dir: t.TempDir(), Item: it}, m01); err == nil || !strings.Contains(err.Error(), "only on the G2 path") {
			t.Errorf("%s: a run off the G2 path: %v, want it refused", tc.variant, err)
		}
	}
}

// M15-P2's UAs require session timers in a call of over 10 minutes, and
// differ from M01's in nothing else.
func TestUARunsTimers(t *testing.T) {
	it := &Item{Item: baseline.Item{CaseID: "M15-P2", Variant: "update"}}
	s, _ := runFakeItem(t, &fakeOps{g2: true}, it)
	c, err := g0a.ReadCall(s.Dir)
	if err != nil || c.Duration <= 10*time.Minute {
		t.Fatalf("the call: %+v, %v; want over 10 minutes", c, err)
	}
	uas, err := uaRuns(topology.G0b(), RunContext{RunID: testRunID, Item: it}, c)
	if err != nil || len(uas) != 2 {
		t.Fatalf("%+v, %v; want two UAs", uas, err)
	}
	caller, callee, _ := uaArgs(topology.G0b(), c, setup{})
	timer := []string{"--use-timer=2", "--timer-se=90", "--timer-min-se=90"}
	for i, plain := range [][]string{callee, caller} {
		j := slices.Index(plain, "--use-timer=0")
		want := slices.Concat(plain[:j], timer, plain[j+1:])
		if got := uas[i].spec.Args; !slices.Equal(got[max(0, len(got)-len(want)):], want) {
			t.Errorf("%s: arguments %q, want %q at their end", uas[i].name, got, want)
		}
	}
}

func TestItemJudged(t *testing.T) {
	for _, tc := range []struct {
		it     *Item
		callee string
		ring   string
	}{
		{nil, "ua-b", ""},
		{&Item{Item: baseline.Item{CaseID: "M01"}}, "ua-b", ""},
		{&Item{Item: baseline.Item{CaseID: "X01", Variant: "first"}}, "ua-b", "ua-d"},
		{&Item{Item: baseline.Item{CaseID: "X01", Variant: "second"}}, "ua-d", "ua-b"},
	} {
		name := "no item"
		if tc.it != nil {
			name = tc.it.CaseID + " " + tc.it.Variant
		}
		c, ring := tc.it.judged(m01)
		if want := (g0a.Call{Caller: "ua-a", Callee: tc.callee, Duration: m01.Duration}); c != want || ring != tc.ring {
			t.Errorf("%s: judged() = %+v, %q; want %+v, %q", name, c, ring, want, tc.ring)
		}
	}
}

func TestSetupOfEveryItem(t *testing.T) {
	items := baseline.Items("g0b")
	for _, id := range [][2]string{{"M04", "main"}, {"M10", "planned"}, {"M10", "sigterm"}, {"M11", ""}, {"M16", ""}, {"M17", "replaced"}, {"NG05", ""}, {"NG11", "delete-delay"}, {"NG11", "tombstone"}} {
		it, ok := baseline.Find("g0b", id[0], id[1])
		if !ok {
			t.Fatalf("no lab item %s %s", id[0], id[1])
		}
		items = append(items, it)
	}
	for _, it := range items {
		item := &Item{Item: it}
		if _, err := setupOf(item, item.Topology(topology.G0b()), m01); err != nil {
			t.Errorf("%s %s: %v", it.CaseID, it.Variant, err)
		}
	}
}
