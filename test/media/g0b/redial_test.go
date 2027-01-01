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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestPlaceApart(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	first := pick{"a1", "relay-1", t0}
	for _, tc := range []struct {
		name  string
		picks []string
		every time.Duration
		want  string // in the error
	}{
		{"other relay at once", []string{"relay-2"}, time.Second, ""},
		{"third try", []string{"relay-1", "relay-1", "relay-2"}, time.Second, ""},
		{"tenth try", append(slices.Repeat([]string{"relay-1"}, 9), "relay-2"), 8 * time.Second, ""},
		{"never", slices.Repeat([]string{"relay-1"}, 11), 8 * time.Second, "try 11 came 1m28s after the first call, over 1m25s"},
		{"late", []string{"relay-1", "relay-2"}, 43 * time.Second, "over 1m25s"},
	} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "lab"), 0o755); err != nil {
			t.Fatal(err)
		}
		var tries []pick
		var dropped []int
		kept, err := placeApart(dir, first, false, func(last string) (pick, error) {
			n := len(tries)
			if n > 0 && last != tries[n-1].CallID {
				t.Errorf("%s: try %d replaces %q, want %q", tc.name, n+1, last, tries[n-1].CallID)
			}
			tries = append(tries, pick{fmt.Sprintf("c%d", n+1), tc.picks[n], t0.Add(time.Duration(n+1) * tc.every)})
			return tries[n], nil
		}, func(n int) error { dropped = append(dropped, n); return nil })
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if len(tries) != len(tc.picks) || len(dropped) != len(tries)-1 {
			t.Errorf("%s: %d tries, given up %v; want %d and all but the last", tc.name, len(tries), dropped, len(tc.picks))
		}
		var got secondCall
		b, rerr := os.ReadFile(filepath.Join(dir, secondCallFile))
		if err := errors.Join(rerr, json.Unmarshal(b, &got)); err != nil || got.First != first || !slices.Equal(got.Tries, tries) || !slices.Equal(kept.Tries, tries) {
			t.Errorf("%s: recorded %+v, %v, returned %+v; want %v", tc.name, got, err, kept, tries)
		}
	}
}

func TestUnprepared(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	try := func(relay string, after time.Duration) pick { return pick{"c", relay, t0.Add(after)} }
	for _, tc := range []struct {
		name, variant string
		tries         []pick
		tag           string // of the answer to the last
		want          string // in the reason, none for no verdict
	}{
		{"same relay", "stop-relay", []pick{try("relay-1", time.Second), try("relay-1", 86*time.Second)}, "", "try 2 came 1m26s after"},
		{"late", "stop-relay", []pick{try("relay-1", time.Second), try("relay-2", 86*time.Second)}, "", "try 2 came 1m26s after"},
		{"answered", "stop-relay", []pick{try("relay-1", time.Second), try("relay-2", 9*time.Second)}, "d", ""},
		{"ended before the answer", "stop-relay", []pick{try("relay-1", time.Second), try("relay-2", 9*time.Second)}, "", "ended after try 2 of the second call, before it was answered"},
		{"ended between tries", "stop-relay", []pick{try("relay-1", time.Second)}, "", "ended after try 1 of the second call"},
		{"no tries", "stop-relay", nil, "", ""},
		{"port-block", "port-block", []pick{try("relay-1", time.Second)}, "", ""},
		{"never offered to the draining relay", "sigterm", slices.Repeat([]pick{try("relay-2", 51*time.Second)}, 8), "", "none of the second call's 8 tries was offered to relay-1"},
		{"refused by both relays", "sigterm", []pick{try("relay-1", time.Second)}, "", "ended after try 1 of the second call"},
	} {
		dir := t.TempDir()
		r := runjson.Run{CaseID: "M20", Variant: runjson.Variant(tc.variant)}
		if tc.variant == "sigterm" {
			r.CaseID = "M10"
		}
		b, err := json.Marshal(secondCall{First: pick{"a", "relay-1", t0}, Same: r.CaseID == "M10", Tries: tc.tries, ToTag: tc.tag})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, secondCallFile), string(b))
		v := Unprepared(dir, r)
		if (v == nil) != (tc.want == "") || v != nil && (v.Value != "INVALID" || !strings.Contains(string(v.Reasons[0]), tc.want)) {
			t.Errorf("%s: %+v, want %q", tc.name, v, tc.want)
		}
	}
	if v := Unprepared(t.TempDir(), runjson.Run{CaseID: "M20", Variant: "stop-relay"}); v != nil {
		t.Errorf("without a record: %+v", v)
	}
}

