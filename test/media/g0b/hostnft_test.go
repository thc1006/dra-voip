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
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestPortBlockRules(t *testing.T) {
	match := `add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21 ip daddr 10.77.0.11 udp dport 20000-20255 counter drop comment `
	block := g0a.Timed{After: 8 * time.Second, ID: "block", Kind: "port-block", Rule: match + `"dravoip:block"`}
	for _, tc := range []struct {
		caseID, variant string
		want            []g0a.Timed
	}{
		{"M20", "port-block", []g0a.Timed{block}},
		{"T5", "port-block", []g0a.Timed{{After: 3 * time.Second, ID: "pre-block", Kind: "pre-block", Rule: match + `"dravoip:pre-block"`}, block}},
		{"T8", "400ms", []g0a.Timed{block}},
	} {
		su, err := setupOf(&Item{Item: baseline.Item{CaseID: tc.caseID, Variant: tc.variant}}, topology.G0b(), m01)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.caseID, tc.variant, err)
		}
		if !slices.Equal(su.timed, tc.want) {
			t.Errorf("%s %s: timed %+v, want %+v", tc.caseID, tc.variant, su.timed, tc.want)
		}
		for _, in := range su.timed {
			if err := lab.LintInjection(in.Rule); err != nil {
				t.Errorf("%s %s, %s: %v", tc.caseID, tc.variant, in.ID, err)
			}
		}
	}
}

func TestT7Rule(t *testing.T) {
	su, err := setupOf(&Item{Item: baseline.Item{CaseID: "T7"}}, topology.G0b(), m01)
	want := `add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21 ip daddr 10.77.0.11 udp dport 20000-20255 numgen inc mod 2 == 0 counter drop comment "dravoip:block"`
	if err != nil || len(su.timed) != 1 || su.timed[0] != (g0a.Timed{After: 8 * time.Second, ID: "block", Kind: "half-block", Rule: want}) {
		t.Fatalf("timed %+v, %v; want the half block at 8 s", su.timed, err)
	}
	if err := lab.LintInjection(want); err != nil {
		t.Error(err)
	}
}

// fakeHostNftclock answers as nftclock does: each inject at 1 s, and a
// listing of the lab table with a count per rule.
const fakeHostNftclock = `while read -r verb rest; do
	case $verb in
	prep) echo "echo prep $rest # handle 7"; echo ok ;;
	inject) echo "inject ${rest%% *} 1000000000 1000500000" ;;
	list) printf '%s\n' "$LISTING"; echo end ;;
	esac
done`

// hostNFTDeps fakes the lab host's sudo nft, with the table it lists
// before and after the reload, and a build that loaded table.nft.
func hostNFTDeps(t *testing.T, before, after string) (Deps, *[]string) {
	t.Helper()
	table := lab.LabTable(lab.TableConfig{ProbeTap: "lm-ua-1"})
	var cmds []string
	loaded := false
	d := Deps{StateDir: t.TempDir(), Build: testBuild(), Now: func() time.Time { return time.Unix(0, 0) },
		Sleep: func(context.Context, time.Duration) error { return nil }}
	newBuildWithTable(t, d, true, before)
	d.Exec = func(_ context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		line := strings.Join(argv, " ")
		cmds = append(cmds, line)
		switch line {
		case "sudo -n -- nft -f -":
			loaded = string(stdin) == table
		case "sudo -n -- nft -s list table bridge dravoip_lab":
			if loaded {
				return []byte(after), nil, nil
			}
			return []byte(before), nil, nil
		}
		return []byte("{}"), nil, nil
	}
	return d, &cmds
}

// fakeNftclockBeside puts a file nftclock beside the test binary, where
// the root allowlist wants it, and runs the fake nftclock in its place.
func fakeNftclockBeside(t *testing.T) (bin string, argv *[]string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(filepath.Dir(exe), "nftclock")
	if err := os.WriteFile(bin, []byte("nftclock"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(bin) })
	var got []string
	old := hostCommand
	hostCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		got = append([]string{name}, args...)
		return exec.CommandContext(ctx, "sh", "-c", fakeHostNftclock)
	}
	t.Cleanup(func() { hostCommand = old })
	return bin, &got
}

