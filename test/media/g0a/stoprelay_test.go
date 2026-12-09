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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	f := m01Host(t).
		on("container inspect --format {{json .State}} dravoip-g0a-relay-1", fixed(`{"Running":true,"Pid":`+relayPid+`}`, nil)).
		on("stop -t 10 dravoip-g0a-relay-1", func([]string) (string, string, error) {
			return "", "", os.WriteFile(filepath.Join(filepath.Dir(bin), "stopped"), nil, 0o644)
		})
	return f, bin
}

func TestRunStopRelay(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f, bin := stopRelayHost(t)
	d, _ := portBlockDeps(t, f, clk)
	d.pidwatch = bin
	dir := runDir(t)
	s, err := runTimed(t.Context(), d, dir, "r1", m01, "/bin/nftclock", []timed{{injectAfter, stopID, "stop-relay", ""}})
	if err != nil {
		t.Fatal(err)
	}
	callsInOrder(t, f.calls(), "container inspect --format {{json .State}} dravoip-g0a-relay-1", run("ua-b "), "connected",
		"sleep 8s", "stop -t 10 dravoip-g0a-relay-1", "call ended")
	if b, _ := os.ReadFile(bin + ".args"); string(b) != "-pid 4127 -- "+strings.Join(RelayArgs(topology.G0a().Relays[0]), " ")+"\n" {
		t.Errorf("pidwatch args %q", b)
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
	}
}