// ua-a places its call until Kamailio picks relay-1. Each other try
// connects, ends with ua-a's BYE and leaves the run's captures.
func TestPlaceFirst(t *testing.T) {
	gt := g2Topology()
	ua := func(name string) netip.AddrPort {
		u, err := gt.UA(name)
		if err != nil {
			t.Fatal(err)
		}
		return netip.AddrPortFrom(u.IP, gt.SIPPort)
	}
	kam := netip.AddrPortFrom(gt.Kamailio.IP, gt.SIPPort)
	request := func(src, dst netip.AddrPort, method, id string, cseq int) capture.UDP {
		return capture.UDP{Src: src, Dst: dst, Payload: fmt.Appendf(nil, "%s sip:x@x SIP/2.0\r\nFrom: <sip:ua-a@x>;tag=f\r\nTo: <sip:x@x>\r\nCall-ID: %s\r\nCSeq: %d %s\r\nContent-Length: 0\r\n\r\n",
			method, id, cseq, strings.Replace(method, "ACK", "INVITE", 1))}
	}
	errRedo := errors.New("no capture")
	for _, tc := range []struct {
		name   string
		picks  []string
		noACK  bool  // the call never connects
		over   bool  // relay-1 does not answer, and relay-2 takes the call
		drains bool  // the run is M10's
		redo   error // of new captures
		ended  int   // tries ended
		redone int   // captures set aside
		want   error
		say    string // in the error
	}{
		{name: "at once", picks: []string{"relay-1"}},
		{name: "third try", picks: []string{"relay-2", "relay-2", "relay-1"}, ended: 2, redone: 2},
		{name: "fails over on the second try", picks: []string{"relay-2", "relay-1"}, over: true, ended: 1, redone: 1},
		{name: "never", picks: slices.Repeat([]string{"relay-2"}, redials), ended: 8, redone: 7,
			want: errOtherRelay, say: "relay-1: Kamailio picked relay-2 in each of 8"},
		{name: "no new captures", picks: []string{"relay-2"}, redo: errRedo, ended: 1, redone: 1, want: errRedo, say: "after try 1"},
		{name: "no new captures for M10", picks: []string{"relay-2"}, drains: true, redo: errRedo, ended: 1, redone: 1, want: errRedo, say: "after try 1"},
		{name: "not connected", picks: []string{"relay-2"}, noACK: true, say: "got no ACK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "M20", Variant: "port-block"}}}
			if tc.over {
				rc.Item = &Item{Item: baseline.Item{CaseID: "M16"}}
			}
			if tc.drains {
				rc.Item = &Item{Item: baseline.Item{CaseID: "M10", Variant: "planned"}}
			}
			pcap := filepath.Join(rc.Dir, "capture", "bridge.pcap")
			if err := errors.Join(os.Mkdir(filepath.Join(rc.Dir, "capture"), 0o755), os.Mkdir(filepath.Join(rc.Dir, "lab"), 0o755)); err != nil {
				t.Fatal(err)
			}
			var did []string
			var udps []capture.UDP
			n := 0
			id := func() string { return fmt.Sprintf("a%d", n) }
			f := newLabFake(t)
			f.fs = newFSVMs(t)
			outOf := func(ua string) string {
				vm, err := testDeps(t, f).Lab.HostOf(ua)
				if err != nil {
					t.Fatal(err)
				}
				return f.fs.local(vm.Mgmt.String(), path.Join(RunsDir, testRunID, ua, "out"))
			}
			start := func(u uaRun) error {
				did = append(did, "start "+u.name)
				if u.name != "ua-a" {
					return os.WriteFile(filepath.Join(outOf(u.name), "pjsua.log"), fmt.Appendf(nil, "a%d", n+1), 0o644)
				}
				n++
				if err := os.WriteFile(filepath.Join(outOf(u.name), "pjsua.log"), []byte(id()), 0o644); err != nil {
					return err
				}
				i := slices.IndexFunc(gt.Relays, func(r topology.Relay) bool { return r.Name == tc.picks[n-1] })
				offer := offered(t, gt, "ua-a", id(), gt.Relays[i])
				if tc.over && tc.picks[n-1] == "relay-1" {
					offer = append(offer[:2], offered(t, gt, "ua-a", id(), gt.Relays[1-i])[1:]...)
				}
				udps = append(udps, offer...)
				udps = append(udps, request(kam, ua("ua-b"), "INVITE", id(), 1), response(t, gt, "ua-a", id(), "200 OK", "b"))
				if !tc.noACK {
					udps = append(udps, request(ua("ua-a"), kam, "ACK", id(), 1), request(kam, ua("ua-b"), "ACK", id(), 1))
				}
				pcaptest.WriteUDP(t, pcap, udps)
				return nil
			}
			f.answer = func(_ string, argv []string) (string, error, bool) {
				return "", nil, strings.Contains(strings.Join(argv, " "), "podman")
			}
			d := testDeps(t, f)
			d.Topology, d.G2 = gt, true
			uas, err := uaRuns(gt, rc, m01)
			if err != nil {
				t.Fatal(err)
			}
			for i, u := range uas {
				if err := os.MkdirAll(outOf(u.name), 0o755); err != nil {
					t.Fatal(err)
				}
				uas[i].stop = func(context.Context, *containers.Runtime, string) (int, error) {
					did = append(did, "stop "+u.name)
					if u.name == "ua-a" {
						bye := response(t, gt, "ua-a", id(), "200 OK", "b")
						bye.Payload = bytes.Replace(bye.Payload, []byte("1 INVITE"), []byte("2 BYE"), 1)
						udps = append(udps, request(ua("ua-a"), kam, "BYE", id(), 2), bye)
						pcaptest.WriteUDP(t, pcap, udps)
					}
					return 0, nil
				}
			}
			first, last := make(chan struct{}), make(chan struct{})
			if tc.noACK {
				close(first)
			}
			redo := func(_ context.Context, try int) (<-chan struct{}, error) {
				did = append(did, fmt.Sprintf("redo %d", try))
				udps = nil
				return last, errors.Join(tc.redo, os.Remove(pcap))
			}
			ended, err := (labOps{d}).placeByPick(t.Context(), rc, m01, uas, start, redo, first)
			if (err == nil) != (tc.say == "") || tc.want != nil && !errors.Is(err, tc.want) || err != nil && !strings.Contains(err.Error(), tc.say) {
				t.Fatalf("placeByPick: %v, want %v with %q", err, tc.want, tc.say)
			}
			var want []string
			for i := range tc.picks {
				want = append(want, "start ua-b", "start ua-a")
				if i < tc.ended {
					want = append(want, "stop ua-a", "stop ua-b")
				}
				if i < tc.redone {
					want = append(want, fmt.Sprintf("redo %d", i+1))
				}
			}
			if !slices.Equal(did, want) {
				t.Errorf("the run did %q, want %q", did, want)
			}
			for i := range tc.ended {
				for _, ua := range []string{"ua-a", "ua-b"} {
					log := filepath.Join(rc.Dir, ua, fmt.Sprintf("out-%d", i+1), "pjsua.log")
					if b, err := os.ReadFile(log); err != nil || string(b) != fmt.Sprintf("a%d", i+1) {
						t.Errorf("%s = %q, %v; want the log of try %d", log, b, err, i+1)
					}
				}
			}
			var kept []pick
			b, err := os.ReadFile(filepath.Join(rc.Dir, firstCallFile))
			if err := errors.Join(err, json.Unmarshal(b, &kept)); err != nil || len(kept) != len(tc.picks) {
				t.Fatalf("kept %+v, %v; want %d tries", kept, err, len(tc.picks))
			}
			for i, p := range kept {
				if p.CallID != fmt.Sprintf("a%d", i+1) || p.Relay != tc.picks[i] {
					t.Errorf("kept try %d as %+v, want a%d by %s", i+1, p, i+1, tc.picks[i])
				}
			}
			files, err := listFiles(rc.Dir, evidenceFiles(rc, m01, true))
			if err != nil || !slices.ContainsFunc(files, func(f runjson.File) bool { return f.ID == "lab-first-call-json" }) {
				t.Errorf("run.json names %+v, %v; want the tries' record", files, err)
			}
			if aside := (fileEntry{"tap-lm-ua-1-pcap-7", "pcap", "capture-7/tap-lm-ua-1.pcap"}); !slices.Contains(evidenceFiles(rc, m01, true), aside) {
				t.Errorf("run.json cannot name %+v", aside)
			}
			if tc.say != "" {
				return
			}
			var end <-chan struct{} = first
			if tc.redone > 0 {
				end = last
			}
			if ended != end {
				t.Errorf("after %+v the run waits for another capture's end than the last one's", kept)
			}
		})
	}
}

