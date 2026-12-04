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
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// relaySpec, kamailioSpec and uaSpec describe the G0a containers.
func relaySpec(t topology.Topology, labels map[string]string, relay topology.Relay) containers.Spec {
	return containers.Spec{Name: containerName(t, relay.Name), Image: RTPengineImage, Labels: labels,
		Network: t.Network, IP: relay.IP, Args: RelayArgs(relay)}
}

// kamailioSpec with check is the kamailio -c run, without a network.
func kamailioSpec(t topology.Topology, dir string, labels map[string]string, check bool) containers.Spec {
	s := containers.Spec{Name: containerName(t, "kamailio"), Image: kamailiocfg.Image, Labels: labels,
		Network: t.Network, IP: t.Kamailio.IP, Workdir: "/cfg", Args: KamailioArgs(check),
		Mounts: []containers.Mount{{Host: filepath.Join(dir, "kamailio"), Container: "/cfg", ReadOnly: true}}}
	if check {
		s.Name, s.Network, s.IP = containerName(t, "kamailio-check"), "", netip.Addr{}
	}
	return s
}

// uaSpec gives each UA its own out directory; pjsua.log would clash otherwise.
func uaSpec(t topology.Topology, dir string, labels map[string]string, ua topology.UA, args []string) containers.Spec {
	return containers.Spec{Name: containerName(t, ua.Name), Image: PjsuaImage, Labels: labels,
		Network: t.Network, IP: ua.IP, KeepID: true, Tmpfs: []string{"/run/pjsua:rw,size=256m,mode=1777"},
		Mounts: []containers.Mount{
			{Host: filepath.Join(dir, ua.Name, "out"), Container: "/out"},
			{Host: filepath.Join(dir, ua.Name, "in"), Container: "/in", ReadOnly: true},
		},
		Args: append([]string{"pjsua-wrapper", "/out"}, args...)}
}
