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
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// relayMAC answers the inspect of relay-1's MAC address.
const relayMAC = `container inspect --format {{(index .NetworkSettings.Networks "dravoip-g0a").MacAddress}} dravoip-g0a-relay-1`

func TestRunPinsRelay(t *testing.T) {
	f := m01Host(t).on(relayMAC, fixed("8a:1f:00:00:00:0b\n", nil)).
		on("run --pull=never --name dravoip-g0a-inputs-nft-helper", fixed(tarOf(t, map[string]string{"sbom.txt": nftHelperSBOM}), nil))
	d := m01Deps(t, f)
	d.nft, d.pin = true, true
	if err := runM01(t.Context(), d, runDir(t), "r1", m01); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	pin := "run --rm --pull=never --name dravoip-g0a-neigh-"
	callsInOrder(t, c, run("ua-b "), "exec dravoip-g0a-ua-b sh -c kill -0", pin+"ua-b ", run("ua-a "), pin+"ua-a ", "call ended")
	for _, ua := range []string{"ua-a", "ua-b"} {
		argvHas(t, c, pin+ua+" ", "--network container:dravoip-g0a-"+ua+" --cap-add NET_ADMIN ",
			" ip neigh replace 10.77.10.11 lladdr 8a:1f:00:00:00:0b nud permanent dev eth0")
	}
}

// relayPid is relay-1's host pid in the fakes.
const relayPid = "4127"

// fakePidwatch is pidwatch: it prints exited once the run stopped relay-1,
// which the fake podman marks by creating the file stopped, and on SIGTERM
// before that, running.
const fakePidwatch = `#!/bin/sh
echo "$@" > "$0.args"
stopped="${0%/*}/stopped"
end() {
	if [ -e "$stopped" ]; then echo exited 1764806408000000000 1764806408001500000; else echo running 1764806430000000000; fi
	exit 0
}
trap end TERM
echo "watching $2"
while [ ! -e "$stopped" ]; do sleep 0.01; done
end
`

// stopRelayHost is m01Host with relay-1 at pid relayPid in a fake /proc,
// and pidwatch at the returned path; podman stop of relay-1 makes pidwatch
// see the exit.
func stopRelayHost(t *testing.T) (*fake, string) {
	bin := filepath.Join(t.TempDir(), "pidwatch")
	writeFile(t, filepath.Dir(bin), "pidwatch", fakePidwatch)
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	old := procRoot
	t.Cleanup(func() { procRoot = old })
	procRoot = t.TempDir()
	if err := os.Mkdir(filepath.Join(procRoot, relayPid), 0o755); err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(RelayArgs(topology.G0a().Relays[0]), "\x00") + "\x00"
	writeFile(t, procRoot, relayPid+"/stat", relayPid+" (rtpengine) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 982211 20\n")
	writeFile(t, procRoot, relayPid+"/cmdline", argv)
	stopped := filepath.Join(filepath.Dir(bin), "stopped")
	exited := func() bool { _, err := os.Stat(stopped); return err == nil }
	f := m01Host(t).
		on("container inspect --format {{json .State}} dravoip-g0a-relay-1", func([]string) (string, string, error) {
			if exited() {
				return `{"Running":false,"Pid":0,"ExitCode":0,"Error":"","StartedAt":"2025-12-04T00:00:00.1Z","FinishedAt":"2025-12-04T00:00:08.002Z"}`, "", nil
			}
			return `{"Running":true,"Pid":` + relayPid + `,"StartedAt":"2025-12-04T00:00:00.1Z","FinishedAt":"0001-01-01T00:00:00Z"}`, "", nil
		}).
		on("stop -t 10 dravoip-g0a-relay-1", func([]string) (string, string, error) { return "", "", os.WriteFile(stopped, nil, 0o644) }).
		on("events --filter container=dravoip-g0a-relay-1 --filter event=died ", func([]string) (string, string, error) {
			if exited() {
				return "2025-12-04 00:00:08.003 +0000 UTC container died 3f2a (name=dravoip-g0a-relay-1)\n", "", nil
			}
			return "", "", nil
		})
	return f, bin
}

