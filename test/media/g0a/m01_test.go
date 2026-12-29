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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// m01Host is a fake host on which run r1 of M01 goes through.
func m01Host(t *testing.T) *fake { return newM01Host(t, nil) }

// newM01Host is m01Host. As with podman, a container exists from its run to
// its rm -f, or, when run with --rm, until it exits or is stopped. When
// killCheck is set, it is called as the client of the kamailio -c run is
// killed, which leaves that container running.
func newM01Host(t *testing.T, killCheck func()) *fake {
	var mu sync.Mutex
	exists, autoRm := map[string]bool{}, map[string]bool{}
	network := false
	name := func(args []string) string { return args[slices.Index(args, "--name")+1] }
	logs := func(args []string) (string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if !exists[args[1]] {
			return "", "", &containers.ExitError{Code: 125, Stderr: "no container with name or ID " + args[1]}
		}
		return "log\n", "", nil
	}
	f := cleanHost(t).
		on("image inspect --format {{.Id}} ", func(args []string) (string, string, error) { return fakeID(args[4]) + "\n", "", nil }).
		on("network create", func([]string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			network = true
			return "", "", nil
		}).
		on("network exists dravoip-g0a", func([]string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			if !network {
				return "", "", exit(1)
			}
			return "", "", nil
		}).
		on("network inspect --format {{.NetworkInterface}} dravoip-g0a", fixed("podman9\n", nil)).
		on("run ", func(args []string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			n, rm := name(args), slices.Contains(args, "--rm")
			switch {
			case args[1] == "-d":
				exists[n] = true
			case killCheck != nil:
				killCheck()
				exists[n], autoRm[n] = true, rm
				return "", "", errors.New("signal: killed")
			default:
				// It has exited.
				exists[n] = !rm
				return "config file ok\n", "", nil
			}
			return "", "", nil
		}).
		on("image inspect --format {{json .Config.Labels}} ", func(args []string) (string, string, error) {
			return imageLabels(args[4]), "", nil
		}).
		on("run --pull=never --name dravoip-g0a-inputs-pjsua", fixed(tarOf(t, pjsuaInputs), nil)).
		on("run --pull=never --name dravoip-g0a-inputs-rtpengine", fixed(tarOf(t, map[string]string{"sbom.txt": "libc6\n"}), nil)).
		on("logs ", logs).
		on("logs dravoip-g0a-relay-", fixed("Startup complete\n", nil)).
		on("logs dravoip-g0a-kamailio", fixed("G0-READY\n", nil)).
		on("logs dravoip-g0a-kamailio-check", logs).
		on("run --rm --pull=never --name dravoip-g0a-wrapper-check", fixed("", nil)).
		on("exec ", fixed("", nil)).
		on("wait ", fixed("0\n", nil)).
		on("unshare --rootless-netns cat /proc/net/snmp", fixed(snmpIdle, nil)).
		on("unshare --rootless-netns ip -s -j link show podman9", fixed(linkStats("0"), nil)).
		on("unshare --rootless-netns tcpdump --version", fixed("tcpdump version 4.99.5\nlibpcap version 1.10.5\n", nil)).
		on("unshare --rootless-netns ip -o link show podman9", fixed(strings.ReplaceAll(linkPromisc, "podman4", "podman9"), nil)).
		hostState("podman9", "0\n")
	// Teardown.
	return f.on("container exists", func(args []string) (string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if !exists[args[2]] {
			return "", "", exit(1)
		}
		return "", "", nil
	}).
		on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}}`, fixed("r1\n", nil)).
		on("container inspect --format {{.Image}} ", func(args []string) (string, string, error) {
			ref := RTPengineImage
			switch n := args[4]; {
			case strings.HasPrefix(n, "dravoip-g0a-ua-"):
				ref = PjsuaImage
			case strings.HasPrefix(n, "dravoip-g0a-kamailio"):
				ref = kamailiocfg.Image
			}
			return fakeID(ref) + "\n", "", nil
		}).
		on("stop -t 10 ", func(args []string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			if autoRm[args[3]] {
				delete(exists, args[3])
			}
			return "", "", nil
		}).
		on("rm -f ", func(args []string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			delete(exists, args[2])
			return "", "", nil
		}).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, fixed("r1\n", nil)).
		on("network rm dravoip-g0a", fixed("", nil)).
		on("ps -a --filter label=io.dravoip.run=r1", fixed("", nil)).
		on("network ls --filter label=io.dravoip.run=r1", fixed("", nil))
}

// m01Deps runs M01 against f with a fake tcpdump that plays a canned call
// before it listens, as it can be stopped at once after that, a waitCallEnd
// that returns at once and a sleep that only logs.
func m01Deps(t *testing.T, f *fake) deps {
	p := newPcapFile(t)
	p.call()
	p.byeOK()
	script := `trap 'echo "0 packets dropped by kernel" >&2; exit 0' INT
		echo "pid $$" >&2; cat "$2"
		echo "tcpdump: listening on $1, link-type EN10MB (Ethernet)" >&2; while :; do sleep 0.05; done`
	return deps{
		rt:   f.runtime(),
		tone: DefaultTone,
		td: Tcpdump{
			Command: func(bridge string) *exec.Cmd {
				f.event("capture start " + bridge)
				return exec.Command("sh", "-c", script, "sh", bridge, p.path)
			},
			Interrupt: func(pid int) error {
				f.event("capture stop")
				return syscall.Kill(pid, syscall.SIGINT)
			},
		},
		waitCallEnd: func(context.Context, string, netip.AddrPort, <-chan struct{}, time.Duration) (time.Time, error) {
			f.event("call ended")
			return time.Now(), nil
		},
		maxContainers: 8,
		records:       writeImageRecords(t),
		logWait:       time.Second,
		uaWait:        time.Second,
		now:           time.Now,
		sleep:         func(d time.Duration) { f.event("sleep " + d.String()) },
	}
}

func runDir(t *testing.T) string { return filepath.Join(t.TempDir(), "run") }

// fakeID is the image ID, as podman prints it, that the fake gives s.
func fakeID(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// runM01 is runSession for tests that need only its error.
func runM01(ctx context.Context, d deps, dir, runID string, c Call) error {
	_, err := runSession(ctx, d, topology.G0a(), dir, runID, c)
	return err
}

// callsInOrder fails unless the first call starting with each prefix comes after
// the previous one's.
func callsInOrder(t *testing.T, calls []string, prefixes ...string) {
	t.Helper()
	last := -1
	for _, p := range prefixes {
		i := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, p) })
		if i <= last {
			t.Errorf("%q at %d, not after %q; calls:\n%s", p, i, prefixes, strings.Join(calls, "\n"))
			return
		}
		last = i
	}
}

func run(name string) string { return "run -d --pull=never --name dravoip-g0a-" + name }

func TestRunM01Order(t *testing.T) {
	f := m01Host(t)
	dir := runDir(t)
	if err := runM01(t.Context(), m01Deps(t, f), dir, "r1", m01); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c,
		"ps -a --filter label=io.dravoip.tool=g0run", "image exists", "image inspect --format {{.Id}}", "network create",
		run("relay-1"), "network inspect --format {{.NetworkInterface}}", "capture start podman9",
		run("relay-2"), "logs dravoip-g0a-relay-1", "logs dravoip-g0a-relay-2",
		"run --pull=never --name dravoip-g0a-kamailio-check ", `container inspect --format {{index .Config.Labels "io.dravoip.run"}} dravoip-g0a-kamailio-check`,
		"rm -f dravoip-g0a-kamailio-check", run("kamailio "), "logs dravoip-g0a-kamailio",
		run("ua-b "), "exec dravoip-g0a-ua-b grep", "exec dravoip-g0a-ua-b sh -c kill -0",
		run("ua-a "), "exec dravoip-g0a-ua-a grep", "call ended",
		"exec dravoip-g0a-ua-a sh -c printf", "wait dravoip-g0a-ua-a",
		"exec dravoip-g0a-ua-b sh -c printf", "wait dravoip-g0a-ua-b",
		"sleep", "capture stop", "rm -f dravoip-g0a-relay-1", "network rm dravoip-g0a")
	for _, call := range c {
		if strings.HasPrefix(call, "run ") && !strings.Contains(call, " --label io.dravoip.run=r1 --label io.dravoip.tool=g0run ") {
			t.Errorf("run without the run labels: %s", call)
		}
	}
	_, digest, _ := strings.Cut(kamailiocfg.Image, "@")
	wantImages := RTPengineImage + " " + fakeID(RTPengineImage) + "\n" +
		kamailiocfg.Image + " " + fakeID(kamailiocfg.Image) + " " + digest + "\n" +
		PjsuaImage + " " + fakeID(PjsuaImage) + "\n"
	if b, err := os.ReadFile(filepath.Join(dir, "images.txt")); err != nil || string(b) != wantImages {
		t.Errorf("images.txt = %q, %v; want %q", b, err, wantImages)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "logs/kamailio-check.log")); err != nil || string(b) != "config file ok\n" {
		t.Errorf("logs/kamailio-check.log = %q, %v", b, err)
	}
	abs, _ := filepath.Abs(dir)
	argvHas(t, c, "run --pull=never --name dravoip-g0a-kamailio-check ",
		"--network none", "-v "+abs+"/kamailio:/cfg:ro", "-w /cfg", " -c -f /cfg/g0.cfg")
	argvHas(t, c, run("ua-a "), "--ip 10.77.10.21", "--userns=keep-id:uid=10001,gid=10001",
		"--tmpfs /run/pjsua:rw,size=256m,mode=1777", "-v "+abs+"/ua-a/out:/out", "-v "+abs+"/ua-a/in:/in:ro")
	if b, _ := os.ReadFile(filepath.Join(dir, "g0run.log")); !strings.Contains(string(b), "dravoip-g0a-ua-a quit, exit 0: ok") {
		t.Errorf("g0run.log has no exit code for ua-a:\n%s", b)
	}
}

// RunM01 and RunBeside write the config of the variant they are given.
func TestRunVariant(t *testing.T) {
	v := kamailiocfg.Variant{OfferFlags: []string{"direction=external"}}
	b := Call{Caller: "ua-c", Callee: "ua-d", Duration: m01.Duration}
	for name, run := range map[string]func(*containers.Runtime, string) (Session, error){
		"RunM01": func(rt *containers.Runtime, dir string) (Session, error) {
			return RunM01(t.Context(), rt, Tcpdump{}, topology.G0a(), dir, "r1", m01, v)
		},
		"RunBeside": func(rt *containers.Runtime, dir string) (Session, error) {
			return RunBeside(t.Context(), rt, Tcpdump{}, topology.G0a(), dir, "r1", m01, b, v)
		},
	} {
		dir := runDir(t)
		// The run ends where it would make its network.
		if _, err := run(m01Host(t).on("network create", fixed("", exit(1))).runtime(), dir); err == nil {
			t.Errorf("%s: no error without a network", name)
		}
		cfg, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-variant.cfg"))
		if err != nil || !strings.Contains(string(cfg), "direction=external") {
			t.Errorf("%s: g0-variant.cfg %q, %v; want direction=external", name, cfg, err)
		}
	}
}

// fakeClock is a clock in another zone that advances 1ms per reading and
// by each sleep.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Millisecond)
	return c.t
}

func (c *fakeClock) sleep(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestRunM01Session(t *testing.T) {
	clk := &fakeClock{t: time.Now().In(time.FixedZone("UTC+8", 8*3600))}
	f := m01Host(t)
	d := m01Deps(t, f)
	d.now, d.sleep = clk.now, clk.sleep
	d.waitCallEnd = func(context.Context, string, netip.AddrPort, <-chan struct{}, time.Duration) (time.Time, error) {
		return clk.now(), nil
	}
	dir := runDir(t)
	s, err := runSession(t.Context(), d, topology.G0a(), dir, "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	topo := topology.G0a()
	callee, _ := CalleeArgs(topo, m01)
	caller, _ := CallerArgs(topo, m01)
	want := map[string][]string{"dravoip-g0a-relay-1": RelayArgs(topo.Relays[0]), "dravoip-g0a-relay-2": RelayArgs(topo.Relays[1]),
		"dravoip-g0a-kamailio": KamailioArgs(false), "dravoip-g0a-ua-b": callee, "dravoip-g0a-ua-a": caller}
	all := slices.Concat(s.Setup.Containers, s.Call.UAs)
	if len(all) != len(want) || len(s.Call.UAs) != 2 {
		t.Errorf("containers %+v and UAs %+v, want %d in all and 2 UAs", s.Setup.Containers, s.Call.UAs, len(want))
	}
	for _, c := range all {
		if !strings.HasPrefix(c.Image, "sha256:") || len(c.Image) != 71 || !slices.Equal(c.Argv, want[c.Name]) {
			t.Errorf("%s: image %q, argv %q; want a sha256: ID and %q", c.Name, c.Image, c.Argv, want[c.Name])
		}
	}
	if s.Setup.Network != "dravoip-g0a" || s.Setup.Bridge != "podman9" {
		t.Errorf("network %q, bridge %q", s.Setup.Network, s.Setup.Bridge)
	}
	cp := s.Setup.Capture
	times := []time.Time{s.Start, cp.Start, s.Call.End, cp.SignalAt, cp.End, s.End}
	for i, tm := range times {
		if tm.IsZero() || tm.Location() != time.UTC || strings.Contains(tm.String(), "m=") {
			t.Errorf("time %d is %v, want a UTC time with no monotonic reading", i, tm)
		}
		if i > 0 && !tm.After(times[i-1]) {
			t.Errorf("times %v are not in order", times)
		}
	}
	if cp.SignalAt.Before(s.Call.End.Add(time.Second)) {
		t.Errorf("capture signaled at %v, before a second after the call ended at %v", cp.SignalAt, s.Call.End)
	}
	if cp.Stop.ExitCode != 0 || !cp.Stop.DropsKnown || !cp.Stop.Signaled || cp.Tcpdump != "4.99.5" || cp.Libpcap != "1.10.5" ||
		len(cp.Argv) == 0 || cp.Argv[0] != "sh" {
		t.Errorf("capture %+v", cp)
	}
	// Read when the capture starts and once more before it stops.
	if b, err := os.ReadFile(filepath.Join(dir, promiscFile)); err != nil || strings.Count(string(b), " on\n") < 2 {
		t.Errorf("%s = %q, %v", promiscFile, b, err)
	}

	// Cut short, the session still lists what started.
	f = m01Host(t).on("logs dravoip-g0a-kamailio", fixed("starting\n", nil))
	d = m01Deps(t, f)
	d.logWait = 300 * time.Millisecond
	s, err = runSession(t.Context(), d, topology.G0a(), runDir(t), "r1", m01)
	wantErr(t, err, "G0-READY")
	var names []string
	for _, c := range s.Setup.Containers {
		names = append(names, c.Name)
	}
	if want := []string{"dravoip-g0a-relay-1", "dravoip-g0a-relay-2", "dravoip-g0a-kamailio"}; !slices.Equal(names, want) || len(s.Call.UAs) > 0 {
		t.Errorf("containers %q and UAs %+v, want %q and none", names, s.Call.UAs, want)
	}
	if s.Start.IsZero() || s.End.IsZero() || s.Setup.Capture.End.IsZero() || !s.Call.End.IsZero() {
		t.Errorf("session %+v", s)
	}
}

// argvHas fails unless the first call starting with prefix has every part.
func argvHas(t *testing.T, calls []string, prefix string, parts ...string) {
	t.Helper()
	i := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
	if i < 0 {
		t.Fatalf("no call %q", prefix)
	}
	for _, p := range parts {
		if !strings.Contains(calls[i], p) {
			t.Errorf("%s lacks %q", calls[i], p)
		}
	}
}

func TestRunM01FragCounters(t *testing.T) {
	host := func() *fake {
		var n atomic.Int32
		return m01Host(t).on("unshare --rootless-netns cat /proc/net/snmp", func([]string) (string, string, error) {
			if n.Add(1) == 1 {
				return snmpIdle, "", nil
			}
			return snmpReassembled, "", nil
		})
	}
	f := host()
	dir := runDir(t)
	if err := runM01(t.Context(), m01Deps(t, f), dir, "r1", m01); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"capture/snmp-before.txt": snmpIdle, "capture/snmp-after.txt": snmpReassembled} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
	// Right before the capture starts and right after it stops, while the
	// bridge is still there.
	const bridge = "network inspect --format {{.NetworkInterface}}"
	var got []string
	for _, c := range f.calls() {
		for _, p := range []string{bridge, "unshare --rootless-netns cat", "capture start", "capture stop", "rm -f dravoip-g0a-relay-1"} {
			if strings.HasPrefix(c, p) {
				got = append(got, p)
			}
		}
	}
	want := []string{bridge, "unshare --rootless-netns cat", "capture start", "capture stop", "unshare --rootless-netns cat", "rm -f dravoip-g0a-relay-1"}
	if !slices.Equal(got, want) {
		t.Errorf("calls in order %q, want %q", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "g0run.log")); !strings.Contains(string(b), "record capture/snmp-after.txt: ok") {
		t.Errorf("g0run.log has no line for capture/snmp-after.txt:\n%s", b)
	}

	// A run that fails once the capture runs still reads them after it.
	f = host().on("logs dravoip-g0a-kamailio", fixed("starting\n", nil))
	d := m01Deps(t, f)
	d.logWait = 300 * time.Millisecond
	dir = runDir(t)
	wantErr(t, runM01(t.Context(), d, dir, "r1", m01), "G0-READY")
	if b, err := os.ReadFile(filepath.Join(dir, "capture/snmp-after.txt")); err != nil || string(b) != snmpReassembled {
		t.Errorf("capture/snmp-after.txt = %q, %v", b, err)
	}

	// Unread before, there is no capture; unread after, the run fails and
	// is still torn down.
	f = m01Host(t).on("unshare --rootless-netns cat /proc/net/snmp", fixed("", exit(125)))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "record capture/snmp-before.txt")
	if slices.ContainsFunc(f.calls(), func(c string) bool { return strings.HasPrefix(c, "capture start") }) {
		t.Error("the capture started without capture/snmp-before.txt")
	}
	var n atomic.Int32
	f = m01Host(t).on("unshare --rootless-netns cat /proc/net/snmp", func([]string) (string, string, error) {
		if n.Add(1) == 1 {
			return snmpIdle, "", nil
		}
		return "", "", exit(125)
	})
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "record capture/snmp-after.txt")
	callsInOrder(t, f.calls(), "capture stop", "rm -f dravoip-g0a-relay-1", "network rm dravoip-g0a")
}

func TestRunM01KamailioNotReady(t *testing.T) {
	f := m01Host(t).on("logs dravoip-g0a-kamailio", fixed("starting\n", nil))
	d := m01Deps(t, f)
	d.logWait = 300 * time.Millisecond
	wantErr(t, runM01(t.Context(), d, runDir(t), "r1", m01), "G0-READY")
	c := f.calls()
	if slices.ContainsFunc(c, func(s string) bool { return strings.HasPrefix(s, run("ua-")) }) {
		t.Error("a UA was started without Kamailio")
	}
	callsInOrder(t, c, "capture stop", "rm -f dravoip-g0a-relay-1", "network rm dravoip-g0a")
}

func TestRunM01UAExit(t *testing.T) {
	f := m01Host(t).on("wait dravoip-g0a-ua-b", fixed("137\n", nil))
	dir := runDir(t)
	wantErr(t, runM01(t.Context(), m01Deps(t, f), dir, "r1", m01), "dravoip-g0a-ua-b", "137")
	if b, _ := os.ReadFile(filepath.Join(dir, "g0run.log")); !strings.Contains(string(b), "dravoip-g0a-ua-b quit, exit 137: exited with 137") {
		t.Errorf("g0run.log has no exit code for ua-b:\n%s", b)
	}
}

// A failed run leaves something to analyze only once it claimed its
// directory.
func TestRunM01Claimed(t *testing.T) {
	missing := m01Host(t).on("image exists "+RTPengineImage, fixed("", exit(1)))
	dir := runDir(t)
	wantErr(t, runM01(t.Context(), m01Deps(t, missing), dir, "r1", m01), "is missing")
	if Claimed(dir, "r1") {
		t.Error("claimed after a failed check, before the run")
	}

	other := t.TempDir()
	if err := claim(other, "r0"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, runM01(t.Context(), m01Deps(t, m01Host(t)), other, "r1", m01), "not empty")
	if Claimed(other, "r1") {
		t.Error("claimed when another run had the directory")
	}

	failed := m01Host(t).on("wait dravoip-g0a-ua-b", fixed("137\n", nil))
	dir = runDir(t)
	wantErr(t, runM01(t.Context(), m01Deps(t, failed), dir, "r1", m01), "137")
	if !Claimed(dir, "r1") {
		t.Error("not claimed after a run that started and failed")
	}
}

func TestRunM01ByImageID(t *testing.T) {
	// The tags are rebuilt once the run has resolved them: what runs is
	// still the images resolved at the start.
	var resolved bool
	f := m01Host(t).on("image inspect --format {{.Id}} ", func(args []string) (string, string, error) {
		if resolved {
			return fakeID("new "+args[4]) + "\n", "", nil
		}
		return fakeID("old "+args[4]) + "\n", "", nil
	})
	f.on("network create", func([]string) (string, string, error) { resolved = true; return "", "", nil })
	f.on("container inspect --format {{.Image}} ", func(args []string) (string, string, error) {
		ref := RTPengineImage
		switch n := args[4]; {
		case strings.HasPrefix(n, "dravoip-g0a-ua-"):
			ref = PjsuaImage
		case strings.HasPrefix(n, "dravoip-g0a-kamailio"):
			ref = kamailiocfg.Image
		}
		return fakeID("old "+ref) + "\n", "", nil
	})
	if err := runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{RTPengineImage: fakeID("old " + RTPengineImage), PjsuaImage: fakeID("old " + PjsuaImage),
		kamailiocfg.Image: fakeID("old " + kamailiocfg.Image)}
	for _, c := range f.calls() {
		if !strings.HasPrefix(c, "run ") {
			continue
		}
		ref := RTPengineImage
		switch {
		case strings.Contains(c, "--name dravoip-g0a-ua-") || strings.Contains(c, "--name dravoip-g0a-inputs-pjsua"):
			ref = PjsuaImage
		case strings.Contains(c, "--name dravoip-g0a-kamailio"):
			ref = kamailiocfg.Image
		}
		if !strings.Contains(c, " "+ids[ref]+" ") || strings.Contains(c, ref) {
			t.Errorf("%s: want image %s, resolved from %s, not the reference", c, ids[ref], ref)
		}
	}
}

func TestRunM01ImageMismatch(t *testing.T) {
	f := m01Host(t).on("container inspect --format {{.Image}} dravoip-g0a-relay-2", fixed("other id\n", nil))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "dravoip-g0a-relay-2", "other id", fakeID(RTPengineImage))
	// The kamailio -c container is checked too.
	f = m01Host(t).on("container inspect --format {{.Image}} dravoip-g0a-kamailio-check", fixed("other id\n", nil))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "dravoip-g0a-kamailio-check", "other id")
}

func TestRunM01ImageEmpty(t *testing.T) {
	f := m01Host(t).on("container inspect --format {{.Image}} dravoip-g0a-relay-1", fixed("\n", nil))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "dravoip-g0a-relay-1 runs image ,")
}

func TestRunM01NoImageID(t *testing.T) {
	f := m01Host(t).on("image inspect --format {{.Id}} "+PjsuaImage, fixed("", exit(125)))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "record image IDs")
	if slices.ContainsFunc(f.calls(), func(c string) bool { return strings.HasPrefix(c, "network create") }) {
		t.Error("the run went on without the image IDs")
	}
}

func TestRunM01CheckCanceled(t *testing.T) {
	// The run is canceled once the kamailio -c container exists; it keeps
	// running, and down must stop it, save its log and remove it.
	ctx, cancel := context.WithCancel(t.Context())
	f := newM01Host(t, cancel)
	dir := runDir(t)
	if err := runM01(ctx, m01Deps(t, f), dir, "r1", m01); err == nil {
		t.Fatal("no error after the context was canceled")
	}
	callsInOrder(t, f.calls(), "run --pull=never --name dravoip-g0a-kamailio-check",
		`container inspect --format {{index .Config.Labels "io.dravoip.run"}} dravoip-g0a-kamailio-check`,
		"stop -t 10 dravoip-g0a-kamailio-check", "logs dravoip-g0a-kamailio-check", "rm -f dravoip-g0a-kamailio-check",
		"network rm dravoip-g0a")
	if b, err := os.ReadFile(filepath.Join(dir, "logs/dravoip-g0a-kamailio-check.log")); err != nil || string(b) != "log\n" {
		t.Errorf("kamailio -c log = %q, %v", b, err)
	}
}

func TestRunM01CheckForeign(t *testing.T) {
	// Another run's container took the name: the run fails, and its
	// container is left alone.
	f := m01Host(t).
		on("run --pull=never --name dravoip-g0a-kamailio-check", fixed("", &containers.ExitError{Code: 125, Stderr: "name is in use"})).
		on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}} dravoip-g0a-kamailio-check`, fixed("r0\n", nil))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "kamailio -c", "name is in use")
	if slices.Contains(f.calls(), "rm -f dravoip-g0a-kamailio-check") {
		t.Error("removed another run's kamailio -c container")
	}
}

