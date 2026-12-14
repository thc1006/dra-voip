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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeStopper is a capture that logs its stop to f and returns res and err.
type fakeStopper struct {
	f   *fake
	res StopResult
	err error
}

func (s fakeStopper) Stop() (StopResult, error) {
	s.f.event("capture stop")
	return s.res, s.err
}

var stopped = StopResult{DropsKnown: true, Stderr: "tcpdump: listening on podman4\n0 packets dropped by kernel\n"}

// downHost is a fake host on which every container of run r1 exists.
func downHost(t *testing.T) *fake {
	return hostStateFake(t, "absent\n").
		on("container exists", fixed("", nil)).
		on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}}`, fixed("r1\n", nil)).
		on("logs ", func(args []string) (string, string, error) { return "out of " + args[1] + "\n", "", nil }).
		on("stop -t 10 ", fixed("", nil)).
		on("rm -f ", fixed("", nil)).
		on("network exists dravoip-g0a", fixed("", nil)).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, fixed("r1\n", nil)).
		on("network rm dravoip-g0a", fixed("", nil)).
		on("ps -a --filter label=io.dravoip.run=r1", fixed("", nil)).
		on("network ls --filter label=io.dravoip.run=r1", fixed("", nil)).
		on("unshare --rootless-netns cat /proc/net/snmp", fixed(snmpIdle, nil)).
		on("unshare --rootless-netns ip -s -j link show podman4", fixed(linkStats("0"), nil))
}

// downSession is run r1 with relay-1 and kamailio started on dravoip-g0a.
func downSession(t *testing.T, f *fake) *session {
	dir := t.TempDir()
	for _, d := range []string{"logs", "capture"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := &session{rt: f.runtime(), runID: "r1", dir: dir, now: time.Now, networks: []string{"dravoip-g0a"},
		containers: []string{"dravoip-g0a-relay-1", "dravoip-g0a-kamailio"}, capture: fakeStopper{f, stopped, nil}}
	s.rec.Setup.Bridge = "podman4"
	return s
}

// index is where call is in calls; it must be there.
func index(t *testing.T, calls []string, call string) int {
	t.Helper()
	i := slices.Index(calls, call)
	if i < 0 {
		t.Fatalf("no call %q in %q", call, calls)
	}
	return i
}

func TestDownOrder(t *testing.T) {
	f := downHost(t)
	s := downSession(t, f)
	if err := down(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	stop := index(t, c, "capture stop")
	// Logs after the stop, so that what the process wrote while it shut
	// down is in them.
	for _, n := range s.containers {
		st, l, rm := index(t, c, "stop -t 10 "+n), index(t, c, "logs "+n), index(t, c, "rm -f "+n)
		if !slices.IsSorted([]int{stop, st, l, rm, index(t, c, "network rm dravoip-g0a")}) {
			t.Errorf("%s: capture stop %d, stop %d, logs %d, rm %d, network rm after; calls %q", n, stop, st, l, rm, c)
		}
	}
	if last := c[len(c)-2:]; last[0] != "ps -a --filter label=io.dravoip.run=r1 --format {{.Names}}" {
		t.Errorf("last calls %q, want the run's leftovers listed", last)
	}
	for name, want := range map[string]string{
		"logs/dravoip-g0a-relay-1.log":  "out of dravoip-g0a-relay-1\n",
		"logs/dravoip-g0a-kamailio.log": "out of dravoip-g0a-kamailio\n",
		"capture/tcpdump.stderr":        "tcpdump: listening on podman4\n0 packets dropped by kernel\n",
		"capture/tcpdump.exit":          "0\n",
	} {
		if b, err := os.ReadFile(filepath.Join(s.dir, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
}

func TestDownWaitsAfterCallEnd(t *testing.T) {
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		callEnd time.Time
		want    []time.Duration
	}{
		{"just ended", now.Add(-300 * time.Millisecond), []time.Duration{700 * time.Millisecond}},
		{"ended a while ago", now.Add(-900 * time.Millisecond), []time.Duration{100 * time.Millisecond}},
		{"ended long ago", now.Add(-2 * time.Second), nil},
		{"did not end", time.Time{}, nil},
	} {
		f := downHost(t)
		s := downSession(t, f)
		var slept []time.Duration
		s.now, s.callEnd = func() time.Time { return now }, tc.callEnd
		s.sleep = func(d time.Duration) {
			f.event("sleep")
			slept = append(slept, d)
		}
		if err := down(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(slept, tc.want) {
			t.Errorf("%s: slept %v, want %v", tc.name, slept, tc.want)
		}
		if tc.want != nil && index(t, f.calls(), "sleep") > index(t, f.calls(), "capture stop") {
			t.Errorf("%s: slept after the capture stopped: %q", tc.name, f.calls())
		}
		b, _ := os.ReadFile(filepath.Join(s.dir, "g0run.log"))
		logged := tc.want != nil && strings.Contains(string(b), fmt.Sprintf(" waiting %v after the BYE response before stopping the capture\n", tc.want[0]))
		if logged != (tc.want != nil) || (tc.want == nil && strings.Contains(string(b), " waiting ")) {
			t.Errorf("%s: g0run.log:\n%s", tc.name, b)
		}
	}
}

func TestDownCaptureLog(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop fakeStopper
		want string
	}{
		{"counted", fakeStopper{res: stopped}, "capture stopped: exit 0, kernel drops 0\n"},
		{"no count", fakeStopper{res: StopResult{Stderr: "pid 7\n"}}, "capture stopped: exit 0, kernel drops unknown\n"},
		{"not stopped", fakeStopper{err: errors.New("still running")}, ""},
	} {
		f := downHost(t)
		s := downSession(t, f)
		tc.stop.f = f
		s.capture = tc.stop
		_ = down(t.Context(), s)
		b, _ := os.ReadFile(filepath.Join(s.dir, "g0run.log"))
		got := ""
		if _, l, ok := strings.Cut(string(b), " capture stopped"); ok {
			got = "capture stopped" + l[:strings.Index(l, "\n")+1]
		}
		_, err := os.Stat(filepath.Join(s.dir, "capture/tcpdump.exit"))
		if got != tc.want || (tc.want == "") != errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: g0run.log has %q, want %q; tcpdump.exit: %v", tc.name, got, tc.want, err)
		}
	}
}

func TestDownOnlyOwn(t *testing.T) {
	f := downHost(t).on("ps -a --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a-old\n", nil))
	if err := down(t.Context(), downSession(t, f)); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls() {
		if strings.Contains(c, "dravoip-g0a-old") {
			t.Errorf("down touched another run: %s", c)
		}
	}
}

func TestDownStartFailed(t *testing.T) {
	// run -d can create the container and then fail to start it.
	f := downHost(t)
	s := downSession(t, f)
	s.containers = []string{"dravoip-g0a-relay-1"}
	if err := down(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	index(t, f.calls(), "logs dravoip-g0a-relay-1")
	index(t, f.calls(), "rm -f dravoip-g0a-relay-1")
}

func TestDownForeignRunLabel(t *testing.T) {
	f := downHost(t).on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}} dravoip-g0a-kamailio`, fixed("r0\n", nil))
	s := downSession(t, f)
	err := down(t.Context(), s)
	wantErr(t, err, "dravoip-g0a-kamailio", "podman rm -f dravoip-g0a-kamailio")
	for _, c := range f.calls() {
		if regexp.MustCompile(`^(logs|stop|rm) .*dravoip-g0a-kamailio$`).MatchString(c) {
			t.Errorf("down touched another run's container: %s", c)
		}
	}
	b, _ := os.ReadFile(filepath.Join(s.dir, "g0run.log"))
	if !strings.Contains(string(b), "podman rm -f dravoip-g0a-kamailio") {
		t.Errorf("g0run.log does not say how to remove it:\n%s", b)
	}
}