func TestRunStopRelay(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f, bin := stopRelayHost(t)
	d, _ := portBlockDeps(t, f, clk)
	d.pidwatch = bin
	dir := runDir(t)
	s, err := runTimed(t.Context(), d, dir, "r1", m01, "/bin/nftclock", []Timed{{InjectAfter, StopID, "stop-relay", ""}})
	if err != nil {
		t.Fatal(err)
	}
	callsInOrder(t, f.calls(), "container inspect --format {{json .State}} dravoip-g0a-relay-1", run("ua-b "), "connected",
		"sleep 8s", "stop -t 10 dravoip-g0a-relay-1", "call ended")
	polls := filepath.Join(dir, "injections/stop-polls.readings.txt")
	if b, _ := os.ReadFile(bin + ".args"); string(b) != "-pid 4127 -polls "+polls+" -- "+strings.Join(RelayArgs(topology.G0a().Relays[0]), " ")+"\n" {
		t.Errorf("pidwatch args %q, want -polls %s", b, polls)
	}
	if len(s.Call.Injections) != 1 {
		t.Fatalf("injections %+v, want the stop", s.Call.Injections)
	}
	in := s.Call.Injections[0]
	if !in.Observed || in.Kind != "stop-relay" || in.Observer != "pidwatch" || in.WidthMs == nil || *in.WidthMs != 1.5 ||
		in.Target == nil || in.Target.PID != 4127 || in.Target.StartTime != 982211 || !strings.HasPrefix(in.Target.Cmdline, "rtpengine --config-file=none ") {
		t.Errorf("stop %+v, target %+v; want it observed, 1.5 ms wide, on pid 4127 started at 982211", in, in.Target)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "injections/stop.readings.txt")); !strings.HasPrefix(string(b), "watching 4127\nexited ") {
		t.Errorf("readings %q", b)
	}
	if f := in.FinishedAt; f == nil || !f.Accepted || in.DiedEvent == nil || !*in.DiedEvent {
		t.Errorf("finishedAt %+v, died event %v; want it accepted and the event", f, in.DiedEvent)
	}
	for _, name := range []string{"relay-1-state.json", "relay-1-events.txt"} {
		if b, err := os.ReadFile(filepath.Join(dir, "injections", name)); err != nil || len(b) == 0 {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
}

func TestRunNoStop(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f, bin := stopRelayHost(t)
	d, _ := portBlockDeps(t, f, clk)
	d.pidwatch = bin
	s, err := runTimed(t.Context(), d, runDir(t), "r1", m01, "/bin/nftclock", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in := s.Call.Injections; len(in) != 1 || in[0].Observed || in[0].EMin == nil || in[0].EMax != nil ||
		in[0].NotObservedReason != "relay-1 still ran when pidwatch was ended" {
		t.Errorf("injections %+v, want the stop not observed, with eMin only", in)
	} else if f := in[0].FinishedAt; f == nil || f.Accepted || !f.Value.IsZero() || f.Reason != "it still runs" || in[0].DiedEvent == nil || *in[0].DiedEvent {
		t.Errorf("finishedAt %+v, died event %v; want none, as relay-1 runs, and no event", f, in[0].DiedEvent)
	}
}

// TestRelayExitRejected checks the FinishedAt rules a stopped relay can
// break: an exit code of -1, and a value outside the call.
func TestRelayExitRejected(t *testing.T) {
	t0 := time.Unix(1764806400, 0).UTC()
	for _, tc := range []struct {
		state, why string
	}{
		{`{"ExitCode":-1,"StartedAt":"2025-12-04T00:00:00Z","FinishedAt":"2025-12-04T00:00:08Z"}`, "exit code -1: the runtime found no exit file"},
		{`{"ExitCode":0,"StartedAt":"2025-12-04T00:00:00Z","FinishedAt":"2025-12-04T00:00:25Z"}`, "FinishedAt is not in the call"},
	} {
		f := newFake(t).on("container inspect --format {{json .State}} dravoip-g0a-relay-1", fixed(tc.state, nil)).
			on("events ", fixed("", nil))
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "injections"), 0o755); err != nil {
			t.Fatal(err)
		}
		r := &runner{d: deps{now: time.Now}, t: topology.G0a(),
			session: &session{rt: f.runtime(), dir: dir, now: time.Now, mask: hostPaths(dir), callEnd: t0.Add(20 * time.Second)}}
		r.rec.Call.Connect = t0.Add(time.Second)
		var in runjson.Injection
		if err := r.relayExit(t.Context(), &in); err != nil {
			t.Fatal(err)
		}
		if f := in.FinishedAt; f == nil || f.Accepted || f.Reason != tc.why {
			t.Errorf("state %s: finishedAt %+v, want it rejected for %q", tc.state, f, tc.why)
		}
	}
}