// On the G2 path M20's cuts, a call that fails over, NG11's and M10's call A
// need the relay that they have in G0b, and only stop-relay, different-relay
// and M10 a second relay.
func TestPinnedAndApart(t *testing.T) {
	for _, tc := range []struct {
		id, variant         string
		pinned, over, apart bool
	}{
		{"M20", "port-block", true, false, false}, {"M20", "stop-relay", true, false, true}, {"M20", "wrong-advertised-ip", false, false, false},
		{"crosstalk", "different-relay", false, false, true}, {"crosstalk", "same-relay", false, false, false}, {"M01", "", false, false, false}, {"X01", "first", false, false, false},
		{"M16", "", true, true, false}, {"M10", "planned", true, false, true}, {"M11", "", true, true, false},
		{"NG11", "delete-delay", true, false, false}, {"NG11", "tombstone", true, true, false},
	} {
		it := &Item{Item: baseline.Item{CaseID: tc.id, Variant: tc.variant}}
		if it.pinned() != tc.pinned || it.failsOver() != tc.over || it.apart() != tc.apart {
			t.Errorf("%s %s: pinned %t, fails over %t, apart %t, want %t, %t, %t", tc.id, tc.variant, it.pinned(), it.failsOver(), it.apart(), tc.pinned, tc.over, tc.apart)
		}
	}
	// M10's second call is shorter than its first.
	if got := (&Item{Item: baseline.Item{CaseID: "M10", Variant: "planned"}}).calls(g0a.Call{Duration: time.Minute}); len(got) != 2 || got[1].Duration != 20*time.Second {
		t.Errorf("M10's calls %+v, want a second one of 20 s", got)
	}
	if it := (*Item)(nil); it.pinned() || it.apart() {
		t.Error("the smoke M01 pins its call or needs two relays")
	}
}

