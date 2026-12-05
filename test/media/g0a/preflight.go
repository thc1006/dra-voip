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
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	toolLabel = "io.dravoip.tool"
	runLabel  = "io.dravoip.run"
	toolName  = "g0run"
	// maxContainers caps the running dravoip- containers on the host, anyone's.
	maxContainers = 8
	// runContainers is how many a G0a call keeps running at once.
	runContainers = 5
)

// containerName is the fixed name of a G0a container.
func containerName(t topology.Topology, name string) string { return t.Network + "-" + name }

// fixedNames are the containers a run of c may create.
func fixedNames(t topology.Topology, c Call) []string {
	var out []string
	for _, n := range []string{"kamailio", "kamailio-check", "relay-1", "relay-2", c.Caller, c.Callee} {
		out = append(out, containerName(t, n))
	}
	return out
}

// CheckClean refuses to start a run over leftovers of an earlier one, past
// the host's container limit, or without the images. It removes nothing and
// pulls nothing; the error says what to run.
func CheckClean(ctx context.Context, rt *containers.Runtime, t topology.Topology, c Call) error {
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
	if ok, err := rt.NetworkExists(ctx, t.Network); err != nil {
		return err
	} else if ok && !slices.Contains(ns, t.Network) {
		ns = append(ns, t.Network)
	}
	if len(cs)+len(ns) > 0 {
		var b strings.Builder
		b.WriteString("leftovers of an earlier run; check them, then remove them with:")
		for _, n := range cs {
			fmt.Fprintf(&b, "\n  podman rm -f %s", n)
		}
		for _, n := range ns {
			fmt.Fprintf(&b, "\n  podman network rm %s", n)
		}
		errs = append(errs, errors.New(b.String()))
	}

	running, err := rt.Running(ctx)
	if err != nil {
		return err
	}
	if len(running)+runContainers > maxContainers {
		errs = append(errs, fmt.Errorf("%d dravoip- containers are running and this run adds %d, over the limit of %d: %s",
			len(running), runContainers, maxContainers, strings.Join(running, " ")))
	}

	for _, img := range []struct{ ref, fix string }{
		{RTPengineImage, "hack/build-images.sh rtpengine"},
		{PjsuaImage, "hack/build-images.sh pjsua"},
		{kamailiocfg.Image, "podman pull " + kamailiocfg.Image},
	} {
		ok, err := rt.ImageExists(ctx, img.ref)
		if err != nil {
			return err
		}
		if !ok {
			errs = append(errs, fmt.Errorf("image %s is missing; run %s", img.ref, img.fix))
			continue
		}
		if img.ref != PjsuaImage {
			continue
		}
		// An older build without the label also predates the build-time checks.
		if patch, err := rt.ImageLabel(ctx, img.ref, "dra-voip.upstream.patch"); err != nil {
			return err
		} else if patch == "" {
			errs = append(errs, fmt.Errorf("image %s has no flush patch; rebuild it with %s", img.ref, img.fix))
		}
	}
	return errors.Join(errs...)
}