func TestRunItemM20StopRelay(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f, bin := stopRelayHost(t)
	f.on(relayMAC, fixed("8a:1f:00:00:00:0b\n", nil))
	d, _ := portBlockDeps(t, f, clk)
	s, err := runItem(t.Context(), d, runDir(t), "r1", m01, Bins{Nftclock: "/bin/nftclock", Pidwatch: bin}, "M20", "stop-relay", 0)
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	pin := "run --rm --pull=never --name dravoip-g0a-neigh-"
	callsInOrder(t, c, run("ua-b "), pin+"ua-b ", run("ua-d "), run("ua-a "), pin+"ua-a ", run("ua-c "), "connected",
		"sleep 8s", "stop -t 10 dravoip-g0a-relay-1", "call ended")
	if slices.ContainsFunc(c, func(s string) bool { return strings.Contains(s, "--name dravoip-g0a-nft-helper ") }) {
		t.Error("an nft-helper ran in relay-1's netns")
	}
	if n := len(slices.DeleteFunc(c, func(s string) bool { return s != "call ended" })); n != 2 {
		t.Errorf("%d call ends, want ua-a's and ua-c's", n)
	}
	if in := s.Call.Injections; len(in) != 1 || !in[0].Observed || in[0].Kind != "stop-relay" {
		t.Errorf("injections %+v, want the stop", in)
	}
}

// TestUAEnv checks that g0run sets only the wrapper's pause and kill
// variables in a UA, and so never PJSUA_SEND_HOOK.
func TestUAEnv(t *testing.T) {
	for _, item := range [][2]string{{"T6", "kill"}, {"T8", "1.5s"}, {"M20", "stop-relay"}} {
		f, bin := stopRelayHost(t)
		f.on(relayMAC, fixed("8a:1f:00:00:00:0b\n", nil))
		if item[0] == "T6" {
			f.on("wait dravoip-g0a-ua-b", fixed("137\n", nil))
		}
		d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
		if _, err := runItem(t.Context(), d, runDir(t), "r1", m01, Bins{Nftclock: "/bin/nftclock", Pidwatch: bin}, item[0], item[1], 0); err != nil {
			t.Fatalf("%q: %v", item, err)
		}
		for _, call := range f.calls() {
			if !strings.HasPrefix(call, "run -d --pull=never --name dravoip-g0a-ua-") {
				continue
			}
			for _, e := range strings.Split(call, " -e ")[1:] {
				if k, _, _ := strings.Cut(e, "="); !slices.Contains([]string{"PJSUA_PAUSE_AT_MS", "PJSUA_PAUSE_FOR_MS", killAt, ConnectFileEnv}, k) {
					t.Errorf("%q: a UA runs with %s", item, k)
				}
			}
		}
	}
}

