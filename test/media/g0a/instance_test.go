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
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	g0aRoot    = "/g0a/root"
	g0aRunRoot = fmt.Sprintf("/run/user/%d/dravoip-g0a", os.Getuid())
	// g0aPodman starts every command printed for the G0a instance.
	g0aPodman = "podman --root " + g0aRoot + " --runroot " + g0aRunRoot + " "
)

// inInstance points f's runtime at the G0a instance.
func inInstance(t *testing.T, rt *containers.Runtime) *containers.Runtime {
	t.Helper()
	if err := rt.UseInstance(g0aRoot, g0aRunRoot); err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestCheckCleanInstancePrints(t *testing.T) {
	useBoot(t, []byte(bootID))
	f := cleanHost(t).
		on("ps -a --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a-relay-1\n", nil)).
		on("network ls --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a\n", nil)).
		on("image exists "+kamailiocfg.Image, fixed("", exit(1)))
	err := CheckClean(t.Context(), inInstance(t, f.runtime()), topology.G0a(), m01, runContainers, false)
	wantErr(t, err, g0aPodman+"rm -f dravoip-g0a-relay-1", g0aPodman+"network rm dravoip-g0a", g0aPodman+"pull "+kamailiocfg.Image)
	noRemovals(t, f)
	// Only the count of running containers reads the default instance.
	for _, c := range f.calls() {
		if !strings.HasPrefix(c, "--root "+g0aRoot+" --runroot "+g0aRunRoot+" ") && c != "ps --filter label=io.dravoip.tool=g0run --format {{.Names}}" {
			t.Errorf("podman %s: not in the G0a instance", c)
		}
	}
}

func TestDownInstancePrints(t *testing.T) {
	for name, tc := range map[string]struct {
		f    *fake
		want string
	}{
		"foreign container": {downHost(t).on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}} dravoip-g0a-kamailio`, fixed("r0\n", nil)),
			g0aPodman + "rm -f dravoip-g0a-kamailio"},
		"storage only": {downHost(t).on("container exists dravoip-g0a-kamailio", fixed("", exit(1))).
			on("container exists --external dravoip-g0a-kamailio", fixed("", nil)), g0aPodman + "rm -f dravoip-g0a-kamailio"},
		"foreign network": {downHost(t).on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, fixed("r0\n", nil)),
			g0aPodman + "network rm dravoip-g0a"},
	} {
		t.Run(name, func(t *testing.T) {
			s := downSession(t, tc.f)
			s.rt = inInstance(t, s.rt)
			wantErr(t, down(t.Context(), s), tc.want)
		})
	}
}

// instanceConmon is the argv of a conmon of container id in the instance
// with storage root and state runRoot.
func instanceConmon(id, name, root, runRoot string) []string {
	return append(conmonArgv(id, name), "-b", root+"/overlay-containers/"+id+"/userdata",
		"-p", runRoot+"/overlay-containers/"+id+"/userdata/pidfile")
}

func TestOrphanConmonsInstance(t *testing.T) {
	home, _ := os.UserHomeDir()
	useProc(t, fakeProc(t, map[int][]string{
		100: instanceConmon("abc", "dravoip-g0a-relay-1", home+"/.local/share/containers/storage", fmt.Sprintf("/run/user/%d/containers", os.Getuid())),
		101: instanceConmon("bcd", "dravoip-g0a-ua-a", g0aRoot, g0aRunRoot),
		102: instanceConmon("cde", "dravoip-g0a-ua-b", g0aRoot, "/run/user/0/other"),
		103: instanceConmon("def", "dravoip-g0a-relay-2", g0aRoot+"x", g0aRunRoot),
		104: conmonArgv("efg", "dravoip-g0a-kamailio"),
		105: instanceConmon("fgh", "dravoip-g0a-kamailio-check", g0aRoot, g0aRunRoot+"x"),
	}))
	names := []string{"dravoip-g0a-relay-1", "dravoip-g0a-relay-2", "dravoip-g0a-ua-a", "dravoip-g0a-ua-b", "dravoip-g0a-kamailio", "dravoip-g0a-kamailio-check"}
	got := orphanConmons(inInstance(t, &containers.Runtime{Name: "podman"}), names)
	if want := []conmonProc{{101, "dravoip-g0a-ua-a", "bcd", "/usr/bin/crun"}}; !slices.Equal(got, want) {
		t.Errorf("orphanConmons in the G0a instance = %v, want %v", got, want)
	}
	// The default instance's scan is as before: by name only.
	if got := orphanConmons(&containers.Runtime{Name: "podman"}, names); len(got) != 6 {
		t.Errorf("orphanConmons in the default instance = %v, want all 6", got)
	}
}

func TestCheckCleanInstanceConmon(t *testing.T) {
	useBoot(t, []byte(bootID))
	home, _ := os.UserHomeDir()
	other := instanceConmon("abc", "dravoip-g0a-relay-1", home+"/.local/share/containers/storage", fmt.Sprintf("/run/user/%d/containers", os.Getuid()))
	useProc(t, fakeProc(t, map[int][]string{4242: other}))
	f := cleanHost(t)
	if err := CheckClean(t.Context(), inInstance(t, f.runtime()), topology.G0a(), m01, runContainers, false); err != nil {
		t.Errorf("a conmon of the default instance counted: %v", err)
	}
	useProc(t, fakeProc(t, map[int][]string{4242: other, 4343: instanceConmon("bcd", "dravoip-g0a-relay-1", g0aRoot, g0aRunRoot)}))
	err := CheckClean(t.Context(), inInstance(t, cleanHost(t).runtime()), topology.G0a(), m01, runContainers, false)
	wantErr(t, err, "conmon pid 4343 of dravoip-g0a-relay-1")
	if strings.Contains(err.Error(), "4242") {
		t.Errorf("a conmon of the default instance counted: %v", err)
	}
}

func TestTooManyContainersTwoInstances(t *testing.T) {
	useBoot(t, []byte(bootID))
	// Two running in each instance: 4 and this run's 5 are over 8.
	both := func(args []string) (string, string, error) {
		if args[0] == "--root" {
			return "dravoip-g0a-x\ndravoip-g0a-y\n", "", nil
		}
		return "dravoip-b2-w\ndravoip-b2-x\n", "", nil
	}
	f := cleanHost(t).on("ps --filter label=io.dravoip.tool=g0run", both)
	wantErr(t, CheckClean(t.Context(), inInstance(t, f.runtime()), topology.G0a(), m01, runContainers, false),
		"4 containers labeled io.dravoip.tool=g0run", "dravoip-g0a-x", "dravoip-b2-w")
	// Two in the G0a instance alone fit.
	g0aOnly := func(args []string) (string, string, error) {
		if args[0] == "--root" {
			return "dravoip-g0a-x\ndravoip-g0a-y\n", "", nil
		}
		return "", "", nil
	}
	f = cleanHost(t).on("ps --filter label=io.dravoip.tool=g0run", g0aOnly)
	if err := CheckClean(t.Context(), inInstance(t, f.runtime()), topology.G0a(), m01, runContainers, false); err != nil {
		t.Errorf("2 running: %v", err)
	}
}