// A try that a run gives up leaves its captures in a directory of its own,
// each stopped before the next starts.
func TestRecapture(t *testing.T) {
	rulesLoaded(t)
	o := &fakeOps{t: t, g2: true, redos: 2}
	it := &Item{Item: baseline.Item{CaseID: "M20", Variant: "port-block"}, Purpose: "check"}
	s, _ := runFakeItem(t, o, it)
	if len(s.Execution) > 0 || len(s.Gates.NotStarted) > 0 {
		t.Errorf("execution %q, not started %q", s.Execution, s.Gates.NotStarted)
	}
	var caps []string
	for _, step := range o.steps {
		if strings.HasSuffix(step, "Captures") {
			caps = append(caps, step)
		}
	}
	if want := []string{"startCaptures", "stopCaptures", "startCaptures", "stopCaptures", "startCaptures", "stopCaptures"}; !slices.Equal(caps, want) {
		t.Errorf("the captures: %q, want %q", caps, want)
	}
	tails := 0
	for _, d := range o.slept {
		if d == captureTail(true) {
			tails++
		}
	}
	if tails != 3 {
		t.Errorf("%d of 3 captures ran on after their call: slept %v", tails, o.slept)
	}
	for _, d := range []string{"capture", "capture-1", "capture-2"} {
		if _, err := os.Stat(filepath.Join(s.Dir, d)); err != nil {
			t.Error(err)
		}
	}
}

// A run whose call never got its relay did not start: there is no call to
// judge.
func TestOtherRelay(t *testing.T) {
	rulesLoaded(t)
	o := &fakeOps{t: t, g2: true, fail: map[string]error{"call": errOtherRelay}}
	s, _ := runFakeItem(t, o, &Item{Item: baseline.Item{CaseID: "M20", Variant: "port-block"}, Purpose: "check"})
	if len(s.Gates.NotStarted) != 1 || !strings.Contains(s.Gates.NotStarted[0], errOtherRelay.Error()) || slices.Contains(o.steps, "pull") {
		t.Errorf("not started %q after steps %q; want the relay alone and no pull", s.Gates.NotStarted, o.steps)
	}
}