func TestHostNFT(t *testing.T) {
	bin, argv := fakeNftclockBeside(t)
	listing := "table bridge dravoip_lab {\n\tchain pre {\n\t\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n\t}\n}\n"
	t.Setenv("LISTING", `rule handle 4 counter packets 412 bytes 82400 comment "dravoip:pre-block"
rule handle 5 counter packets 0 bytes 0 comment "dravoip:block"`)
	d, cmds := hostNFTDeps(t, listing, listing)
	dir := t.TempDir()
	h, err := startHostNFT(t.Context(), d, dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sudo", "-n", "--", bin, "-netlink"}; !slices.Equal(*argv, want) {
		t.Errorf("nftclock argv %q, want %q", *argv, want)
	}
	rule := `add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21 counter drop comment `
	ts := []g0a.Timed{{After: 3 * time.Second, ID: "pre-block", Kind: "pre-block", Rule: rule + `"dravoip:pre-block"`},
		{After: 8 * time.Second, ID: "block", Kind: "port-block", Rule: rule + `"dravoip:block"`}}
	connect := func(context.Context) (time.Time, error) { return time.Unix(0, 0), nil }
	if err := atTimes(t.Context(), d, connect, ts, h.load); err != nil {
		t.Fatal(err)
	}
	ins, err := h.stop(t.Context())
	sum, _ := os.ReadFile(filepath.Join(dir, nftclockSum))
	if err != nil || len(ins) != 2 || len(sum) != 65 {
		t.Fatalf("injections %+v, %v; nftclock %q", ins, err, sum)
	}
	for i, want := range []int64{412, 0} {
		if in := ins[i]; !in.Observed || in.Host != lab.HostRole || in.NFTCounter == nil || in.NFTCounter.After != want {
			t.Errorf("injection %d: %+v, want observed on %s with %d packets", i, in, lab.HostRole, want)
		}
	}
	if !slices.Contains(*cmds, "sudo -n -- nft -f -") {
		t.Errorf("the table was not reloaded: %q", *cmds)
	}
}

func TestInjectOnHost(t *testing.T) {
	fakeNftclockBeside(t)
	listing := "chain pre {\n\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n}\n"
	d, cmds := hostNFTDeps(t, listing, listing)
	dir := t.TempDir()
	match := `iifname "lm-ua-2" ip saddr 10.77.0.22 udp sport 4000-4001`
	var release string
	err := InjectOnHost(t.Context(), d, dir, func(n *g0a.NFT) (err error) {
		release, err = n.Hold("media-b", match)
		return err
	})
	if err != nil || release != `replace rule bridge dravoip_lab pre handle 7 `+match+` counter comment "dravoip:media-b"` {
		t.Fatalf("InjectOnHost: release %q, %v", release, err)
	}
	if !slices.Contains(*cmds, "sudo -n -- nft -f -") {
		t.Errorf("the table was not reloaded: %q", *cmds)
	}
	stop := errors.New("stop")
	if err := InjectOnHost(t.Context(), d, t.TempDir(), func(*g0a.NFT) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("an error of inject: %v", err)
	}
}