// TestDownNotCreated: a network and a container that this run tried to
// create but that do not exist are left alone.
func TestDownNotCreated(t *testing.T) {
	f := downHost(t).on("container exists dravoip-g0a-kamailio", fixed("", exit(1))).
		on("container exists --external dravoip-g0a-kamailio", fixed("", exit(1))).
		on("network exists dravoip-g0a", fixed("", exit(1)))
	s := downSession(t, f)
	if err := down(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "network rm") || strings.HasPrefix(c, "network inspect") || c == "logs dravoip-g0a-kamailio" || c == "rm -f dravoip-g0a-kamailio" {
			t.Errorf("down touched something it did not create: %s", c)
		}
	}
}

// TestDownNetworks: the networks go in the reverse of their creation,
// after every container.
func TestDownNetworks(t *testing.T) {
	f := downHost(t).on("network exists dravoip-g0a-nat", fixed("", nil)).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a-nat`, fixed("r1\n", nil)).
		on("network rm dravoip-g0a-nat", fixed("", nil))
	s := downSession(t, f)
	s.networks = append(s.networks, "dravoip-g0a-nat")
	if err := down(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	rm, nat, g0a := index(t, c, "rm -f dravoip-g0a-relay-1"), index(t, c, "network rm dravoip-g0a-nat"), index(t, c, "network rm dravoip-g0a")
	if rm > nat || nat > g0a {
		t.Errorf("rm relay-1 %d, network rm of the NAT's %d and of G0a's %d; calls %q", rm, nat, g0a, c)
	}
}

func TestDownForeignNetwork(t *testing.T) {
	// Another run's network, which this run's create failed on.
	f := downHost(t).on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, fixed("r0\n", nil))
	wantErr(t, down(t.Context(), downSession(t, f)), "podman network rm dravoip-g0a")
	if slices.Contains(f.calls(), "network rm dravoip-g0a") {
		t.Error("down removed another run's network")
	}
}

func TestDownKeepsGoing(t *testing.T) {
	f := downHost(t).on("stop -t 10 dravoip-g0a-relay-1", fixed("", errors.New("boom")))
	s := downSession(t, f)
	err := down(t.Context(), s)
	wantErr(t, err, "dravoip-g0a-relay-1", "boom")
	index(t, f.calls(), "rm -f dravoip-g0a-kamailio")
	index(t, f.calls(), "network rm dravoip-g0a")
	// The log of the container that did not stop is kept.
	if b, err := os.ReadFile(filepath.Join(s.dir, "logs/dravoip-g0a-relay-1.log")); err != nil || string(b) != "out of dravoip-g0a-relay-1\n" {
		t.Errorf("relay-1 log = %q, %v", b, err)
	}
}

func TestDownLogError(t *testing.T) {
	for name, spoil := range map[string]func(log string) error{
		"open":  func(log string) error { return os.Mkdir(log, 0o755) },
		"write": func(log string) error { return os.Symlink("/dev/full", log) },
	} {
		s := downSession(t, downHost(t))
		if err := spoil(filepath.Join(s.dir, "g0run.log")); err != nil {
			t.Fatal(err)
		}
		if err := down(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if s.logErr == nil {
			t.Errorf("%s: no error kept for g0run.log", name)
		}
	}
}

func TestNewRunID(t *testing.T) {
	id := NewRunID()
	if !regexp.MustCompile(`^\d{8}T\d{6}Z-[0-9a-f]{4}$`).MatchString(id) {
		t.Errorf("NewRunID() = %q", id)
	}
}

func TestDownStorageOnly(t *testing.T) {
	// Kamailio's creation was cut short: libpod does not know it, storage
	// does. down says how to remove it and leaves it.
	f := downHost(t).on("container exists dravoip-g0a-kamailio", fixed("", exit(1))).
		on("container exists --external dravoip-g0a-kamailio", fixed("", nil))
	wantErr(t, down(t.Context(), downSession(t, f)), "dravoip-g0a-kamailio", "podman rm -f dravoip-g0a-kamailio")
	if slices.Contains(f.calls(), "rm -f dravoip-g0a-kamailio") {
		t.Error("down removed a container whose label it cannot read")
	}
}
