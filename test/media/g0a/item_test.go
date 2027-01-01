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
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// testBins are tool paths the fakes do not run, with no ngquery: the
// run does not query its relays.
var testBins = Bins{Nftclock: "/bin/nftclock", Pidwatch: "/bin/pidwatch", Injector: "/bin/injector"}

func TestRunItemT5PortBlock(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, log := portBlockDeps(t, f, clk)
	t.Setenv("LISTING", `table inet dravoip {
	chain in {
		ip saddr 10.77.10.21 udp dport 20000-20255 counter packets 412 bytes 82400 drop comment "dravoip:pre-block"
		ip saddr 10.77.10.21 udp dport 20000-20255 counter packets 0 bytes 0 drop comment "dravoip:block"
	}
}`)
	s, err := runItem(t.Context(), d, runDir(t), "r1", m01, testBins, "T5", "port-block", 0)
	if err != nil {
		t.Fatal(err)
	}
	callsInOrder(t, f.calls(), "connected", "sleep 3s", "sleep 5s", "call ended")
	pre, _ := PreBlockRule(topology.G0a(), m01, "port-block")
	rule, _ := PortBlockRule(topology.G0a(), m01)
	b, _ := os.ReadFile(log)
	if want := "inject pre-block " + pre + "\ninject block " + rule + "\nlist list table inet dravoip\nlist list table inet dravoip\n"; !strings.HasSuffix(string(b), want) {
		t.Errorf("nftclock got:\n%s\nwant it to end in:\n%s", b, want)
	}
	want := []struct {
		kind    runjson.InjectionKind
		counter int64
	}{{"pre-block", 412}, {"port-block", 0}}
	if len(s.Call.Injections) != len(want) {
		t.Fatalf("injections %+v, want %d", s.Call.Injections, len(want))
	}
	for i, w := range want {
		in := s.Call.Injections[i]
		if !in.Observed || in.Kind != w.kind || in.NFTCounter == nil || in.NFTCounter.After != w.counter {
			t.Errorf("injection %d: %+v, counter %v; want %s with %d", i, in, in.NFTCounter, w.kind, w.counter)
		}
	}
}

func TestRunItemUnknown(t *testing.T) {
	for _, item := range [][2]string{{"T5", "pre-block"}, {"T1", "later"}, {"M02", ""}, {"selftest", "4c"}, {"selftest", "6"}, {"T8", "4s"},
		{"N01", "rewrite"}, {"N02", "preserve"}} {
		if _, err := runItem(t.Context(), deps{}, runDir(t), "r1", m01, testBins, item[0], item[1], 0); err == nil {
			t.Errorf("item %q: no error", item)
		}
	}
}

// N01 and N02 run the call behind the NAT, in the mode of their variant.
func TestRunItemNAT(t *testing.T) {
	for _, tc := range []struct {
		caseID, variant string
		sip, rtp        uint16
	}{{"N01", "preserve", 5060, 4000}, {"N02", "rewrite", 40001, 40002}} {
		f := natHost(t)
		if _, err := runItem(t.Context(), natDeps(t, f, tc.sip, tc.rtp), runDir(t), "r1", m01, testBins, tc.caseID, tc.variant, 0); err != nil {
			t.Errorf("%s %s: %v", tc.caseID, tc.variant, err)
			continue
		}
		argvHas(t, f.calls(), run("ua-a "), "--network dravoip-g0a-nat --ip 10.77.11.21")
	}
	// Preserve's ports do not pass as N02's.
	_, err := runItem(t.Context(), natDeps(t, natHost(t), 5060, 4000), runDir(t), "r1", m01, testBins, "N02", "rewrite", 0)
	wantErr(t, err, "mapped to port 5060, outside 40000-40999 of mode rewrite")
}

