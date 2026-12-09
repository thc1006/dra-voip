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

	"github.com/thc1006/dra-voip/test/media/containers"
)

// pinRelay makes relay-1 a permanent neighbor in ua's netns. Once relay-1
// stops, its neighbor entry would fail and ua drop what it sends to the
// relay before the bridge, where the capture is (11.1).
func (r *runner) pinRelay(ctx context.Context, ua string) error {
	relay := r.t.Relays[0]
	mac, err := r.rt.MAC(ctx, containerName(r.t, relay.Name), r.t.Network)
	s := containers.Spec{Name: containerName(r.t, "neigh-"+ua), Image: NftHelperImage, Labels: r.labels,
		NetnsOf: containerName(r.t, ua), CapAdd: []string{"NET_ADMIN"},
		Args: []string{"ip", "neigh", "replace", relay.IP.String(), "lladdr", mac, "nud", "permanent", "dev", "eth0"}}
	if err == nil {
		err = r.room()
	}
	if err != nil {
		return r.step("pin "+relay.Name+" in "+ua, err)
	}
	r.containers = append(r.containers, s.Name)
	r.live++
	out, err := r.rt.RunOnce(ctx, r.byID(s))
	r.live--
	if len(out) > 0 {
		r.logf("%s: %s", s.Name, out)
	}
	return r.step("pin "+relay.Name+" at "+mac+" in "+ua, err)
}