// ua-c places its call until Kamailio picks relay-2 for it, and only then
// is ua-d, which rings for each try, told to answer. Each try has its own
// UAs and output. In M10 it does so once the driver is ready, until the call
// is first offered to relay-1, whose refusal gives it to relay-2, and starts a
// try every 10 s.
func TestStartApart(t *testing.T) {
	for _, tc := range []struct {
		name, variant string
		picks         []string
	}{
		{"M20", "stop-relay", []string{"relay-1", "relay-1", "relay-2"}},
		{"M10", "sigterm", []string{"relay-2", "relay-2", "relay-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) { testStartApart(t, tc.name, tc.variant, tc.picks) })
	}
}

func testStartApart(t *testing.T, id, variant string, picks []string) {
	gt := g2Topology()
	relay := map[string]topology.Relay{}
	for _, r := range gt.Relays {
		relay[r.Name] = r
	}
	rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: id, Variant: variant}, Ready: filepath.Join(t.TempDir(), "ready")}}
	pcap := filepath.Join(rc.Dir, "capture", "bridge.pcap")
	if err := errors.Join(os.Mkdir(filepath.Join(rc.Dir, "capture"), 0o755), os.Mkdir(filepath.Join(rc.Dir, "lab"), 0o755)); err != nil {
		t.Fatal(err)
	}
	var did []string // what the UAs were told, in order
	var udps []capture.UDP
	var later []capture.UDP // sent after what udps has
	shown := 0              // how many of udps the capture shows
	try := func() string { return fmt.Sprintf("ua-c-%d", strings.Count(strings.Join(did, " "), "start ua-c")) }
	f := newLabFake(t)
	f.fs = newFSVMs(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		cmd := strings.Join(argv, " ")
		if strings.Contains(cmd, "dravoip-g0b-ua-d") && strings.Contains(cmd, `a\n200\n`) {
			did = append(did, "answer ua-d")
			if shown < len(udps) {
				t.Error("ua-d was told to answer before the capture showed who took the call")
			}
			udps = append(udps, response(t, gt, "ua-c", try(), "200 OK", "d1"))
		}
		return "", nil, strings.Contains(cmd, "podman")
	}
	d := testDeps(t, f)
	d.Topology, d.G2 = gt, true
	// The capture shows a message only a little after it was sent.
	now, started := time.Unix(0, 0), []time.Time{}
	d.Now = func() time.Time { return now }
	d.Sleep = func(_ context.Context, dur time.Duration) error {
		now = now.Add(dur)
		pcaptest.WriteUDP(t, pcap, udps)
		shown = len(udps)
		udps, later = append(udps, later...), nil
		if _, err := os.Stat(rc.Item.Ready); err == nil || !rc.Item.drains() {
			return nil
		}
		did = append(did, "ready")
		return os.WriteFile(rc.Item.Ready, nil, 0o644)
	}
	out := map[string]string{}
	for _, ua := range []string{"ua-c", "ua-d"} {
		vm, err := d.Lab.HostOf(ua)
		if err != nil {
			t.Fatal(err)
		}
		out[ua] = f.fs.local(vm.Mgmt.String(), path.Join(RunsDir, testRunID, ua, "out"))
		if err := os.MkdirAll(out[ua], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	start := func(ua uaRun) error {
		did = append(did, "start "+ua.name)
		pcaptest.WriteUDP(t, pcap, udps)
		if ua.name == "ua-c" {
			started = append(started, now)
			to := picks[strings.Count(strings.Join(did, " "), "start ua-c")-1]
			offer := offered(t, gt, ua.name, try(), relay[to])
			if rc.Item.drains() && to == "relay-1" {
				offer, later = offer[:2], offered(t, gt, ua.name, try(), relay["relay-2"])[1:]
			}
			udps = append(udps, offer...)
		}
		dir := out[ua.name]
		if dir == "" {
			return nil
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
			t.Errorf("%s starts with %v in its output, %v", ua.name, left, err)
		}
		return os.WriteFile(filepath.Join(dir, strings.Replace(try(), "ua-c", ua.name, 1)), nil, 0o644)
	}
	uas, err := uaRuns(gt, rc, m01)
	if err != nil {
		t.Fatal(err)
	}
	for i, ua := range uas {
		uas[i].stop = func(context.Context, *containers.Runtime, string) (int, error) {
			did = append(did, "stop "+ua.name)
			now = now.Add(3 * time.Second)
			return 0, nil
		}
	}
	first := pick{CallID: "ua-a-1", Relay: "relay-1", At: time.Now()}
	if err := (labOps{d}).startApart(t.Context(), rc, rc.Item.calls(m01), first, uas[1], uas[3], pcap, start); err != nil {
		t.Fatal(err)
	}
	giveUp := []string{"start ua-d", "start ua-c", "stop ua-c", "stop ua-d"}
	want := slices.Concat(giveUp, giveUp, giveUp[:2], []string{"answer ua-d"})
	if rc.Item.drains() {
		want = slices.Insert(want, 0, "ready")
	}
	if !slices.Equal(did, want) {
		t.Errorf("the UAs did %q, want %q", did, want)
	}
	for n, at := range started {
		if after := at.Sub(started[0]); rc.Item.drains() && after != time.Duration(n)*10*time.Second {
			t.Errorf("try %d started %v after the first", n+1, after)
		}
	}
	for file, want := range map[string]string{out["ua-c"] + "-1": "ua-c-1", out["ua-c"] + "-2": "ua-c-2", out["ua-c"]: "ua-c-3"} {
		if _, err := os.Stat(filepath.Join(file, want)); err != nil {
			t.Errorf("the output of %s: %v", want, err)
		}
	}
	var got secondCall
	b, err := os.ReadFile(filepath.Join(rc.Dir, secondCallFile))
	if err = errors.Join(err, json.Unmarshal(b, &got)); err != nil || len(got.Tries) != 3 || got.First.CallID != "ua-a-1" || got.Tries[2].Relay != picks[2] || got.Tries[2].CallID != "ua-c-3" || got.ToTag != "d1" {
		t.Errorf("recorded %+v, %v", got, err)
	}
	for _, ua := range []string{"ua-c", "ua-d"} {
		if n := len(f.called("rm -f dravoip-g0b-" + ua)); n != 2 {
			t.Errorf("%s's container removed %d times, want 2", ua, n)
		}
	}
}

// A driver that never gets ready ends the run before the call that waits for
// it.
func TestDriverNotReady(t *testing.T) {
	o := labOps{testDeps(t, newLabFake(t))}
	o.d.Topology = g2Topology()
	start := func(uaRun) error { t.Error("a UA started"); return nil }
	for _, it := range []baseline.Item{{CaseID: "M10", Variant: "planned"}, {CaseID: "M11"}} {
		rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: it, Ready: filepath.Join(t.TempDir(), "ready")}}
		var err error
		if it.CaseID == "M10" {
			err = o.startApart(t.Context(), rc, rc.Item.calls(m01), pick{}, uaRun{}, uaRun{}, "", start)
		} else {
			_, _, err = o.placeFirst(t.Context(), rc, m01, uaRun{}, uaRun{}, start, nil, nil)
		}
		if err == nil || !strings.Contains(err.Error(), "within 2m0s") {
			t.Errorf("%s: %v", it.CaseID, err)
		}
		if _, err := os.Stat(rc.Item.Ready + ".wait"); err != nil {
			t.Errorf("%s did not tell its driver that it waits: %v", it.CaseID, err)
		}
	}
}

