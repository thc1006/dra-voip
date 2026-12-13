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
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// hostNetem is what a run put on the lab host's taps.
type hostNetem struct {
	d    Deps
	taps []netemTap
}

// startNetem puts netem on each of taps once every ua tap has the noqueue
// root it has without netem; why names a tap that does not. For a run
// with taps it returns a netem even when it fails, which removes what it
// put on.
func startNetem(ctx context.Context, d Deps, taps []netemTap) (*hostNetem, []string, error) {
	var n *hostNetem
	if len(taps) > 0 {
		n = &hostNetem{d: d}
	}
	var why []string
	for _, vm := range d.Lab.VMs {
		if vm.Role != lab.RoleUA {
			continue
		}
		tap := lab.MediaTap(vm.Name)
		out, err := d.sudo(ctx, lab.NetemReads(tap)[0]...)
		var k string
		if err == nil {
			k, err = rootQdisc(out)
		}
		if err != nil {
			return n, nil, err
		}
		if k != "noqueue" {
			why = append(why, reason("netem", "%s has a %s root qdisc, not noqueue", tap, k))
		}
	}
	if len(why) > 0 || n == nil {
		return nil, why, nil
	}
	for _, tp := range taps {
		for i, cmd := range lab.NetemAdd(tp.Tap, tp.Src, tp.Dst, tp.Port) {
			if _, err := d.sudo(ctx, cmd...); err != nil {
				return n, nil, err
			}
			if i == 0 {
				n.taps = append(n.taps, tp)
			}
		}
	}
	return n, nil, nil
}

// rootQdisc returns the kind of the root qdisc among the qdiscs of tc -j
// qdisc show.
func rootQdisc(qdiscs []byte) (string, error) {
	var qs []struct {
		Kind string `json:"kind"`
		Root bool   `json:"root"`
	}
	if err := json.Unmarshal(qdiscs, &qs); err != nil {
		return "", fmt.Errorf("tc qdisc show: %w", err)
	}
	for _, q := range qs {
		if q.Root {
			return q.Kind, nil
		}
	}
	return "", errors.New("tc qdisc show: no root qdisc")
}

// Stop removes the netem and fails if a tap's root is not noqueue then.
func (n *hostNetem) Stop(ctx context.Context) error {
	var errs []error
	for _, tp := range n.taps {
		if _, err := n.d.sudo(ctx, lab.NetemDel(tp.Tap)...); err != nil {
			errs = append(errs, err)
			continue
		}
		out, err := n.d.sudo(ctx, lab.NetemReads(tp.Tap)[0]...)
		var k string
		if err == nil {
			k, err = rootQdisc(out)
		}
		if err == nil && k != "noqueue" {
			err = fmt.Errorf("%s still has a %s root qdisc", tp.Tap, k)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