func TestInjectOnHostCanceled(t *testing.T) {
	fakeNftclockBeside(t)
	listing := "chain pre {\n\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n}\n"
	d, cmds := hostNFTDeps(t, listing, listing)
	run := d.Exec
	// As lab.LocalExec, no command starts once ctx is done.
	d.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		return run(ctx, argv, stdin)
	}
	t.Setenv("LISTING", `rule handle 7 counter packets 5 bytes 500 comment "dravoip:media-b"`)
	ctx, cancel := context.WithCancel(t.Context())
	var count int64
	err := InjectOnHost(ctx, d, t.TempDir(), func(n *g0a.NFT) error {
		if _, err := n.Hold("media-b", `iifname "lm-ua-2" ip saddr 10.77.0.22 udp sport 4000-4001`); err != nil {
			return err
		}
		cancel() // SIGINT or SIGTERM during the steps
		// nftclock still answers: the drop's count is not lost.
		var err error
		count, err = n.Counter("media-b")
		return errors.Join(ctx.Err(), err)
	})
	if !errors.Is(err, context.Canceled) || count != 5 || !slices.Contains(*cmds, "sudo -n -- nft -f -") {
		t.Errorf("InjectOnHost canceled = %v, count %d, commands %q; want context.Canceled, count 5 and the table reloaded", err, count, *cmds)
	}
	if err := InjectOnHost(ctx, d, t.TempDir(), func(*g0a.NFT) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("InjectOnHost after the cancel = %v, want context.Canceled", err)
	}
}

// InjectOnHost returns why it could not start nftclock, without calling
// inject, and why the end failed, after inject's own error.
func TestInjectOnHostErrors(t *testing.T) {
	fakeNftclockBeside(t)
	listing := "chain pre {\n\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n}\n"
	earlier := listing + "\tiifname \"lm-ua-2\" counter comment \"dravoip:media-b\"\n"
	d, _ := hostNFTDeps(t, earlier, earlier)
	called := false
	err := InjectOnHost(t.Context(), d, t.TempDir(), func(*g0a.NFT) error {
		called = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "a rule of an earlier run") || called {
		t.Errorf("InjectOnHost on a table with an earlier rule = %v, inject called %v; want that error and no call", err, called)
	}

	d, _ = hostNFTDeps(t, listing, listing)
	run := d.Exec
	d.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if strings.Join(argv, " ") == "sudo -n -- nft -f -" {
			return nil, []byte("Error: busy"), errors.New("exit status 1")
		}
		return run(ctx, argv, stdin)
	}
	stop := errors.New("stop")
	err = InjectOnHost(t.Context(), d, t.TempDir(), func(*g0a.NFT) error { return stop })
	if !errors.Is(err, stop) || !strings.Contains(err.Error(), "restore the lab table") {
		t.Errorf("InjectOnHost with the reload refused = %v; want inject's error and the restore's", err)
	}
}

func TestHostNFTHold(t *testing.T) {
	fakeNftclockBeside(t)
	listing := "chain pre {\n\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n}\n"
	d, _ := hostNFTDeps(t, listing, listing)
	dir := t.TempDir()
	h, err := startHostNFT(t.Context(), d, dir)
	if err != nil {
		t.Fatal(err)
	}
	su, err := setupOf(&Item{Item: baseline.Item{CaseID: "T1", Variant: "200ms"}}, topology.G0b(), m01)
	match := `iifname "lm-ua-2" ip saddr 10.77.0.22 ip daddr 10.77.0.11 udp dport 20000-20255`
	if err != nil || su.hold != match || !slices.Equal(su.timed, []g0a.Timed{{After: 200 * time.Millisecond, ID: "unblock", Kind: "unblock"}}) {
		t.Fatalf("setup hold %q, timed %+v, %v; want the callee's media held for 200 ms", su.hold, su.timed, err)
	}
	if err := h.hold(su.hold); err != nil {
		t.Fatal(err)
	}
	connect := func(context.Context) (time.Time, error) { return time.Unix(0, 0), nil }
	if err := atTimes(t.Context(), d, connect, su.timed, h.load); err != nil {
		t.Fatal(err)
	}
	ins, err := h.stop(t.Context())
	release := `replace rule bridge dravoip_lab pre handle 7 ` + match + ` counter comment "dravoip:unblock"`
	if err != nil || len(ins) != 1 || !ins[0].Observed || ins[0].Rule != release || ins[0].NFTCounter != nil {
		t.Errorf("injections %+v, %v; want the release, observed, with no counter", ins, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "injections", "unblock.readings.txt"))
	if !strings.Contains(string(b), "dravoip:unblock\" # handle 7") || !strings.Contains(string(b), "inject unblock ") {
		t.Errorf("readings lack the hold or the release:\n%s", b)
	}
}