// crosstalk different-relay takes the relay that Kamailio picks for ua-a's
// call, whichever it is, and has ua-d answer once ua-c's call has another.
func TestPlaceDifferentRelay(t *testing.T) {
	gt := g2Topology()
	for i, first := range gt.Relays {
		rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "crosstalk", Variant: "different-relay"}}}
		if err := errors.Join(os.Mkdir(filepath.Join(rc.Dir, "capture"), 0o755), os.Mkdir(filepath.Join(rc.Dir, "lab"), 0o755)); err != nil {
			t.Fatal(err)
		}
		pcap := filepath.Join(rc.Dir, "capture", "bridge.pcap")
		var udps []capture.UDP
		var did []string
		f := newLabFake(t)
		f.answer = func(_ string, argv []string) (string, error, bool) {
			cmd := strings.Join(argv, " ")
			if strings.Contains(cmd, "dravoip-g0b-ua-d") && strings.Contains(cmd, `a\n200\n`) {
				did = append(did, "answer ua-d")
				udps = append(udps, response(t, gt, "ua-c", "ua-c", "200 OK", "d1"))
			}
			return "", nil, strings.Contains(cmd, "podman")
		}
		d := testDeps(t, f)
		d.Topology, d.G2 = gt, true
		d.Sleep = func(context.Context, time.Duration) error { pcaptest.WriteUDP(t, pcap, udps); return nil }
		relay := map[string]topology.Relay{"ua-a": first, "ua-c": gt.Relays[1-i]}
		start := func(ua uaRun) error {
			did = append(did, "start "+ua.name)
			if r, ok := relay[ua.name]; ok {
				udps = append(udps, offered(t, gt, ua.name, ua.name, r)...)
			}
			pcaptest.WriteUDP(t, pcap, udps)
			return nil
		}
		uas, err := uaRuns(gt, rc, m01)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (labOps{d}).placeByPick(t.Context(), rc, m01, uas, start, nil, nil); err != nil {
			t.Fatal(err)
		}
		if want := []string{"start ua-b", "start ua-a", "start ua-d", "start ua-c", "answer ua-d"}; !slices.Equal(did, want) {
			t.Errorf("first by %s: the UAs did %q, want %q", first.Name, did, want)
		}
		if s, err := readSecondCall(rc.Dir); err != nil || s.First.Relay != first.Name || len(s.Tries) != 1 || s.Tries[0].Relay != relay["ua-c"].Name || s.ToTag != "d1" {
			t.Errorf("first by %s: recorded %+v, %v", first.Name, s, err)
		}
	}
}

// On the G2 path call places different-relay's calls by Kamailio's pick,
// which starts both UAs of ua-a's call first. same-relay starts all UAs in
// turn and stops at the first that fails, as each does here. A call that
// fails over is placed by the pick too.
func TestCallPlacesByPick(t *testing.T) {
	errUA := errors.New("the UA does not start")
	for it, want := range map[[2]string]int{{"crosstalk", "different-relay"}: 2, {"crosstalk", "same-relay"}: 1, {"M16"}: 2} {
		d := testDeps(t, newLabFake(t))
		d.Topology, d.G2 = g2Topology(), true
		starts := 0
		d.Sleep = func(context.Context, time.Duration) error { starts++; return errUA }
		rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: it[0], Variant: it[1]}}}
		if _, err := (labOps{d}).call(t.Context(), rc, m01, nil, nil); !errors.Is(err, errUA) || starts != want {
			t.Errorf("%q: %d UAs started, %v; want %d and %v", it, starts, err, want, errUA)
		}
	}
}

