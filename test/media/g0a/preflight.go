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
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	toolLabel = "io.dravoip.tool"
	runLabel  = "io.dravoip.run"
	toolName  = "g0run"
	// maxContainers caps the running dravoip- containers of this user's
	// podman, whatever started them: those of the default instance, and of
	// the run's own instance when it has one.
	maxContainers = 8
	// runContainers is how many a G0a call keeps running at once.
	runContainers = 5
)

// containerName is the fixed name of a G0a container.
func containerName(t topology.Topology, name string) string { return t.Network + "-" + name }

// fixedNames are the containers a run of c may create.
func fixedNames(t topology.Topology, c Call) []string {
	var out []string
	names := []string{"kamailio", "kamailio-check", "inputs-rtpengine", "inputs-pjsua", "inputs-nft-helper", "relay-1", "relay-2", "nft-helper", "injector", "neigh-" + c.Caller, "neigh-" + c.Callee, c.Caller, c.Callee}
	for _, u := range t.UAs {
		if !slices.Contains(names, u.Name) {
			names = append(names, u.Name)
		}
	}
	for _, n := range names {
		// Relays outside the run are not its leftovers.
		if t.RelaysOutside && strings.HasPrefix(n, "relay-") {
			continue
		}
		out = append(out, containerName(t, n))
	}
	return out
}

// CheckClean refuses to start a run that adds containers over leftovers of
// an earlier one, past the host's container limit, or without the images,
// and a run in an instance of its own before podman refreshed since boot.
// It removes nothing and pulls nothing; the error says what to run. nft
// is set for a run that uses the nft-helper image.
func CheckClean(ctx context.Context, rt *containers.Runtime, t topology.Topology, c Call, adds int, nft bool) error {
	root, _ := rt.Instance()
	if root != "" {
		if err := checkRefreshed(); err != nil {
			return err
		}
	}
	var errs []error
	cs, ns, err := rt.Owned(ctx, toolLabel+"="+toolName)
	if err != nil {
		return err
	}
	for _, n := range fixedNames(t, c) {
		ok, err := rt.Exists(ctx, n)
		if err == nil && !ok {
			// A container whose creation was cut short is in storage only.
			ok, err = rt.ExistsInStorage(ctx, n)
		}
		if err != nil {
			return err
		}
		if ok && !slices.Contains(cs, n) {
			cs = append(cs, n)
		}
	}
	switch ok, err := rt.NetworkExists(ctx, t.Network); {
	case err != nil:
		return err
	case t.RelaysOutside && !ok:
		errs = append(errs, fmt.Errorf("network %s, where the relays run, does not exist", t.Network))
	case !t.RelaysOutside && ok && !slices.Contains(ns, t.Network):
		ns = append(ns, t.Network)
	}
	// A conmon whose container podman no longer lists.
	var orphans []conmonProc
	for _, o := range orphanConmons(rt, fixedNames(t, c)) {
		if !slices.Contains(cs, o.name) {
			orphans = append(orphans, o)
		}
	}
	if len(cs)+len(ns)+len(orphans) > 0 {
		var b strings.Builder
		b.WriteString("leftovers of an earlier run; check them, then remove them with:")
		for _, n := range cs {
			fmt.Fprintf(&b, "\n  %s", rt.CommandLine("rm", "-f", n))
		}
		for _, n := range ns {
			fmt.Fprintf(&b, "\n  %s", rt.CommandLine("network", "rm", n))
		}
		for _, o := range orphans {
			fmt.Fprintf(&b, "\n  %s  # conmon pid %d of %s, which podman no longer lists", o.cleanup(), o.pid, o.name)
		}
		errs = append(errs, errors.New(b.String()))
	}

	running, err := rt.Running(ctx)
	if err != nil {
		return err
	}
	// The limit is the host's, so a run in an instance of its own counts the
	// default instance's too. A run in the default instance cannot see the
	// containers of other instances, so runs in two instances must not
	// overlap.
	if root != "" {
		more, err := rt.Default().Running(ctx)
		if err != nil {
			return err
		}
		running = append(running, more...)
	}
	if len(running)+adds > maxContainers {
		errs = append(errs, fmt.Errorf("%d dravoip- containers are running and this run adds %d, over the limit of %d: %s",
			len(running), adds, maxContainers, strings.Join(running, " ")))
	}

	// Ours are built in the default instance and copied over; Kamailio is
	// pulled by its digest.
	build := func(name, ref string) string {
		fix := "hack/build-images.sh " + name
		if root != "" {
			fix += ", then podman save " + ref + " | " + rt.CommandLine("load")
		}
		return fix
	}
	images := runImages
	if nft {
		images = append(slices.Clone(runImages), nftHelperImage)
	}
	for _, img := range images {
		fix := rt.CommandLine("pull", img.ref)
		if img.ours {
			fix = build(img.name, img.ref)
		}
		ok, err := rt.ImageExists(ctx, img.ref)
		if err != nil {
			return err
		}
		if !ok {
			errs = append(errs, fmt.Errorf("image %s is missing; run %s", img.ref, fix))
			continue
		}
		if img.ref != PjsuaImage {
			continue
		}
		// An older build without a label also predates its build-time checks.
		for _, p := range []struct{ label, name string }{
			{"dra-voip.upstream.patch", "flush patch"},
			{"dra-voip.upstream.jb-patch", "jitter buffer patch"},
		} {
			v, err := rt.ImageLabel(ctx, img.ref, p.label)
			if err != nil {
				return err
			}
			if v == "" {
				errs = append(errs, fmt.Errorf("image %s has no %s; rebuild it with %s", img.ref, p.name, fix))
			}
		}
	}
	return errors.Join(errs...)
}

// MinAvailableVar names the variable that sets the MemAvailable floor of a
// run, in whole GiB, 4 by default: more than twice the largest drop of
// MemAvailable, 1.63 GiB, in a smoke run sampled each second on 2026-12-05.
const MinAvailableVar = "DRAVOIP_MIN_AVAILABLE_GIB"

// meminfo is read by CheckMemory; a variable for tests.
var meminfo = "/proc/meminfo"

// CheckMemory fails unless MemAvailable is over the floor MinAvailableVar
// sets.
func CheckMemory() error { return CheckMemoryFloor(os.Getenv(MinAvailableVar)) }

// CheckMemoryFloor fails unless MemAvailable is over gib GiB, a whole
// number, or 4 if gib is empty.
func CheckMemoryFloor(gib string) error {
	want, err := minAvailable(gib)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(meminfo)
	if err != nil {
		return err
	}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "MemAvailable:" && f[2] == "kB" {
			kb, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return fmt.Errorf("%s: %w", meminfo, err)
			}
			if avail := kb << 10; avail <= want {
				return fmt.Errorf("MemAvailable is %d GiB, want over %d (-min-available or %s)", avail>>30, want>>30, MinAvailableVar)
			}
			return nil
		}
	}
	return fmt.Errorf("no MemAvailable in %s", meminfo)
}

func minAvailable(v string) (int64, error) {
	if v == "" {
		return 4 << 30, nil
	}
	n, err := strconv.ParseUint(v, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("memory floor %q (-min-available or %s) is not a whole number of GiB", v, MinAvailableVar)
	}
	return int64(n) << 30, nil
}
