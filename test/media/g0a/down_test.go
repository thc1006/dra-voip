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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// downHost is a fake host on which every container of run r1 exists.
func downHost(t *testing.T) *fake {
	return newFake(t).
		on("container exists", fixed("", nil)).
		on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}}`, fixed("r1\n", nil)).
		on("logs ", func(args []string) (string, string, error) { return "out of " + args[1] + "\n", "", nil }).
		on("stop -t 10 ", fixed("", nil)).
		on("rm -f ", fixed("", nil)).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, fixed("r1\n", nil)).
		on("network rm dravoip-g0a", fixed("", nil)).
		on("ps -a --filter label=io.dravoip.run=r1", fixed("", nil)).
		on("network ls --filter label=io.dravoip.run=r1", fixed("", nil))
}

// downSession is run r1 with relay-1 and kamailio started on dravoip-g0a.
func downSession(t *testing.T, f *fake) *session {
	dir := t.TempDir()
	for _, d := range []string{"logs"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &session{rt: f.runtime(), runID: "r1", dir: dir, now: time.Now, network: "dravoip-g0a",
		containers: []string{"dravoip-g0a-relay-1", "dravoip-g0a-kamailio"}}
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
	for _, n := range s.containers {
		l, st, rm := index(t, c, "logs "+n), index(t, c, "stop -t 10 "+n), index(t, c, "rm -f "+n)
		if !slices.IsSorted([]int{l, st, rm, index(t, c, "network rm dravoip-g0a")}) {
			t.Errorf("%s: logs %d, stop %d, rm %d, network rm after; calls %q", n, l, st, rm, c)
		}
	}
	if last := c[len(c)-2:]; last[0] != "ps -a --filter label=io.dravoip.run=r1 --format {{.Names}}" {
		t.Errorf("last calls %q, want the run's leftovers listed", last)
	}
	for name, want := range map[string]string{
		"logs/dravoip-g0a-relay-1.log":  "out of dravoip-g0a-relay-1\n",
		"logs/dravoip-g0a-kamailio.log": "out of dravoip-g0a-kamailio\n",
	} {
		if b, err := os.ReadFile(filepath.Join(s.dir, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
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

// TestDownNotCreated: a network that create failed on, maybe someone
// else's, and a container that run -d never created are left alone.
func TestDownNotCreated(t *testing.T) {
	f := downHost(t).on("container exists dravoip-g0a-kamailio", fixed("", exit(1)))
	s := downSession(t, f)
	s.network = ""
	if err := down(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls() {
		if strings.HasPrefix(c, "network rm") || strings.HasPrefix(c, "network inspect") || c == "logs dravoip-g0a-kamailio" || c == "rm -f dravoip-g0a-kamailio" {
			t.Errorf("down touched something it did not create: %s", c)
		}
	}
}

func TestDownKeepsGoing(t *testing.T) {
	f := downHost(t).on("stop -t 10 dravoip-g0a-relay-1", fixed("", errors.New("boom")))
	err := down(t.Context(), downSession(t, f))
	wantErr(t, err, "dravoip-g0a-relay-1", "boom")
	index(t, f.calls(), "rm -f dravoip-g0a-kamailio")
	index(t, f.calls(), "network rm dravoip-g0a")
}

func TestNewRunID(t *testing.T) {
	id := NewRunID()
	if !regexp.MustCompile(`^\d{8}T\d{6}Z-[0-9a-f]{4}$`).MatchString(id) {
		t.Errorf("NewRunID() = %q", id)
	}
}