func TestHostNFTAntiSpoofing(t *testing.T) {
	fakeNftclockBeside(t)
	listing := "chain spoof {\n\tiifname \"lm-ua-1\" counter drop comment \"dravoip:spoof-lm-ua-1\"\n}\n" +
		"chain pre {\n\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n}\n"
	d, _ := hostNFTDeps(t, listing, listing)
	h, err := startHostNFT(t.Context(), d, t.TempDir())
	if err != nil {
		t.Fatalf("a table with the anti-spoofing rules: %v, want nftclock started", err)
	}
	if _, err := h.stop(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestHostNFTTableErrors(t *testing.T) {
	fakeNftclockBeside(t)
	clean := "chain pre {\n\tiifname \"lm-ua-1\" ether type 0x88b5 counter comment \"dravoip:probe\"\n}\n"
	left := clean + "\tiifname \"lm-ua-1\" counter drop comment \"dravoip:block\"\n"
	d, _ := hostNFTDeps(t, left, clean)
	if _, err := startHostNFT(t.Context(), d, t.TempDir()); err == nil || !strings.Contains(err.Error(), "earlier run") {
		t.Errorf("a table with a rule left: %v, want an error", err)
	}
	d, _ = hostNFTDeps(t, clean, left)
	h, err := startHostNFT(t.Context(), d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.stop(t.Context()); err == nil || !strings.Contains(err.Error(), "restore the lab table") {
		t.Errorf("a table that lists otherwise after the reload: %v, want an error", err)
	}
}

func TestEvidenceHostInjections(t *testing.T) {
	s, d, rc := evidenceRun(t)
	s.CallEnd = s.End.Add(-10 * time.Second)
	at, width := s.Start.Add(20*time.Second), 0.0
	su, _ := setupOf(&Item{Item: baseline.Item{CaseID: "T5", Variant: "port-block"}}, topology.G0b(), m01)
	in := runjson.Injection{ID: "block", Kind: "port-block", Observer: "nftclock", Host: lab.HostRole, Clock: "CLOCK_REALTIME@" + lab.HostRole,
		Rule: su.timed[1].Rule, Readings: "block-readings", Observed: true, EMin: &at, EMax: &at, EMinMain: &at, EMaxMain: &at,
		WidthMs: &width, NFTCounter: &runjson.NFTCounter{After: 7}}
	if err := lab.WriteRecord(filepath.Join(rc.Dir, injectionsFile), []runjson.Injection{in}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rc.Dir, nftclockSum), strings.Repeat("a", 64)+"\n")
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Injections) != 1 || r.Events.FaultInjections != 1 || r.Build.Tools.Nftclock != runjson.SHA256(strings.Repeat("a", 64)) {
		t.Errorf("injections %+v, fault injections %d, nftclock %q", r.Injections, r.Events.FaultInjections, r.Build.Tools.Nftclock)
	}
	// The fake run's files make it invalid, but not in these fields.
	if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^(injections|events\.faultInjections|build\.tools\.nftclock)\b`).MatchString(err.Error()) {
		t.Errorf("run.json: %v", err)
	}
}

// The injectors of self-test 4b and F05 run on the lab host, whose clock is
// the main timeline, and record no main interval of their own.
func TestEvidenceHostInjectorOnMain(t *testing.T) {
	for id, kind := range map[string]runjson.InjectionKind{foreignID: "foreign-rtp", g0a.ReplayID: "replayed-srtp", g0a.WrongKeyID: "wrong-key-srtp"} {
		s, d, rc := evidenceRun(t)
		lo := s.Start.Add(20 * time.Second)
		hi := lo.Add(20537299 * time.Nanosecond)
		out := fmt.Appendf(nil, "sent 1 160 %d\nsent 2 320 %d\n", lo.UnixNano(), hi.UnixNano())
		in := g0a.InjectorSends(id, kind, out, nil, lab.HostRole)
		if err := lab.WriteRecord(filepath.Join(rc.Dir, injectionsFile), []runjson.Injection{in}); err != nil {
			t.Fatal(err)
		}
		r, err := Evidence(s, d, rc, evidenceCall)
		if err != nil {
			t.Fatal(err)
		}
		got := r.Injections[0]
		if got.EMinMain == nil || !got.EMinMain.Equal(lo) || got.EMaxMain == nil || !got.EMaxMain.Equal(hi) ||
			got.WidthMs == nil || *got.WidthMs != 20.537299 || got.EpsilonRelMs != nil {
			t.Errorf("%s: main [%v, %v] width %v ε_rel %v, want [%v, %v] width 20.537299 and none", id, got.EMinMain, got.EMaxMain, got.WidthMs, got.EpsilonRelMs, lo, hi)
		}
		// The fake run's files make it invalid, but not in its injections.
		if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^injections`).MatchString(err.Error()) {
			t.Errorf("%s: run.json: %v", id, err)
		}
	}
}

