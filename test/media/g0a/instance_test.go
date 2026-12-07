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
	f := cleanHost(t).
		on("ps -a --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a-relay-1\n", nil)).
		on("network ls --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a\n", nil)).
		on("image exists "+kamailiocfg.Image, fixed("", exit(1)))
	err := CheckClean(t.Context(), inInstance(t, f.runtime()), topology.G0a(), m01, runContainers)
	wantErr(t, err, g0aPodman+"rm -f dravoip-g0a-relay-1", g0aPodman+"network rm dravoip-g0a", g0aPodman+"pull "+kamailiocfg.Image)
	noRemovals(t, f)
	for _, c := range f.calls() {
		if !strings.HasPrefix(c, "--root "+g0aRoot+" --runroot "+g0aRunRoot+" ") {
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