// apartLab is a fake lab of the G2 path for run rc, whose bridge capture has
// both calls of its item: the first through relays[0], connected at 1 s, and
// the other through relays[1], at 21 s.
func apartLab(t *testing.T, rc RunContext, relays ...topology.Relay) (Deps, *labFake) {
	t.Helper()
	old := pushTool
	pushTool = func(context.Context, Deps, string, lab.VM, string, string) error { return nil }
	t.Cleanup(func() { pushTool = old })
	gt := g2Topology()
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		cmd := strings.Join(argv, " ")
		switch {
		case strings.Contains(cmd, "container inspect"):
			return strings.TrimPrefix(cfgRelay, "sha256:") + "\n", nil, true
		case strings.Contains(cmd, "/task/*/stat"):
			return statLine(1, "pjsua", 20, 1), nil, true
		}
		return "", nil, strings.Contains(cmd, "podman") || argv[0] == "rm"
	}
	d := testDeps(t, f)
	d.Topology, d.G2 = gt, true
	d.Build.Images = []lab.ImageRef{{Ref: g0a.PjsuaImage, ConfigDigest: cfgRelay}}
	if err := errors.Join(os.Mkdir(filepath.Join(rc.Dir, "capture"), 0o755), os.Mkdir(filepath.Join(rc.Dir, "lab"), 0o755)); err != nil {
		t.Fatal(err)
	}
	var udps []capture.UDP
	for i, c := range rc.Item.calls(m01) {
		call := append(offered(t, gt, c.Caller, c.Caller, relays[i]), response(t, gt, c.Caller, c.Caller, "200 OK", "d1"))
		callee, err := gt.UA(c.Callee)
		if err != nil {
			t.Fatal(err)
		}
		toCallee := call[0]
		toCallee.Src, toCallee.Dst = toCallee.Dst, netip.AddrPortFrom(callee.IP, gt.SIPPort)
		ack := toCallee
		ack.Payload = bytes.ReplaceAll(ack.Payload, []byte("INVITE"), []byte("ACK"))
		for _, u := range append(call, toCallee, ack) {
			u.At = d.Now().Add(time.Duration(1+20*i) * time.Second)
			udps = append(udps, u)
		}
	}
	pcaptest.WriteUDP(t, filepath.Join(rc.Dir, "capture", "bridge.pcap"), udps)
	return d, f
}

// On the G2 path different-relay queries the relays QueryAfter after its
// second call connected, however long its tries took.
func TestQueryCountsFromSecondCall(t *testing.T) {
	rc := RunContext{RunID: testRunID, Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "crosstalk", Variant: "different-relay", Query: true}, Purpose: "check"}}
	d, _ := apartLab(t, rc, g2Topology().Relays...)
	errQuery := errors.New("the query is due")
	var due time.Duration
	ctx, cancel := context.WithCancel(t.Context()) // or call waits for the calls' ends
	defer cancel()
	d.Sleep = func(_ context.Context, after time.Duration) error {
		if after < g0a.QueryAfter {
			return nil
		}
		due = after
		cancel()
		return errQuery
	}
	if _, err := (labOps{d}).call(ctx, rc, m01, nil, nil); !errors.Is(err, errQuery) || due != 21*time.Second+g0a.QueryAfter {
		t.Errorf("the query is due %v after the start, %v; want %v after the second call's connect at 21s", due, err, g0a.QueryAfter)
	}
}

// The calls of an item that is apart last redialExtra longer on the G2 path.
func TestApartCallLength(t *testing.T) {
	for _, tc := range []struct {
		variant string
		g2      bool
		want    time.Duration
	}{
		{"different-relay", true, 20*time.Second + redialExtra},
		{"different-relay", false, 20 * time.Second},
		{"same-relay", true, 20 * time.Second},
	} {
		o := &fakeOps{g2: tc.g2}
		runFakeItem(t, o, &Item{Item: baseline.Item{CaseID: "crosstalk", Variant: tc.variant}, Purpose: "check"})
		if o.callLen != tc.want {
			t.Errorf("%s, G2 %t: a call of %v, want %v", tc.variant, tc.g2, o.callLen, tc.want)
		}
	}
}

// Only on the G2 path is the callee of a second call that needs its own
// relay told to ring.
func TestRingingCallee(t *testing.T) {
	for _, it := range []baseline.Item{{CaseID: "M20", Variant: "stop-relay"}, {CaseID: "crosstalk", Variant: "different-relay"}} {
		for _, g2 := range []bool{false, true} {
			gt := topology.G0b()
			gt.G2 = g2
			args, err := callArgs(gt, &Item{Item: it}, m01, setup{})
			if err != nil {
				t.Fatal(err)
			}
			for ua, want := range map[string]bool{"ua-b": true, "ua-d": !g2} {
				if slices.Contains(args[ua], "--auto-answer=200") != want || slices.Contains(args[ua], "--auto-answer=180") == want {
					t.Errorf("%s %s, G2 %t: %s gets %q", it.CaseID, it.Variant, g2, ua, args[ua])
				}
			}
		}
	}
}