// An injection timed on ua-2's clock moves to the main timeline by the
// ε_rel of ua-2's probes, which run 1 ms ahead of the host's.
func TestEvidenceVMInjectorOnMain(t *testing.T) {
	s, d, rc := evidenceRun(t)
	at := s.Start.Add(20 * time.Second)
	var b strings.Builder
	b.WriteString("host hb 1 2\n")
	for i := range 100 {
		h := at.Add(time.Duration(i-50) * 10 * time.Millisecond).UnixNano()
		fmt.Fprintf(&b, "%d %d %d %d %d 0 0 vb 3 4\n", i, h, h+1_050_000, h+1_060_000, h+110_000)
	}
	writeFile(t, probeFile(rc, "ua-2"), b.String())
	lo, hi := at, at.Add(200*time.Microsecond)
	in := runjson.Injection{ID: "foreign", Kind: "foreign-rtp", Observer: "injector", Host: "ua-2",
		Clock: "CLOCK_REALTIME@ua-2", Observed: true, EMin: &lo, EMax: &hi, Readings: "foreign-readings"}
	if err := lab.WriteRecord(filepath.Join(rc.Dir, injectionsFile), []runjson.Injection{in}); err != nil {
		t.Fatal(err)
	}
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	got := r.Injections[0]
	if got.EpsilonRelMs == nil || *got.EpsilonRelMs < 1.05 || *got.EpsilonRelMs > 1.6 {
		t.Fatalf("epsilonRelMs %v, want 1.05 to 1.6", got.EpsilonRelMs)
	}
	eps := time.Duration(math.Ceil(*got.EpsilonRelMs * 1e6))
	if !got.EMinMain.Equal(lo.Add(-eps)) || !got.EMaxMain.Equal(hi.Add(eps)) || *got.WidthMs != float64(hi.Sub(lo)+2*eps)/1e6 {
		t.Errorf("main [%v, %v] width %v, want [%v, %v]", got.EMinMain, got.EMaxMain, *got.WidthMs, lo.Add(-eps), hi.Add(eps))
	}
	if err := r.Validate(); err != nil && regexp.MustCompile(`(?m)^injections`).MatchString(err.Error()) {
		t.Errorf("run.json: %v", err)
	}
}