func TestRunItemStopVariants(t *testing.T) {
	for _, tc := range []struct {
		caseID, variant string
		order           []string // calls after ua-c starts
		duration        string   // in ua-a's argv
		kinds           []runjson.InjectionKind
	}{
		{"T3", "no-stop", []string{"connected", "call ended", "stop -t 10 dravoip-g0a-relay-1"}, "--duration=20", []runjson.InjectionKind{"stop-relay"}},
		{"T3", "late-stop", []string{"connected", "sleep 18s", "stop -t 10 dravoip-g0a-relay-1", "call ended"}, "--duration=20", []runjson.InjectionKind{"stop-relay"}},
		{"T4", "", []string{"connected", "sleep 8s", "stop -t 10 dravoip-g0a-relay-1", "call ended"}, "--duration=10", []runjson.InjectionKind{"stop-relay"}},
		{"T2", "", []string{"connected", "sleep 6.5s", "pause dravoip-g0a-relay-1", "sleep 600ms", "unpause dravoip-g0a-relay-1", "sleep 900ms",
			"stop -t 10 dravoip-g0a-relay-1", "call ended"}, "--duration=20", []runjson.InjectionKind{"stop-relay"}},
		{"T5", "stop-relay", []string{"connected", "sleep 3s", "sleep 5s", "stop -t 10 dravoip-g0a-relay-1", "call ended"}, "--duration=20",
			[]runjson.InjectionKind{"pre-block", "stop-relay"}},
	} {
		f, bin := stopRelayHost(t)
		f.on(relayMAC, fixed("8a:1f:00:00:00:0b\n", nil)).
			on("pause dravoip-g0a-relay-1", fixed("", nil)).on("unpause dravoip-g0a-relay-1", fixed("", nil))
		d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
		s, err := runItem(t.Context(), d, runDir(t), "r1", m01, Bins{Nftclock: "/bin/nftclock", Pidwatch: bin}, tc.caseID, tc.variant, 0)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.caseID, tc.variant, err)
		}
		c := f.calls()
		callsInOrder(t, c, append([]string{run("ua-c ")}, tc.order...)...)
		argvHas(t, c, run("ua-a "), tc.duration+" ")
		argvHas(t, c, run("ua-c "), "--duration=20 ")
		var kinds []runjson.InjectionKind
		for _, in := range s.Call.Injections {
			kinds = append(kinds, in.Kind)
		}
		if !slices.Equal(kinds, tc.kinds) {
			t.Errorf("%s %s: injections %q, want %q", tc.caseID, tc.variant, kinds, tc.kinds)
		}
	}
}

func TestRunItemT9(t *testing.T) {
	f, bin := stopRelayHost(t)
	f.on(relayMAC, fixed("8a:1f:00:00:00:0b\n", nil)).
		on("run --rm --pull=never --name dravoip-g0a-injector ", fixed("sent 501 80160 1764806408100000000\nsent 502 80320 1764806408120000000\n", nil))
	d, _ := portBlockDeps(t, f, &fakeClock{t: time.Unix(1764806400, 0)})
	// relay-1's RTP to ua-b, the last with SSRC 4660, sequence number 500
	// and timestamp 80000.
	p := newPcapFile(t)
	p.udp(netip.MustParseAddrPort("10.77.10.11:20040"), netip.MustParseAddrPort("10.77.10.22:4000"),
		[]byte{0x80, 0, 0x01, 0xf3, 0, 0x01, 0x37, 0xe0, 0, 0, 0x12, 0x34, 0xff, 0xff})
	p.udp(netip.MustParseAddrPort("10.77.10.11:20040"), netip.MustParseAddrPort("10.77.10.22:4000"),
		[]byte{0x80, 0, 0x01, 0xf4, 0, 0x01, 0x38, 0x80, 0, 0, 0x12, 0x34, 0xff, 0xff})
	captures(&d, p)
	bins := Bins{Pidwatch: bin, Injector: bin}
	s, err := runItem(t.Context(), d, runDir(t), "r1", m01, bins, "T9", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, "connected", "sleep 8s", "stop -t 10 dravoip-g0a-relay-1", "run --rm --pull=never --name dravoip-g0a-injector ", "call ended")
	a, _ := topology.G0a().UA("ua-a")
	argvHas(t, c, "run --rm --pull=never --name dravoip-g0a-injector ", "--cap-add NET_RAW ",
		fmt.Sprintf(" injector forge -from 10.77.10.11:20040 -to 10.77.10.22:4000 -ssrc 4660 -seq 500 -ts 80000 -duration 10s -freq %v", tone.Frequencies[a.Tone]))
	var kinds []runjson.InjectionKind
	for _, in := range s.Call.Injections {
		kinds = append(kinds, in.Kind)
	}
	if want := []runjson.InjectionKind{"forged-rtp", "stop-relay"}; !slices.Equal(kinds, want) {
		t.Errorf("injections %q, want %q", kinds, want)
	}
}