func TestSecondCallJudgment(t *testing.T) {
	gt := g2Topology()
	set1, set2 := gt.Relays[1], gt.Relays[0]
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	stop := t0.Add(20 * time.Second)
	ended := []string{"487 Request Terminated", "200 OK"}
	for _, tc := range []struct {
		name  string
		last  topology.Relay
		at    time.Duration // of the last try
		tries []string      // recorded, none for no record
		stop  *time.Time
		ends  []string // of c1 and c2 at ua-c
		tag   string   // added to the recorded To tag there
		want  string   // in the reason of a void
		item  string   // stop-relay when empty; M10 planned has relay-1 refuse c2
	}{
		{"holds", set2, 12 * time.Second, []string{"c1", "c2"}, &stop, ended, "", "", ""},
		{"same relay", set1, 12 * time.Second, []string{"c1", "c2"}, &stop, ended, "", "both calls went through relay-1", ""},
		{"placed after the stop", set2, 21 * time.Second, []string{"c1", "c2"}, &stop, ended, "", "not before the stop", ""},
		{"a try not recorded", set2, 12 * time.Second, []string{"c2"}, &stop, ended, "", "the bridge saw", ""},
		{"a try not captured", set2, 12 * time.Second, []string{"c1", "c0", "c2"}, &stop, ended, "", "the bridge saw", ""},
		{"a given-up try answered", set2, 12 * time.Second, []string{"c1", "c2"}, &stop, []string{"200 OK", "200 OK"}, "", "try 1, c1, was given up but not refused", ""},
		{"a given-up try left open", set2, 12 * time.Second, []string{"c1", "c2"}, &stop, []string{"180 Ringing", "200 OK"}, "", "try 1, c1, was given up but not refused", ""},
		{"not answered", set2, 12 * time.Second, []string{"c1", "c2"}, &stop, []string{"487 Request Terminated", "180 Ringing"}, "", "was not answered under the To tag", ""},
		{"refused", set2, 12 * time.Second, []string{"c1", "c2"}, &stop, []string{"487 Request Terminated", "486 Busy Here"}, "", "was not answered under the To tag", ""},
		{"another answer", set2, 12 * time.Second, []string{"c1", "c2"}, &stop, ended, "2", "was not answered under the To tag", ""},
		{"no record", set2, 12 * time.Second, nil, &stop, ended, "", "the tries of the second call", ""},
		{"no stop", set2, 12 * time.Second, []string{"c1", "c2"}, nil, ended, "", "no time", ""},
		{"no stop, different-relay", set2, 12 * time.Second, []string{"c1", "c2"}, nil, ended, "", "", "different-relay"},
		{"no offers", set2, 12 * time.Second, []string{"c1", "c2"}, &stop, ended, "", "an offer of call a1; no relay", ""},
		{"drained", set2, 12 * time.Second, []string{"c1", "c2"}, nil, ended, "", "", "M10 planned"},
		{"drained, never offered to relay-1", set2, 12 * time.Second, []string{"c1", "c2"}, nil, ended, "", "offered to relay-2 first, not to relay-1", "M10 not offered"},
	} {
		dir := t.TempDir()
		var udps []capture.UDP
		for _, o := range []struct {
			ua, id string
			relay  topology.Relay
			after  time.Duration
		}{{"ua-a", "a1", set1, 0}, {"ua-c", "c1", set1, 5 * time.Second}, {"ua-c", "c2", tc.last, tc.at}} {
			offer := offered(t, gt, o.ua, o.id, o.relay)
			if tc.item == "M10 planned" && o.id == "c2" {
				offer = append(offered(t, gt, o.ua, o.id, set1)[:2], offer[1:]...)
			}
			for _, u := range offer {
				u.At = t0.Add(o.after)
				udps = append(udps, u)
			}
		}
		if tc.name == "no offers" {
			udps = slices.DeleteFunc(udps, func(u capture.UDP) bool { return strings.Contains(string(u.Payload), "5:offer") })
		}
		for i, status := range tc.ends {
			udps = append(udps, response(t, gt, "ua-c", fmt.Sprintf("c%d", i+1), status, "d"+tc.tag))
		}
		top, err := json.Marshal(gt)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, topologyFile), string(top))
		writeFile(t, filepath.Join(dir, g0a.CallFile), `{"caller":"ua-a","callee":"ua-b","duration":"20s"}`)
		writeFile(t, filepath.Join(dir, "capture", "bridge.pcap"), "")
		pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
		if tc.tries != nil {
			s := secondCall{ToTag: "d"}
			for _, id := range tc.tries {
				s.Tries = append(s.Tries, pick{CallID: id})
			}
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, secondCallFile), string(b))
		}
		r := runjson.Run{CaseID: "M20", Variant: "stop-relay", Injections: []runjson.Injection{{ID: g0a.StopID, EMinMain: tc.stop}}}
		if tc.item != "" {
			r = runjson.Run{CaseID: "crosstalk", Variant: runjson.Variant(tc.item), End: t0.Add(time.Minute)}
		}
		if strings.HasPrefix(tc.item, "M10") {
			r.CaseID, r.Variant = "M10", "planned"
		}
		j := secondCallJudgment(dir, r)
		if tc.want == "" && j.Result != "holds" || tc.want != "" && (j.Result != "void" || !strings.Contains(string(j.Reasons[0]), tc.want)) {
			t.Errorf("%s: %+v, want %q", tc.name, j, tc.want)
		}
	}
}
