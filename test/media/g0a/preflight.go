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
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	toolLabel = "io.dravoip.tool"
	toolName  = "g0run"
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

// CheckClean refuses to start a run over leftovers of an earlier one. It
// removes nothing; the error says what to run.
func CheckClean(ctx context.Context, rt *containers.Runtime, t topology.Topology, c Call) error {
	var errs []error
	cs, ns, err := rt.Owned(ctx, toolLabel+"="+toolName)
	if err != nil {
		return err
	}
	for _, n := range fixedNames(t, c) {
		if ok, err := rt.Exists(ctx, n); err != nil {
			return err
		} else if ok && !slices.Contains(cs, n) {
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

	return errors.Join(errs...)
}