func TestRunItemT7(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, log := portBlockDeps(t, f, clk)
	modules(t, "nf_tables 1 0 - Live 0x0\nnft_numgen 1 0 - Live 0x0\n")
	s, err := runItem(t.Context(), d, runDir(t), "r1", m01, testBins, "T7", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	rule, _ := HalfBlockRule(topology.G0a(), m01)
	b, _ := os.ReadFile(log)
	if want := "inject block " + rule + "\nlist list table inet dravoip\n"; !strings.HasSuffix(string(b), want) {
		t.Errorf("nftclock got:\n%s\nwant it to end in:\n%s", b, want)
	}
	if len(s.Call.Injections) != 1 || s.Call.Injections[0].Kind != "half-block" || s.Call.Injections[0].NFTCounter == nil {
		t.Errorf("injections %+v, want one half-block with a counter", s.Call.Injections)
	}
}

func TestRunItemT7NoNumgen(t *testing.T) {
	f := m01Host(t).on("version --format {{.Client.Version}}", fixed("5.4.2\n", nil)).
		on("ps -a --filter label=io.dravoip.run=", fixed("", nil)).on("network ls --filter label=io.dravoip.run=", fixed("", nil))
	d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
	modules(t, "nf_tables 1 0 - Live 0x0\n")
	dir := runDir(t)
	s, err := runItem(t.Context(), d, dir, "20251204T000000Z-ab12", m01, testBins, "T7", "", 0)
	if err == nil || !strings.Contains(err.Error(), "precondition/kernel-module: ") || !strings.Contains(err.Error(), "nft_numgen") {
		t.Errorf("error %v, want the missing nft_numgen", err)
	}
	if c := f.calls(); slices.ContainsFunc(c, func(s string) bool { return strings.HasPrefix(s, "network create") }) {
		t.Errorf("the run created its network: %q", c)
	}
	if len(s.NotStarted) != 1 || !strings.Contains(string(s.NotStarted[0]), "nft_numgen") || s.Setup.Capture.Tcpdump == "" {
		t.Fatalf("not started %q, tcpdump %q; want nft_numgen and the version", s.NotStarted, s.Setup.Capture.Tcpdump)
	}
	o := runjson.Outcome{Declared: "fail", Reasons: s.NotStarted, NotCounted: s.NotStarted}
	r, err := Evidence(EvidenceInput{Dir: dir, CaseID: "T7", Purpose: "baseline", Topology: topology.G0a(), Call: m01, Session: s,
		Runtime: d.rt, Outcome: &o, Seed: &runjson.Seed{Value: 1}, OracleSHA256: runjson.SHA256(strings.Repeat("ab", 32))})
	if err == nil {
		err = WriteRunJSON(dir, r)
	}
	if err != nil {
		t.Errorf("run.json of a run that did not start: %v", err)
	}
}

// TestRunItemDirtyNetns stops a baseline run whose netns has ct rules and
// a nat chain before the capture, and keeps its run.json; with a clean
// ruleset the run goes on.
func TestRunItemDirtyNetns(t *testing.T) {
	hostLoad(t)
	f := m01Host(t).on("version --format {{.Client.Version}}", fixed("5.4.2\n", nil)).
		on("ps -a --filter label=io.dravoip.run=", fixed("", nil)).on("network ls --filter label=io.dravoip.run=", fixed("", nil))
	d := m01Deps(t, f)
	d.cleanNetns = true
	dir := runDir(t)
	s, err := runItem(t.Context(), d, dir, "20251204T000000Z-ab12", m01, testBins, "M01", "", 0)
	if err == nil || !strings.Contains(err.Error(), "precondition/host-state: ") {
		t.Errorf("error %v, want precondition/host-state", err)
	}
	if len(s.NotStarted) != 1 || !s.Setup.Capture.Start.IsZero() {
		t.Fatalf("not started %q, capture start %v; want the host state and no capture", s.NotStarted, s.Setup.Capture.Start)
	}
	o := runjson.Outcome{Declared: "pass", Reasons: s.NotStarted, NotCounted: s.NotStarted}
	r, err := Evidence(EvidenceInput{Dir: dir, CaseID: "M01", Purpose: "baseline", Topology: topology.G0a(), Call: m01, Session: s,
		Runtime: d.rt, Outcome: &o, Seed: &runjson.Seed{Value: 1}, OracleSHA256: runjson.SHA256(strings.Repeat("ab", 32))})
	if err == nil {
		err = WriteRunJSON(dir, r)
	}
	if err != nil {
		t.Errorf("run.json of a run stopped by its host state: %v", err)
	}

	clean := m01Host(t).on("unshare --rootless-netns /usr/sbin/nft -j list ruleset", fixed(`{"nftables":[]}`, nil))
	d = m01Deps(t, clean)
	d.cleanNetns = true
	if s, err := runItem(t.Context(), d, runDir(t), "r1", m01, testBins, "M01", "", 0); err != nil || s.NotStarted != nil {
		t.Errorf("clean netns: error %v, not started %q; want the run", err, s.NotStarted)
	}
}

// TestCleanNetnsFor holds podman baseline and calibration runs, and no
// others, to a netns without ct rules or a nat chain.
func TestCleanNetnsFor(t *testing.T) {
	for _, tc := range []struct {
		runtime string
		purpose runjson.Purpose
		want    bool
	}{
		{"podman", "baseline", true},
		{"podman", "calibration", true},
		{"podman", "smoke", false},
		{"podman", "check", false},
		{"podman", "robustness", false},
		{"podman", "formal", false},
		{"docker", "baseline", false},
		{"docker", "calibration", false},
	} {
		if got := cleanNetnsFor(tc.runtime, tc.purpose); got != tc.want {
			t.Errorf("cleanNetnsFor(%s, %s) = %v, want %v", tc.runtime, tc.purpose, got, tc.want)
		}
	}
}

// TestRunItemNetnsRules stops the run on ct rules alone and on a nat chain
// alone, and RunItem asks for the check of a podman baseline.
func TestRunItemNetnsRules(t *testing.T) {
	hostLoad(t)
	const (
		ctOnly  = `{"nftables":[{"rule":{"family":"inet","table":"netavark","chain":"forward","expr":[{"match":{"op":"in","left":{"ct":{"key":"state"}},"right":["established"]}}]}}]}`
		natOnly = `{"nftables":[{"chain":{"family":"inet","table":"netavark","name":"nat","type":"nat","hook":"postrouting","prio":100}}]}`
	)
	for name, ruleset := range map[string]string{"ct rules": ctOnly, "nat chain": natOnly} {
		f := m01Host(t).on("unshare --rootless-netns /usr/sbin/nft -j list ruleset", fixed(ruleset, nil))
		d := m01Deps(t, f)
		d.cleanNetns = true
		s, err := runItem(t.Context(), d, runDir(t), "r1", m01, testBins, "M01", "", 0)
		if err == nil || !strings.Contains(err.Error(), "precondition/host-state: ") || len(s.NotStarted) != 1 {
			t.Errorf("%s: error %v, not started %q; want precondition/host-state", name, err, s.NotStarted)
		}
	}

	f := m01Host(t)
	d := m01Deps(t, f)
	s, err := RunItem(t.Context(), d.rt, d.td, runDir(t), "r1", m01, testBins, "M01", "", 0, "baseline", DefaultTone)
	if err == nil || !strings.Contains(err.Error(), "precondition/host-state: ") || len(s.NotStarted) != 1 {
		t.Errorf("RunItem of a podman baseline: error %v, not started %q; want precondition/host-state", err, s.NotStarted)
	}
}

// modules points procModules at a file that lists loaded.
func modules(t *testing.T, loaded string) {
	old := procModules
	t.Cleanup(func() { procModules = old })
	procModules = filepath.Join(t.TempDir(), "modules")
	if err := os.WriteFile(procModules, []byte(loaded), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunItemSelfTests(t *testing.T) {
	for variant, want := range map[string]string{
		"1": "#!define G0_NO_RELAY\n",
		"2": "#!define G0_ANSWER_ONLY\n",
		"3": `#!define G0_OFFER_FLAGS "replace-origin media-echo=backwards"` + "\n",
	} {
		dir := runDir(t)
		if _, err := runItem(t.Context(), m01Deps(t, m01Host(t)), dir, "r1", m01, testBins, "selftest", variant, 0); err != nil {
			t.Fatalf("self-test %s: %v", variant, err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-variant.cfg")); err != nil || !strings.Contains(string(b), want) {
			t.Errorf("self-test %s: g0-variant.cfg %q, %v; want %q in it", variant, b, err, want)
		}
	}
}

// otherTone is an oracle's tone other than DefaultTone.
var otherTone = Tone{Amplitude: 4096, Phases: 16}

// TestRunItemSelfTest4a also checks that the seed picks the tone's phase.
// TestRunItemM01 runs the clean call with its play files of the oracle's
// tone at the phase seed 37 picks. RunItem writes the same files before
// the netns check, on which it stops here.
func TestRunItemM01(t *testing.T) {
	hostLoad(t)
	dir, stopped := runDir(t), runDir(t)
	d := m01Deps(t, m01Host(t))
	d.tone = otherTone
	if _, err := runItem(t.Context(), d, dir, "r1", m01, testBins, "M01", "", 37); err != nil {
		t.Fatal(err)
	}
	d = m01Deps(t, m01Host(t))
	if _, err := RunItem(t.Context(), d.rt, d.td, stopped, "r1", m01, testBins, "M01", "", 37, "baseline", otherTone); err == nil || !strings.Contains(err.Error(), "precondition/host-state: ") {
		t.Fatalf("RunItem: %v, want precondition/host-state", err)
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		s, _ := PlaySpec(topology.G0a(), ua, m01, 37, otherTone)
		for _, dir := range []string{dir, stopped} {
			_, got, err := wav.Read(filepath.Join(dir, ua, "in/tone.wav"))
			if err != nil || !slices.Equal(got, playfile.Build(s)) {
				t.Errorf("%s: play file differs from %+v, %v", filepath.Join(dir, ua), s, err)
			}
		}
	}
}

func TestRunItemSelfTest4a(t *testing.T) {
	dir := runDir(t)
	d := m01Deps(t, m01Host(t))
	d.tone = otherTone
	if _, err := runItem(t.Context(), d, dir, "r1", m01, testBins, "selftest", "4a", 37); err != nil {
		t.Fatal(err)
	}
	for ua, mix := range map[string]*playfile.Mix{"ua-a": nil, "ua-b": {Freq: 1523, FromSecond: 5}} {
		s, _ := PlaySpec(topology.G0a(), ua, m01, 37, otherTone)
		s.Mix = mix
		_, got, err := wav.Read(filepath.Join(dir, ua, "in/tone.wav"))
		if err != nil || !slices.Equal(got, playfile.Build(s)) {
			t.Errorf("%s: play file differs from %+v, %v", ua, s, err)
		}
	}
}

// markDeps are deps whose injector prints a marker's send times, with
// bins naming an injector file to hash.
func markDeps(t *testing.T) (deps, Bins, *fake) {
	f := m01Host(t).on("run --rm --pull=never --name dravoip-g0a-injector ", func(args []string) (string, string, error) {
		return fmt.Sprintf("mark %s 1764806401000000000 1764806401000100000\n", args[len(args)-1]), "", nil
	})
	d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
	bins := testBins
	bins.Injector = filepath.Join(t.TempDir(), "injector")
	writeFile(t, filepath.Dir(bins.Injector), "injector", "static binary")
	return d, bins, f
}

func TestRunItemMarks(t *testing.T) {
	for _, it := range [][2]string{{"M20", "wrong-advertised-ip"}, {"T6", "wrong-ip-no-auto-rec"}} {
		d, bins, f := markDeps(t)
		dir := runDir(t)
		s, err := runItem(t.Context(), d, dir, "r1", m01, bins, it[0], it[1], 0)
		if err != nil {
			t.Fatalf("%s: %v", it, err)
		}
		c, inj := f.calls(), "run --rm --pull=never --name dravoip-g0a-injector "
		callsInOrder(t, c, inj, run("ua-b "), "call ended")
		argvHas(t, c, inj, "--ip 10.77.10.30 ", " injector mark -to 10.77.10.11:9 -run r1 -when before")
		ended, last := slices.IndexFunc(c, func(s string) bool { return strings.HasPrefix(s, "call ended") }), -1
		for i, s := range c {
			if strings.HasPrefix(s, inj) {
				last = i
			}
		}
		if last < ended || !strings.HasSuffix(c[last], "-when after") {
			t.Errorf("%s: no mark after the call, calls %q", it, c)
		}
		if m := s.Call.Markers; len(m) != 2 || m[0].Side != "before" || m[1].Side != "after" || !m[0].SentAt.Equal(time.Unix(1764806401, 0)) {
			t.Errorf("%s: markers %+v, want before and after, sent at 1764806401", it, m)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, markersFile)); strings.Count(string(b), "mark ") != 2 {
			t.Errorf("%s: %s is %q, want two marks", it, markersFile, b)
		}
	}
}

func TestRunItemWrongAdvertisedIP(t *testing.T) {
	d, bins, _ := markDeps(t)
	s, err := runItem(t.Context(), d, runDir(t), "r1", m01, bins, "M20", "wrong-advertised-ip", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"dravoip-g0a-relay-1": "--interface=10.77.10.11!192.0.2.1", "dravoip-g0a-relay-2": "--interface=10.77.10.12!10.77.10.12"}
	for _, c := range s.Setup.Containers {
		if w, ok := want[c.Name]; ok && !slices.Contains(c.Argv, w) {
			t.Errorf("%s argv %q lacks %s", c.Name, c.Argv, w)
		}
		delete(want, c.Name)
	}
	if len(want) > 0 {
		t.Errorf("no relays %v", want)
	}
}

func TestRunItemT6NoAutoRec(t *testing.T) {
	for variant, relay1 := range map[string]string{"no-auto-rec": "10.77.10.11!10.77.10.11", "wrong-ip-no-auto-rec": "10.77.10.11!192.0.2.1"} {
		d, bins, _ := markDeps(t)
		s, err := runItem(t.Context(), d, runDir(t), "r1", m01, bins, "T6", variant, 0)
		if err != nil {
			t.Fatalf("%s: %v", variant, err)
		}
		for _, c := range s.Call.UAs {
			if got, want := slices.Contains(c.Argv, "--auto-rec"), c.Name == "dravoip-g0a-ua-a"; got != want {
				t.Errorf("%s: %s has --auto-rec %v, want %v", variant, c.Name, got, want)
			}
		}
		if !slices.ContainsFunc(s.Setup.Containers, func(c Container) bool {
			return c.Name == "dravoip-g0a-relay-1" && slices.Contains(c.Argv, "--interface="+relay1)
		}) {
			t.Errorf("%s: relay-1 does not run with --interface=%s", variant, relay1)
		}
	}
}

func TestRunItemT6Kill(t *testing.T) {
	f := m01Host(t).on("wait dravoip-g0a-ua-b", fixed("137\n", nil))
	dir := runDir(t)
	if _, err := runItem(t.Context(), scheduleDeps(t, f), dir, "r1", m01, testBins, "T6", "kill", 0); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	onlyCallee(t, c)
	argvHas(t, c, run("ua-b "), "-e PJSUA_KILL_AT_MS=25000 ")
	if slices.ContainsFunc(c, func(s string) bool { return strings.HasPrefix(s, "exec dravoip-g0a-ua-b sh -c printf") }) {
		t.Error("q was sent to the callee its wrapper kills")
	}
	writeFile(t, dir, "ua-b/out/wrapper.log", "1.0 1.1 START 7\n25.0 25.1 KILL 7\n")
	files, err := evidenceFiles(dir, m01)
	if err != nil || !slices.ContainsFunc(files, func(f runjson.File) bool { return f.ID == "ua-b-wrapper-log" && f.Kind == "wrapper-log" }) {
		t.Errorf("evidence files %+v, %v; want ua-b-wrapper-log", files, err)
	}
	// A callee that was not killed fails the run.
	if _, err := runItem(t.Context(), scheduleDeps(t, m01Host(t)), runDir(t), "r1", m01, testBins, "T6", "kill", 0); err == nil ||
		!strings.Contains(err.Error(), "exited with 0, want 137") {
		t.Errorf("error %v, want the callee's exit 0", err)
	}
}

// scheduleDeps are m01Deps whose connect is at 1764806400.25.
func scheduleDeps(t *testing.T, f *fake) deps {
	d := m01Deps(t, f)
	d.waitConnect = func(context.Context, string, netip.AddrPort, <-chan struct{}, time.Duration) (time.Time, error) {
		f.event("connected")
		return time.Unix(1764806400, 250_000_000), nil
	}
	return d
}

func TestRunItemT8(t *testing.T) {
	f := m01Host(t)
	dir := runDir(t)
	// The callee's wrapper.log of a run whose wrapper counted from the connect.
	f.on("wait dravoip-g0a-ua-b", func([]string) (string, string, error) {
		writeFile(t, dir, "ua-b/out/wrapper.log", "1764806398.000000 1764806398.000100 START 7\n1764806400.250000 1764806401.000000 CONNECT 7\n")
		return "0\n", "", nil
	})
	s, err := runItem(t.Context(), scheduleDeps(t, f), dir, "r1", m01, testBins, "T8", "1.5s", 0)
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	argvHas(t, c, run("ua-b "), "-e PJSUA_CONNECT_FILE=/in/connect -e PJSUA_PAUSE_AT_MS=10000 -e PJSUA_PAUSE_FOR_MS=1500 ")
	onlyCallee(t, c)
	callsInOrder(t, c, run("ua-a "), "connected", "call ended")
	if b, err := os.ReadFile(filepath.Join(dir, "ua-b/in/connect")); string(b) != "1764806400.250000\n" {
		t.Errorf("ua-b/in/connect = %q, %v; want the connect's time", b, err)
	}
	if len(s.Problems) > 0 {
		t.Errorf("problems %q", s.Problems)
	}
}

// TestRunItemOldWrapper: a callee's schedule on a pjsua image whose
// wrapper does not read the connect file holds the run back.
func TestRunItemOldWrapper(t *testing.T) {
	f := m01Host(t).on("run --rm --pull=never --name dravoip-g0a-wrapper-check", fixed("", exit(1))).
		on("version --format {{.Client.Version}}", fixed("5.4.2\n", nil)).
		on("ps -a --filter label=io.dravoip.run=", fixed("", nil)).on("network ls --filter label=io.dravoip.run=", fixed("", nil))
	d, dir := scheduleDeps(t, f), runDir(t)
	s, err := runItem(t.Context(), d, dir, "20251204T000000Z-ab12", m01, testBins, "T8", "1.5s", 0)
	if err == nil || len(s.NotStarted) != 1 || !strings.HasPrefix(string(s.NotStarted[0]), "precondition/image-id: ") {
		t.Fatalf("error %v, not started %q; want precondition/image-id", err, s.NotStarted)
	}
	i := slices.IndexFunc(baseline.Items("g0a-podman"), func(it baseline.Item) bool { return it.CaseID == "T8" && it.Variant == "1.5s" })
	o, _ := baseline.Outcome(baseline.Items("g0a-podman")[i], baseline.Seen{})
	o.Reasons, o.NotCounted = s.NotStarted, s.NotStarted
	r, err := Evidence(EvidenceInput{Dir: dir, CaseID: "T8", Variant: "1.5s", Purpose: "baseline", Topology: topology.G0a(), Call: m01,
		Session: s, Runtime: d.rt, Outcome: &o, Seed: &runjson.Seed{Value: 1}, OracleSHA256: runjson.SHA256(strings.Repeat("ab", 32))})
	if err == nil {
		err = WriteRunJSON(dir, r)
	}
	if err != nil {
		t.Errorf("run.json of a run held back: %v", err)
	}
	argvHas(t, f.calls(), "run --rm --pull=never --name dravoip-g0a-wrapper-check", " grep -q PJSUA_CONNECT_FILE /usr/local/bin/pjsua-wrapper")
	if slices.ContainsFunc(f.calls(), func(c string) bool { return strings.HasPrefix(c, run("ua-")) }) {
		t.Error("a UA started")
	}
	// Without a schedule nothing reads the wrapper.
	g := m01Host(t)
	if _, err := runItem(t.Context(), m01Deps(t, g), runDir(t), "r1", m01, testBins, "selftest", "1", 0); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(g.calls(), func(c string) bool { return strings.Contains(c, "wrapper-check") }) {
		t.Error("a run with no schedule checked the wrapper")
	}
}

// onlyCallee fails unless the callee, ua-b, is the one UA started with a
// setting of the pjsua wrapper's schedule.
func onlyCallee(t *testing.T, calls []string) {
	t.Helper()
	for _, c := range calls {
		if strings.HasPrefix(c, run("ua-")) && !strings.HasPrefix(c, run("ua-b ")) && strings.Contains(c, " -e PJSUA_") {
			t.Errorf("a UA but the callee gets the wrapper's schedule: %s", c)
		}
	}
}

func TestCheckConnect(t *testing.T) {
	for _, tc := range []struct{ name, log, problem string }{
		{"counts from it", "1.0 1.1 START 7\n1764806400.250000 1764806401.000000 CONNECT 7\n", ""},
		{"no CONNECT line", "1.0 1.1 START 7\n12.0 12.1 STOP 7\n", "no CONNECT line"},
		{"another time", "1.0 1.1 START 7\n1764806400.900000 1764806401.000000 CONNECT 7\n", "has 1764806400.900000"},
	} {
		dir := t.TempDir()
		for _, sub := range []string{"ua-b/in", "ua-b/out"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, dir, "ua-b/in/connect", "1764806400.250000\n")
		writeFile(t, dir, "ua-b/out/wrapper.log", tc.log)
		r := &runner{session: &session{dir: dir, now: time.Now}}
		r.checkConnect(m01)
		if got := strings.Join(r.rec.Problems, "; "); tc.problem == "" && got != "" || !strings.Contains(got, tc.problem) {
			t.Errorf("%s: problems %q, want %q", tc.name, got, tc.problem)
		}
	}
}

func TestRunItemT8PortBlock(t *testing.T) {
	f := m01Host(t)
	d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
	s, err := runItem(t.Context(), d, runDir(t), "r1", m01, testBins, "T8", "400ms", 0)
	if err != nil {
		t.Fatal(err)
	}
	argvHas(t, f.calls(), run("ua-b "), "-e PJSUA_CONNECT_FILE=/in/connect -e PJSUA_PAUSE_AT_MS=8100 -e PJSUA_PAUSE_FOR_MS=400 ")
	if in := s.Call.Injections; len(in) != 1 || in[0].Kind != "port-block" {
		t.Errorf("injections %+v, want the port block", in)
	}
}

func TestRunItemCrosstalk(t *testing.T) {
	for variant, set := range map[string]string{"different-relay": "2", "same-relay": "1"} {
		f := m01Host(t)
		dir := runDir(t)
		s, err := runItem(t.Context(), m01Deps(t, f), dir, "r1", m01, testBins, "crosstalk", variant, 1234)
		if err != nil {
			t.Fatalf("%s: %v", variant, err)
		}
		c := f.calls()
		callsInOrder(t, c, run("ua-b "), run("ua-d "), run("ua-a "), "sleep 232ms", run("ua-c "), "call ended",
			"exec dravoip-g0a-ua-c sh -c printf", "exec dravoip-g0a-ua-a sh -c printf", "exec dravoip-g0a-ua-d sh -c printf")
		if n := len(slices.DeleteFunc(slices.Clone(c), func(s string) bool { return s != "call ended" })); n != 2 || len(s.Call.UAs) != 4 {
			t.Errorf("%s: %d call ends, UAs %+v; want two and four", variant, n, s.Call.UAs)
		}
		b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-sets.cfg"))
		if want := `if ($fU == "ua-c") { $var(set) = ` + set + `; }`; err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s: g0-sets.cfg %q, %v; want %s", variant, b, err, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "ua-d/in/tone.wav")); err != nil {
			t.Errorf("%s: %v", variant, err)
		}
	}
}

func TestEvidenceBesideCall(t *testing.T) {
	beside := Call{"ua-c", "ua-d", 20 * time.Second}
	r, _ := smokeRunIn(t, func(dir string, in *EvidenceInput) {
		in.Session.Beside = &beside
		for _, ua := range []string{"ua-c", "ua-d"} {
			out := filepath.Join(dir, ua, "out")
			if err := os.MkdirAll(out, 0o755); err != nil {
				t.Fatal(err)
			}
			writeUAOut(t, out, nil)
			if err := wav.Write(filepath.Join(out, "rec.wav"), 8000, make([]int16, 8000)); err != nil {
				t.Fatal(err)
			}
			writePoll(t, out)
			in.Session.Call.UAs = append(in.Session.Call.UAs, Container{Name: "dravoip-g0a-" + ua, Image: in.Session.Call.UAs[0].Image})
		}
	})
	var uas []string
	for _, u := range r.UAs {
		uas = append(uas, string(u.Name))
	}
	if slices.Sort(uas); !slices.Equal(uas, []string{"ua-a", "ua-b", "ua-c", "ua-d"}) {
		t.Errorf("UA records %q, want all four", uas)
	}
}

func TestRunItemSelfTest5(t *testing.T) {
	f := m01Host(t).on("exec dravoip-g0a-relay-1 ngquery ", fixed("d6:result2:oke", nil))
	d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
	dir, bins := runDir(t), testBins
	bins.Ngquery = filepath.Join(t.TempDir(), "ngquery")
	writeFile(t, filepath.Dir(bins.Ngquery), "ngquery", "static binary")
	if _, err := runItem(t.Context(), d, dir, "r1", m01, bins, "selftest", "5", 0); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, run("ua-a "), "connected", "sleep 5s", "exec dravoip-g0a-relay-1 ngquery ", "call ended")
	argvHas(t, c, run("relay-1 "), "-v "+bins.Ngquery+":/usr/local/bin/ngquery:ro ")
	argvHas(t, c, run("relay-2 "), "-v "+bins.Ngquery+":/usr/local/bin/ngquery:ro ")
	argvHas(t, c, "exec dravoip-g0a-relay-1 ngquery ", "ngquery -ng 10.77.10.11:25001 -call-id c1 -timeout 300ms")
	if b, err := os.ReadFile(filepath.Join(dir, QueryFile("ua-a"))); string(b) != "d6:result2:oke" {
		t.Errorf("%s: %q, %v", QueryFile("ua-a"), b, err)
	}
	// The fake clock reads 5 s and some ms past the connect at the send.
	if at, ok := QuerySent(dir, "c1"); !ok || at.Before(time.Unix(1764806405, 0)) || !at.Before(time.Unix(1764806406, 0)) {
		t.Errorf("QuerySent = %v, %v; want the send just after 5 s, from g0run.log", at, ok)
	}
	if _, ok := QuerySent(dir, "c2"); ok {
		t.Error("QuerySent found a query of c2, which the run did not query")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-variant.cfg")); err != nil || !strings.Contains(string(b), "force-transcoding") {
		t.Errorf("g0-variant.cfg %q, %v; want force-transcoding", b, err)
	}
}

func TestRunItemSelfTest4b(t *testing.T) {
	f := m01Host(t).on("run --rm --pull=never --name dravoip-g0a-injector ",
		fixed("sent 7 160 1764806405000000000\nsent 8 320 1764806405020500000\nsent 9 480 1764806405041000000\n", nil))
	d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
	// The capture has the caller's offer, with its RTP address.
	p := newPcapFile(t)
	p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", sdp("10.77.10.21", 4000)))
	captures(&d, p)
	dir, bins := runDir(t), testBins
	bins.Injector = filepath.Join(t.TempDir(), "injector")
	writeFile(t, filepath.Dir(bins.Injector), "injector", "static binary")
	s, err := runItem(t.Context(), d, dir, "r1", m01, bins, "selftest", "4b", 0)
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, run("ua-a "), "connected", "sleep 5s", "run --rm --pull=never --name dravoip-g0a-injector ", "call ended")
	// It ends 2 s before the hang-up: the fake clock is 20 ms past 5 s.
	argvHas(t, c, "run --rm --pull=never --name dravoip-g0a-injector ", "--network dravoip-g0a --ip 10.77.10.30 ",
		"-v "+bins.Injector+":/usr/local/bin/injector:ro ", " injector foreign -to 10.77.10.21:4000 -duration 12.98s")
	if in := s.Call.Injections; len(in) != 1 || !in[0].Observed || in[0].Kind != "foreign-rtp" || *in[0].WidthMs != 20.5 {
		t.Errorf("injections %+v, want foreign-rtp observed, 20.5 ms wide", in)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "injections/foreign.readings.txt")); !strings.HasPrefix(string(b), "sent 7 160 ") {
		t.Errorf("readings %q", b)
	}
}