func TestRunM01NetworkReplyLost(t *testing.T) {
	// podman created the network, but its reply was lost.
	var created bool
	f := m01Host(t).
		on("network create", func([]string) (string, string, error) {
			created = true
			return "", "", errors.New("signal: killed")
		}).
		on("network exists dravoip-g0a", func([]string) (string, string, error) {
			if !created {
				return "", "", exit(1)
			}
			return "", "", nil
		})
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "create network")
	callsInOrder(t, f.calls(), "network create", `network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, "network rm dravoip-g0a")

	// Not created at all: nothing to look at.
	f = m01Host(t).on("network create", fixed("", exit(125)))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "create network")
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "network inspect --format {{index .Labels") || strings.HasPrefix(c, "network rm") {
			t.Errorf("down touched a network that was never created: %s", c)
		}
	}
}

func TestRunM01CaptureEnded(t *testing.T) {
	// tcpdump writes the call up to the BYE and exits.
	p := newPcapFile(t)
	p.call()
	script := `echo "pid $$" >&2; echo "tcpdump: listening on $1, link-type EN10MB (Ethernet)" >&2; cat "$2"`
	f := m01Host(t)
	d := m01Deps(t, f)
	d.td.Command = func(bridge string) *exec.Cmd { return exec.Command("sh", "-c", script, "sh", bridge, p.path) }
	d.waitCallEnd = WaitCallEnd
	start := time.Now()
	err := runM01(t.Context(), d, runDir(t), "r1", m01)
	if took := time.Since(start); err == nil || !strings.Contains(err.Error(), "capture ended") || took > 10*time.Second {
		t.Errorf("runM01 = %v after %v; want the capture's end reported at once", err, took)
	}
}

func TestRunM01StepHangs(t *testing.T) {
	f := m01Host(t).hang("exec dravoip-g0a-ua-b grep")
	ok, err := within(10*time.Second, func() error { return runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01) })
	if !ok {
		t.Fatal("runM01 still waits")
	}
	wantErr(t, err, "dravoip-g0a-ua-b", "not within 1s")
	callsInOrder(t, f.calls(), "killed: exec dravoip-g0a-ua-b grep", "capture stop", "rm -f dravoip-g0a-relay-1", "network rm dravoip-g0a")
}

func TestRunM01LostLog(t *testing.T) {
	dir := runDir(t)
	f := m01Host(t).on("network create", func([]string) (string, string, error) {
		// From here on, g0run.log cannot be opened.
		log := filepath.Join(dir, "g0run.log")
		return "", "", errors.Join(os.Remove(log), os.Mkdir(log, 0o755))
	})
	wantErr(t, runM01(t.Context(), m01Deps(t, f), dir, "r1", m01), "g0run.log is incomplete")
}

func TestRunM01LogsArgv(t *testing.T) {
	dir := runDir(t)
	if err := runM01(t.Context(), m01Deps(t, m01Host(t)), dir, "r1", m01); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "g0run.log"))
	if err != nil {
		t.Fatal(err)
	}
	callee, _ := CalleeArgs(topology.G0a(), m01)
	caller, _ := CallerArgs(topology.G0a(), m01)
	for name, want := range map[string][]string{"dravoip-g0a-ua-b": callee, "dravoip-g0a-ua-a": caller} {
		_, after, ok := strings.Cut(string(b), name+" pjsua argv:\n")
		var got []string
		for l := range strings.Lines(after) {
			arg, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "\t")
			if !ok {
				break
			}
			got = append(got, arg)
		}
		if !ok || !slices.Equal(got, want) {
			t.Errorf("%s argv in g0run.log:\n got %q\nwant %q", name, got, want)
		}
	}
}

func TestRunM01MaxContainers(t *testing.T) {
	f := m01Host(t)
	if err := runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01); err != nil {
		t.Fatal(err)
	}
	live, most := 0, 0
	for _, c := range f.calls() {
		switch {
		case strings.HasPrefix(c, "run "):
			live++
			most = max(most, live)
		case strings.HasPrefix(c, "rm -f"):
			live--
		}
	}
	if most != 5 {
		t.Errorf("at most %d containers at once, want 5", most)
	}

	// The kamailio -c container counts while it runs.
	f = m01Host(t)
	d := m01Deps(t, f)
	d.maxContainers = 2
	wantErr(t, runM01(t.Context(), d, runDir(t), "r1", m01), "kamailio -c", "limit of 2")
	if slices.ContainsFunc(f.calls(), func(s string) bool { return strings.HasPrefix(s, "run --pull=never --name dravoip-g0a-kamailio-check") }) {
		t.Error("kamailio -c ran over the limit")
	}
	// Refused, it is not down's to look for; CheckClean looked once.
	if n := len(slices.DeleteFunc(f.calls(), func(s string) bool { return s != "container exists dravoip-g0a-kamailio-check" })); n != 1 {
		t.Errorf("%d checks for the kamailio -c container, want only CheckClean's", n)
	}

	f = m01Host(t)
	d = m01Deps(t, f)
	d.maxContainers = 4
	wantErr(t, runM01(t.Context(), d, runDir(t), "r1", m01), "limit of 4")
	if slices.ContainsFunc(f.calls(), func(s string) bool { return strings.HasPrefix(s, run("ua-a ")) }) {
		t.Error("ua-a started over the limit")
	}
	callsInOrder(t, f.calls(), "capture stop", "rm -f dravoip-g0a-relay-1", "network rm dravoip-g0a")
}

func TestRunM01Canceled(t *testing.T) {
	f := m01Host(t)
	d := m01Deps(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	d.waitCallEnd = func(ctx context.Context, _ string, _ netip.AddrPort, _ <-chan struct{}, _ time.Duration) (time.Time, error) {
		cancel()
		<-ctx.Done()
		return time.Time{}, ctx.Err()
	}
	if err := runM01(ctx, d, runDir(t), "r1", m01); err == nil {
		t.Fatal("no error after the context was canceled")
	}
	callsInOrder(t, f.calls(), "capture stop", "rm -f dravoip-g0a-relay-1", "network rm dravoip-g0a")
}

const (
	// ownedTimeout bounds the smoke test's check for leftovers.
	ownedTimeout = 10 * time.Second
	// analyzeMargin is the time left for Analyze and writing smoke.txt.
	analyzeMargin = 20 * time.Second
	// teardownBudget is kept after a test's run, since deferred calls do not
	// run when go test -timeout fires. Once the run's context ends, its
	// podman call is ended and returns within containers.WaitDelay, or
	// RunWaitDelay for a podman run, and its step returns, except
	// Capture.Start: aborting a capture that is not yet listening takes up
	// to 2*captureWait plus WaitDelay (the podman kill and the wait for the
	// wrapper), and leaves no capture for down to stop. The teardown's
	// podman calls, none of them a run, end teardownTimeout after it starts,
	// plus WaitDelay for the one cut then; the wait after the BYE (up to
	// 1 s) and Capture.Stop (as long as the abort) run within that time.
	// Then come the leftover check, also up to WaitDelay past its timeout,
	// and Analyze.
	teardownBudget = max(2*captureWait+containers.WaitDelay, containers.RunWaitDelay) + teardownTimeout + ownedTimeout +
		2*containers.WaitDelay + analyzeMargin
)

func TestTeardownBudget(t *testing.T) {
	// The wait after the BYE and Capture.Stop must fit in the teardown's
	// time for them not to add to it.
	stop := 2*captureWait + containers.WaitDelay // Capture.Stop or the abort in Capture.Start
	if time.Second+stop >= teardownTimeout {
		t.Errorf("the wait after the BYE and Capture.Stop, %v, do not fit in teardownTimeout, %v", time.Second+stop, teardownTimeout)
	}
	// The run's last step (the abort, or a cut podman run, which waits the
	// longest), the teardown and its cut call, the leftover check and its
	// cut call.
	worst := max(stop, containers.RunWaitDelay) + teardownTimeout + containers.WaitDelay + ownedTimeout + containers.WaitDelay
	if teardownBudget < worst+analyzeMargin {
		t.Errorf("teardownBudget %v leaves less than %v for Analyze after the worst teardown, %v", teardownBudget, analyzeMargin, worst)
	}
}

// runContext is ctx ending teardownBudget before a test's deadline, if it
// has one.
func runContext(ctx context.Context, deadline time.Time, ok bool) (context.Context, context.CancelFunc) {
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline.Add(-teardownBudget))
}

func TestRunContext(t *testing.T) {
	d := time.Now().Add(10 * time.Minute)
	ctx, cancel := runContext(t.Context(), d, true)
	defer cancel()
	if got, ok := ctx.Deadline(); !ok || !got.Equal(d.Add(-teardownBudget)) {
		t.Errorf("deadline %v, %v; want %v", got, ok, d.Add(-teardownBudget))
	}
	ctx, cancel = runContext(t.Context(), time.Time{}, false)
	defer cancel()
	if got, ok := ctx.Deadline(); ok {
		t.Errorf("deadline %v without a test deadline", got)
	}
}

func TestContainerSpecs(t *testing.T) {
	g := topology.G0a()
	labels := map[string]string{toolLabel: toolName, runLabel: "r1"}
	cfg := []containers.Mount{{Host: "/x/kamailio", Container: "/cfg", ReadOnly: true}}
	uaA, _ := g.UA("ua-a")
	for _, tc := range []struct {
		got, want containers.Spec
	}{{
		got: relaySpec(g, labels, g.Relays[1], ""),
		want: containers.Spec{Name: "dravoip-g0a-relay-2", Image: RTPengineImage, Labels: labels,
			Network: "dravoip-g0a", IP: netip.MustParseAddr("10.77.10.12"), Args: RelayArgs(g.Relays[1])},
	}, {
		got: kamailioSpec(g, "/x", labels, false),
		want: containers.Spec{Name: "dravoip-g0a-kamailio", Image: kamailiocfg.Image, Labels: labels,
			Network: "dravoip-g0a", IP: netip.MustParseAddr("10.77.10.5"), Mounts: cfg, Workdir: "/cfg",
			Args: []string{"-f", "/cfg/g0.cfg"}},
	}, {
		got: kamailioSpec(g, "/x", labels, true),
		want: containers.Spec{Name: "dravoip-g0a-kamailio-check", Image: kamailiocfg.Image, Labels: labels,
			Mounts: cfg, Workdir: "/cfg", Args: []string{"-c", "-f", "/cfg/g0.cfg"}},
	}, {
		got: UASpec(g, "/x", labels, uaA, []string{"--null-audio"}),
		want: containers.Spec{Name: "dravoip-g0a-ua-a", Image: PjsuaImage, Labels: labels,
			Network: "dravoip-g0a", IP: netip.MustParseAddr("10.77.10.21"), KeepID: true,
			Tmpfs: []string{"/run/pjsua:rw,size=256m,mode=1777"},
			Mounts: []containers.Mount{
				{Host: "/x/ua-a/out", Container: "/out"},
				{Host: "/x/ua-a/in", Container: "/in", ReadOnly: true},
			},
			Args: []string{"pjsua-wrapper", "/out", "--null-audio"}},
	}} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.want.Name, tc.got, tc.want)
		}
	}
}

// outsideTopology is a kind topology on G0a's network name, so that
// m01Host's names hold, with relay-1 at 10.89.1.3 outside the run.
func outsideTopology(t *testing.T) topology.Topology {
	t.Helper()
	k, err := topology.Kind("dravoip-g0a", netip.MustParsePrefix("10.89.1.0/24"), netip.MustParseAddrPort("10.89.1.3:25001"), 20000, 20255)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// outsideHost is m01Host with the network there before the run and a relay
// that answers NG pings.
func outsideHost(t *testing.T) *fake {
	return m01Host(t).
		on("network exists dravoip-g0a", fixed("", nil)).
		on("unshare --rootless-netns bash -c ", fixed("g0run d6:result4:ponge", nil))
}

func TestRunM01RelaysOutside(t *testing.T) {
	f := outsideHost(t)
	dir := runDir(t)
	if _, err := runSession(t.Context(), m01Deps(t, f), outsideTopology(t), dir, "r1", m01); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, "network inspect --format {{.NetworkInterface}} dravoip-g0a", "capture start podman9",
		"unshare --rootless-netns bash -c ", "run --pull=never --name dravoip-g0a-kamailio-check ", run("kamailio "),
		run("ua-b "), run("ua-a "), "call ended", "capture stop")
	for _, call := range c {
		for _, bad := range []string{"network create", "network rm", "logs dravoip-g0a-relay", run("relay")} {
			if strings.HasPrefix(call, bad) {
				t.Errorf("called podman %s with the relays outside", call)
			}
		}
	}
	argvHas(t, c, "unshare --rootless-netns bash -c ", " 10.89.1.3 25001 g0run d7:command4:pinge")
	argvHas(t, c, run("kamailio "), "--network dravoip-g0a", "--ip 10.89.1.205")
	argvHas(t, c, run("ua-a "), "--ip 10.89.1.221")
	if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-sets.cfg")); err != nil || !strings.Contains(string(b), `"1 == udp:10.89.1.3:25001"`) {
		t.Errorf("g0-sets.cfg = %q, %v; want a line \"1 == udp:10.89.1.3:25001\"", b, err)
	}
}

// TestRunBesideRelaysOutside: two calls at once through two relays on one
// node, each on its own ports.
func TestRunBesideRelaysOutside(t *testing.T) {
	k, err := topology.Kind("dravoip-g0a", netip.MustParsePrefix("10.89.1.0/24"), netip.MustParseAddrPort("10.89.1.3:25002"), 20256, 20511)
	if err == nil {
		k, err = k.AddRelay(netip.MustParseAddrPort("10.89.1.3:25001"), 20000, 20255)
	}
	if err != nil {
		t.Fatal(err)
	}
	f := outsideHost(t)
	dir := runDir(t)
	d := m01Deps(t, f)
	d.beside = &Call{"ua-c", "ua-d", m01.Duration}
	s, err := runSession(t.Context(), d, k, dir, "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c, "capture start podman9", "unshare --rootless-netns bash -c ", run("kamailio "),
		run("ua-b "), run("ua-d "), run("ua-a "), run("ua-c "), "call ended", "capture stop")
	if n := len(slices.DeleteFunc(slices.Clone(c), func(s string) bool { return s != "call ended" })); n != 2 {
		t.Errorf("%d call ends, want two", n)
	}
	var pings []string
	for _, call := range c {
		if strings.HasPrefix(call, "unshare --rootless-netns bash -c ") {
			pings = append(pings, call)
		}
	}
	for _, port := range []string{"25002", "25001"} {
		if !slices.ContainsFunc(pings, func(p string) bool { return strings.Contains(p, " 10.89.1.3 "+port+" g0run d7:command4:pinge") }) {
			t.Errorf("no NG ping to 10.89.1.3:%s in %q", port, pings)
		}
	}
	if len(pings) != 2 {
		t.Errorf("%d NG pings, want one to each relay", len(pings))
	}
	argvHas(t, c, run("ua-d "), "--ip 10.89.1.224")
	if len(s.Call.UAs) != 4 || s.Beside == nil {
		t.Errorf("UAs %+v, beside %v; want four and ua-c's call", s.Call.UAs, s.Beside)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-sets.cfg")); err != nil || !strings.Contains(string(b), `"2 == udp:10.89.1.3:25001"`) {
		t.Errorf("g0-sets.cfg = %q, %v; want a line \"2 == udp:10.89.1.3:25001\"", b, err)
	}
}

func TestRunM01OutsideRelaySilent(t *testing.T) {
	for name, answer := range map[string]reply{
		"silent":     fixed("", exit(124)),
		"not a pong": fixed("g0run d6:result5:errore", nil),
	} {
		t.Run(name, func(t *testing.T) {
			f := outsideHost(t).on("unshare --rootless-netns bash -c ", answer)
			_, err := runSession(t.Context(), m01Deps(t, f), outsideTopology(t), runDir(t), "r1", m01)
			if err == nil || !strings.Contains(err.Error(), "relay-1 did not answer an NG ping") {
				t.Errorf("runSession = %v, want relay-1 not answering", err)
			}
			for _, c := range f.calls() {
				if strings.HasPrefix(c, "run ") && strings.Contains(c, "kamailio") {
					t.Errorf("called podman %s without a pong", c)
				}
			}
		})
	}
}

func TestRunM01Adds(t *testing.T) {
	six := "dravoip-a\ndravoip-b\ndravoip-c\ndravoip-d\ndravoip-e\ndravoip-f\n"
	for _, tc := range []struct {
		name   string
		host   *fake
		t      topology.Topology
		extra  int
		beside bool
		want   string
	}{
		{"G0a", m01Host(t), topology.G0a(), 0, false, "this run adds 5,"},
		{"G0a and one more", m01Host(t), topology.G0a(), 1, false, "this run adds 6,"},
		{"G0a and a call beside", m01Host(t), topology.G0a(), 0, true, "this run adds 7,"},
		{"relays outside", outsideHost(t), outsideTopology(t), 0, false, "this run adds 3,"},
		{"relays outside and a call beside", outsideHost(t), outsideTopology(t), 0, true, "this run adds 5,"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := m01Deps(t, tc.host.on("ps --filter label=io.dravoip.tool=g0run", fixed(six, nil)))
			d.extra = tc.extra
			if tc.beside {
				d.beside = &Call{"ua-c", "ua-d", m01.Duration}
			}
			_, err := runSession(t.Context(), d, tc.t, runDir(t), "r1", m01)
			wantErr(t, err, tc.want)
		})
	}
}

// pjsua gets the UAs' passwords; the run directory, the session, run.json
// and the error of a UA that does not start do not.
func TestPasswordsNotRecorded(t *testing.T) {
	const secret = "zq-secret-7f3a"
	g := topology.G0a()
	g.Registrar, g.Realm = netip.MustParseAddr("10.77.10.40"), "voip.test"
	for i := range g.UAs {
		g.UAs[i].Auth = &topology.Auth{User: g.UAs[i].Name, Password: secret}
	}
	f, dir := m01Host(t), runDir(t)
	s, err := runSession(t.Context(), m01Deps(t, f), g, dir, "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	for _, ua := range []string{"ua-a ", "ua-b "} {
		argvHas(t, f.calls(), run(ua), "--password="+secret)
	}
	in := testSession()
	in.Call.UAs = s.Call.UAs
	r, err := json.Marshal(evidence(t, evidenceRunDir(t), in))
	if err != nil {
		t.Fatal(err)
	}
	session, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	f = m01Host(t).on(run("ua-b "), fixed("", exit(125)))
	_, err = runSession(t.Context(), m01Deps(t, f), g, runDir(t), "r1", m01)
	if err == nil {
		t.Fatal("no error from a UA that does not start")
	}
	texts := map[string]string{"run.json": string(r), "session": string(session), "error": err.Error()}
	if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		texts[p] = string(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for name, text := range texts {
		if strings.Contains(text, secret) {
			t.Errorf("%s has the password", name)
		}
	}
	for _, name := range []string{"run.json", "session", "error", filepath.Join(dir, "g0run.log")} {
		if !strings.Contains(texts[name], "--password=***") {
			t.Errorf("%s has no masked password:\n%s", name, texts[name])
		}
	}
}