func TestPidwatchStop(t *testing.T) {
	target := runjson.Target{PID: 7}
	for _, tc := range []struct {
		out      string
		err      error
		observed bool
		eMin     bool
		why      string
	}{
		{"watching 7\nexited 1000 2000\n", nil, true, true, ""},
		{"watching 7\nrunning 1000\n", nil, false, true, "relay-1 still ran when pidwatch was ended"},
		{"watching 7\nexited 2000 1000\n", nil, false, false, `pidwatch printed "exited 2000 1000"`},
		{"", errors.New("exit status 1"), false, false, `pidwatch printed "" (exit status 1): no pidfd`},
	} {
		in := PidwatchStop(tc.out, "no pidfd\n", tc.err, "worker-a", target)
		if in.Observed != tc.observed || (in.EMin != nil) != tc.eMin || !strings.HasPrefix(in.NotObservedReason, tc.why) ||
			in.Host != "worker-a" || in.Clock != "CLOCK_REALTIME@worker-a" || *in.Target != target || in.Kind != "stop-relay" {
			t.Errorf("%q: %+v", tc.out, in)
		}
	}
}

func TestInjectorSends(t *testing.T) {
	for _, tc := range []struct {
		out      string
		err      error
		observed bool
		why      string
	}{
		{"sent 1 160 1000\nsent 2 320 21000\nsent 3 480 41000\n", nil, true, ""},
		{"sent 1 160 1000\n", nil, false, "1 packets sent"},
		{"", errors.New("no SDP"), false, "no SDP"},
	} {
		in := InjectorSends("foreign", "foreign-rtp", []byte(tc.out), tc.err, "ua-2")
		if in.Observed != tc.observed || in.NotObservedReason != tc.why || in.Host != "ua-2" || in.Readings != "foreign-readings" {
			t.Errorf("%q: %+v", tc.out, in)
		}
		if in.Observed && (in.EMin.UnixNano() != 1000 || in.EMax.UnixNano() != 21000) {
			t.Errorf("%q: [%v, %v], want the first two sends", tc.out, in.EMin, in.EMax)
		}
	}
}

// An injector that exits with an error and prints a bad send gives a
// reason of two errors; run.json takes it, on one line.
func TestInjectorSendsWritten(t *testing.T) {
	f, err := os.Open("../runjson/testdata/g0a-t3-no-stop.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	// The run's stop was not observed either; it takes the injector's reason.
	in := InjectorSends("stop", "stop-relay", []byte("sent 1 160 x\n"), errors.New("exit status 1"), "g0a-host")
	r.Injections[0].NotObservedReason = in.NotObservedReason
	dir := t.TempDir()
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatalf("WriteRunJSON with reason %q: %v", in.NotObservedReason, err)
	}
	if want := `exit status 1; strconv.ParseInt: parsing "x": invalid syntax`; in.NotObservedReason != want {
		t.Errorf("reason %q, want %q", in.NotObservedReason, want)
	}
}

func TestParseMark(t *testing.T) {
	m, err := ParseMark([]byte("mark before 1000 2000\n"), "before")
	if err != nil || m.ID != "mark-before" || m.Side != "before" || m.SentAt.UnixNano() != 1000 {
		t.Errorf("ParseMark = %+v, %v", m, err)
	}
	for _, out := range []string{"", "mark after 1000 2000\n", "mark before x 2000\n"} {
		if _, err := ParseMark([]byte(out), "before"); err == nil {
			t.Errorf("ParseMark(%q): no error", out)
		}
	}
}
