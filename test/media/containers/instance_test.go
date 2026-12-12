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

package containers_test

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

var runRoot = fmt.Sprintf("/run/user/%d/dravoip-g0a", os.Getuid())

// every makes one call of each kind a G0a run makes, and adds the
// attached one to calls.
func every(t *testing.T, rt *containers.Runtime, calls *[][]string) {
	t.Helper()
	ctx := t.Context()
	_ = rt.Start(ctx, containers.Spec{Name: "dravoip-x", Image: "img"})
	_, _ = rt.Exists(ctx, "dravoip-x")
	_ = rt.Exec(ctx, "dravoip-x", "true")
	_ = rt.Stop(ctx, "dravoip-x", time.Second)
	_ = rt.NetworkCreate(ctx, "dravoip-n", netip.MustParsePrefix("10.77.10.0/24"), nil)
	_, _ = rt.Running(ctx, "k=v")
	_, _ = rt.NetnsSNMP(ctx)
	rt.Attach = func(ctx context.Context, args ...string) *exec.Cmd {
		*calls = append(*calls, args)
		return exec.CommandContext(ctx, "true")
	}
	in, _, wait, err := rt.RunAttached(ctx, containers.Spec{Name: "dravoip-y", Image: "img"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	_ = wait()
}

func TestUseInstance(t *testing.T) {
	rt, calls := fakeRuntime("", "", nil)
	if err := rt.UseInstance("/home/u/g0a/root", runRoot+"/"); err != nil {
		t.Fatal(err)
	}
	every(t, rt, calls)
	want := []string{"--root", "/home/u/g0a/root", "--runroot", runRoot}
	if len(*calls) != 8 {
		t.Fatalf("%d calls, want 8", len(*calls))
	}
	for _, c := range *calls {
		if !slices.Equal(c[:min(4, len(c))], want) {
			t.Errorf("podman %s: want it to start with %s", strings.Join(c, " "), strings.Join(want, " "))
		}
	}
	if got := strings.Join(rt.Argv("unshare", "kill"), " "); got != "podman "+strings.Join(want, " ")+" unshare kill" {
		t.Errorf("Argv = %s", got)
	}
}

func TestUseInstanceUnset(t *testing.T) {
	plain, want := fakeRuntime("", "", nil)
	every(t, plain, want)
	rt, got := fakeRuntime("", "", nil)
	if err := rt.UseInstance("", ""); err != nil {
		t.Fatal(err)
	}
	every(t, rt, got)
	if !slices.EqualFunc(*got, *want, slices.Equal) || len(rt.Global()) != 0 {
		t.Errorf("calls without an instance\n got %q\nwant %q", *got, *want)
	}
}

func TestUseInstanceRefuses(t *testing.T) {
	home, _ := os.UserHomeDir()
	other := fmt.Sprintf("/run/user/%d/x", os.Getuid()+1)
	for name, dirs := range map[string][2]string{
		"runroot under home":   {"/r", home + "/.local/share/dra-voip/run"},
		"runroot under tmp":    {"/r", "/tmp/dravoip-g0a"},
		"runroot is user dir":  {"/r", runRoot + "/.."},
		"runroot climbs out":   {"/r", runRoot + "/../../0/x"},
		"another user":         {"/r", other},
		"relative runroot":     {"/r", "run/user/1000/x"},
		"relative root":        {"root", runRoot},
		"root without runroot": {"/r", ""},
		"runroot without root": {"", runRoot},
	} {
		rt, calls := fakeRuntime("", "", nil)
		if err := rt.UseInstance(dirs[0], dirs[1]); err == nil {
			t.Errorf("%s: UseInstance(%q, %q) passed", name, dirs[0], dirs[1])
		}
		every(t, rt, calls)
		if c := (*calls)[0]; c[0] != "run" {
			t.Errorf("%s: a refused instance still changed the calls: %q", name, c)
		}
	}
	rt := &containers.Runtime{Name: "docker"}
	if err := rt.UseInstance("/r", runRoot); err == nil {
		t.Error("UseInstance passed for docker")
	}
}

func TestWaitDelayForInstance(t *testing.T) {
	args := []string{"--root", "/r", "--runroot", runRoot, "run", "-d", "x"}
	if got := containers.WaitDelayFor(args); got != containers.RunWaitDelay {
		t.Errorf("WaitDelayFor(%q) = %v, want %v", args, got, containers.RunWaitDelay)
	}
}
