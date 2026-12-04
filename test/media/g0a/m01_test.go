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
	"net/netip"
	"reflect"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestContainerSpecs(t *testing.T) {
	g := topology.G0a()
	labels := map[string]string{toolLabel: toolName, runLabel: "r1"}
	cfg := []containers.Mount{{Host: "/x/kamailio", Container: "/cfg", ReadOnly: true}}
	uaA, _ := g.UA("ua-a")
	for _, tc := range []struct {
		got, want containers.Spec
	}{{
		got: relaySpec(g, labels, g.Relays[1]),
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
		got: uaSpec(g, "/x", labels, uaA, []string{"--null-audio"}),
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