// A lab-host injection marked observed without an end is a validation
// error, not a panic.
func TestEvidenceHostInjectorNoEnd(t *testing.T) {
	for _, end := range []string{"eMin", "eMax"} {
		s, d, rc := evidenceRun(t)
		at := s.Start.Add(20 * time.Second)
		in := runjson.Injection{ID: "foreign", Kind: "foreign-rtp", Observer: "injector", Host: lab.HostRole,
			Clock: "CLOCK_REALTIME@" + lab.HostRole, Observed: true, EMin: &at, EMax: &at, Readings: "foreign-readings"}
		if end == "eMin" {
			in.EMin = nil
		} else {
			in.EMax = nil
		}
		if err := lab.WriteRecord(filepath.Join(rc.Dir, injectionsFile), []runjson.Injection{in}); err != nil {
			t.Fatal(err)
		}
		r, err := Evidence(s, d, rc, evidenceCall)
		if err != nil {
			t.Fatal(err)
		}
		want := "injections[0]." + end + ": is required for an observed injection"
		if err := r.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("without %s: %v, want %s", end, err, want)
		}
	}
}

func TestItemExtraClock(t *testing.T) {
	for _, tc := range []struct {
		it   *Item
		want []string
	}{
		{nil, nil},
		{&Item{Item: baseline.Item{CaseID: "T3", Variant: "no-stop"}}, []string{"worker-a"}},
		{&Item{Item: baseline.Item{CaseID: "T4"}}, []string{"worker-a"}},
		{&Item{Item: baseline.Item{CaseID: "T5", Variant: "stop-relay"}}, []string{"worker-a"}},
		{&Item{Item: baseline.Item{CaseID: "T5", Variant: "port-block"}}, nil},
	} {
		if got := tc.it.ExtraClock(); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %q, want %q", tc.it, got, tc.want)
		}
	}
}

func TestToMain(t *testing.T) {
	// worker-a's clock runs 1 ms ahead of the host's; each probe takes
	// 110 us there and back.
	var b strings.Builder
	b.WriteString("host hb 1 2\n")
	for i := range 100 {
		h := int64(i) * 10_000_000
		fmt.Fprintf(&b, "%d %d %d %d %d 0 0 vb 3 4\n", i, h, h+1_050_000, h+1_060_000, h+110_000)
	}
	file := filepath.Join(t.TempDir(), "probe-worker-a.txt")
	writeFile(t, file, b.String())
	lo, hi := time.Unix(0, 500_000_000).UTC(), time.Unix(0, 500_200_000).UTC()
	in := runjson.Injection{ID: "stop", Host: "worker-a", Observed: true, EMin: &lo, EMax: &hi}
	if err := toMain(&in, file); err != nil {
		t.Fatal(err)
	}
	if in.EpsilonRelMs == nil || in.EpsilonRelEmpty {
		t.Fatalf("no epsilonRelMs, empty %v", in.EpsilonRelEmpty)
	}
	// 1.05 ms from the probe's T2, and up to R = 0.25 of the way to it.
	if e := *in.EpsilonRelMs; e < 1.05 || e > 1.6 {
		t.Errorf("epsilonRelMs %v, want 1.05 to 1.6", e)
	}
	eps := time.Duration(math.Ceil(*in.EpsilonRelMs * 1e6))
	if !in.EMinMain.Equal(lo.Add(-eps)) || !in.EMaxMain.Equal(hi.Add(eps)) || *in.WidthMs != float64(hi.Sub(lo)+2*eps)/1e6 {
		t.Errorf("main [%v, %v] width %v, want [%v, %v]", in.EMinMain, in.EMaxMain, *in.WidthMs, lo.Add(-eps), hi.Add(eps))
	}
	running := runjson.Injection{ID: "stop", Host: "worker-a", EMin: &lo}
	if err := toMain(&running, file); err != nil || running.EMinMain == nil || running.EMaxMain != nil || running.WidthMs != nil {
		t.Errorf("not observed: %+v, %v; want only eMinMain", running, err)
	}
	none := runjson.Injection{ID: "stop", Host: "worker-a"}
	if err := toMain(&none, file); err != nil || !none.EpsilonRelEmpty || none.EpsilonRelMs != nil {
		t.Errorf("no ends: %+v, %v; want epsilonRelEmpty", none, err)
	}
}
