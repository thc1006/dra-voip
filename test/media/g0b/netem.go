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

package g0b

import (
	"errors"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// netemTap is netem on the media tap of UA's VM, which delays what Src
// sends UA at Port and Port+1.
type netemTap struct {
	Tap, UA  string
	Src, Dst netip.Addr
	Port     uint16
}

// netemTaps are the taps a robustness run of call c with setup su puts
// netem on: at the receiver of each direction its injection cuts, the
// callee for a port block and both UAs for a relay stop, for the media of
// the call's relay.
func netemTaps(t topology.Topology, c g0a.Call, su setup) ([]netemTap, error) {
	var uas []string
	switch {
	case slices.ContainsFunc(su.timed, func(tm g0a.Timed) bool { return tm.Kind == "port-block" }):
		uas = []string{c.Callee}
	case su.stops():
		uas = []string{c.Callee, c.Caller}
	default:
		return nil, errors.New("a robustness run blocks a port or stops a relay")
	}
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		return nil, err
	}
	var taps []netemTap
	for _, name := range uas {
		ua, err := t.UA(name)
		if err != nil {
			return nil, err
		}
		vm, err := lab.G0b().HostOf(name)
		if err != nil {
			return nil, err
		}
		taps = append(taps, netemTap{Tap: lab.MediaTap(vm.Name), UA: name, Src: relay.IP, Dst: ua.IP, Port: ua.RTPPort})
	}
	return taps, nil
}