// captures makes d's fake tcpdump write p.
func captures(d *deps, p *pcapFile) {
	capture := d.td.Command
	d.td.Command = func(bridge string) *exec.Cmd {
		cmd := capture(bridge)
		cmd.Args[len(cmd.Args)-1] = p.path
		return cmd
	}
}

// TestRunItemQueries queries the relay of each call 5 s after the connect,
// in the run's own order of timed steps, from the relay's container.
func TestRunItemQueries(t *testing.T) {
	for _, tc := range []struct {
		caseID, variant string
		want            []string
	}{
		{"M01", "", []string{"connected", "sleep 5s", "exec dravoip-g0a-relay-1 ngquery -ng 10.77.10.11:25001 -call-id c1", "call ended"}},
		{"crosstalk", "different-relay", []string{"connected", "sleep 5s", "exec dravoip-g0a-relay-1 ngquery -ng 10.77.10.11:25001 -call-id c1",
			"exec dravoip-g0a-relay-2 ngquery -ng 10.77.10.12:25001 -call-id c2", "call ended"}},
		{"T5", "port-block", []string{"connected", "sleep 3s", "sleep 2s", "exec dravoip-g0a-relay-1 ngquery ", "call ended"}},
		{"T1", "200ms", []string{"connected", "sleep 200ms", "exec dravoip-g0a-relay-1 ngquery ", "call ended"}},
		{"selftest", "4b", []string{"connected", "sleep 5s", "exec dravoip-g0a-relay-1 ngquery ", "run --rm --pull=never --name dravoip-g0a-injector ", "call ended"}},
	} {
		f := m01Host(t).on("exec dravoip-g0a-relay-", fixed("d6:result2:oke", nil)).
			on("run --rm --pull=never --name dravoip-g0a-injector ", fixed("sent 7 160 1764806405000000000\nsent 8 320 1764806405020500000\n", nil))
		d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
		p := newPcapFile(t)
		p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", sdp("10.77.10.21", 4000)))
		p.udp(netip.MustParseAddrPort("10.77.10.23:5060"), sipKam, sipMsg("INVITE sip:ua-d@10.77.10.24 SIP/2.0", "1 INVITE", "c2", "ua-c", sdp("10.77.10.23", 4000)))
		captures(&d, p)
		dir, bins := runDir(t), testBins
		tools := t.TempDir()
		bins.Ngquery, bins.Injector = filepath.Join(tools, "ngquery"), filepath.Join(tools, "injector")
		writeFile(t, tools, "ngquery", "static binary")
		writeFile(t, tools, "injector", "static binary")
		if _, err := runItem(t.Context(), d, dir, "r1", m01, bins, tc.caseID, tc.variant, 0); err != nil {
			t.Fatalf("%s %s: %v", tc.caseID, tc.variant, err)
		}
		c := f.calls()
		callsInOrder(t, c, tc.want...)
		argvHas(t, c, run("relay-1 "), "-v "+bins.Ngquery+":/usr/local/bin/ngquery:ro ")
		if _, err := os.Stat(filepath.Join(dir, QueryFile("ua-a"))); err != nil {
			t.Errorf("%s %s: %v", tc.caseID, tc.variant, err)
		}
	}
}
