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

package x04

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// minOverlap is how long call b must have media beside call a, and beside
// call c, for x04-crosstalk to say anything of the two.
const minOverlap = 5 * time.Second

// placed is a call that the driver placed: its name, its UAs, their RTP
// port and the block of its relay.
type placed struct {
	name  string
	uas   [2]topology.UA
	port  uint16
	block v1alpha1.BlockEntry
}

// ports are the RTP and RTCP ports of c's UAs.
func (c placed) ports() []netip.AddrPort {
	var ps []netip.AddrPort
	for _, ua := range c.uas {
		ps = append(ps, netip.AddrPortFrom(ua.IP, c.port), netip.AddrPortFrom(ua.IP, c.port+1))
	}
	return ps
}

// placedCalls returns the calls that variant places, in order.
func placedCalls(dir, variant string) ([]placed, error) {
	steps, err := Steps(variant)
	if err != nil {
		return nil, err
	}
	var claims map[string]string
	if err := g2.ReadJSON(dir, "claims.json", &claims); err != nil {
		return nil, err
	}
	epochs, err := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "watch-relayepochs.json"))
	if err != nil {
		return nil, err
	}
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return nil, err
	}
	t := topology.G0b()
	var calls []placed
	for _, c := range []struct {
		name, row, caller, callee string
		port                      uint16
	}{{"a", "2", "ua-a", "ua-b", 4000}, {"b", "6", "ua-c", "ua-d", 4000}, {"c", "19", "ua-a", "ua-b", 4100}} {
		if !slices.Contains(steps, c.row) {
			continue
		}
		p := placed{name: c.name, port: c.port}
		for i, name := range []string{c.caller, c.callee} {
			if p.uas[i], err = t.UA(name); err != nil {
				return nil, err
			}
		}
		i := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool { return re.Spec.ClaimUID == claims[c.name] })
		if i < 0 {
			return nil, fmt.Errorf("the relay of call %s has no RelayEpoch", c.name)
		}
		if p.block, err = g2.BlockOf(eos.Items, epochs[i]); err != nil {
			return nil, err
		}
		calls = append(calls, p)
	}
	return calls, nil
}

// inMedia reports whether a is one of b's media ports.
func inMedia(b v1alpha1.BlockEntry, a netip.AddrPort) bool {
	return a.Addr().String() == b.AdvertisedIP && int64(a.Port()) >= b.MediaFirst && int64(a.Port()) <= b.MediaLast
}

// Crosstalk judges x04-crosstalk: no call's media crossed to another call
// or block, by strayMedia, and no UA recorded a tone other than
// its peer's, by strayTones.
func Crosstalk(dir, variant string) (g1.Observation, error) {
	calls, err := placedCalls(dir, variant)
	var fails, voids []string
	void := func(err error) {
		if err != nil {
			voids = append(voids, fmt.Sprintf("the calls' media is not judged: %v", g0a.MaskText(dir, err.Error())))
		}
	}
	void(err)
	for _, judge := range []func(string, []placed) ([]string, []string, error){strayMedia, strayTones} {
		f, v, err := judge(dir, calls)
		fails, voids = append(fails, f...), append(voids, v...)
		void(err)
	}
	return g1.NewObservation("x04-crosstalk", fails, voids), nil
}

// strayMedia judges on the lab's bridge capture that the media ports of
// each block send only to the UAs of its own calls, and a call's UAs send
// only to its own block. It is void without media of call b beside that
// of each other call for minOverlap, and when the capture has holes,
// began after the first call or ended before the last step.
func strayMedia(dir string, calls []placed) (fails, voids []string, err error) {
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, nil, err
	}
	steps, at, err := stepTimes(dir)
	if err != nil {
		return nil, nil, err
	}
	cr, voids := captureHoles(dir, "bridge", st)
	if i := slices.Index(steps, "row 2"); i < 0 || cr.Start.After(at[i]) || cr.End.Before(at[len(at)-1]) {
		voids = append(voids, "the bridge capture does not cover the steps from row 2 to the last")
	}
	// first and last are of the media that each call's block sent its UAs.
	first, last := make([]time.Time, len(calls)), make([]time.Time, len(calls))
	seen := map[string]bool{}
	for _, u := range udps {
		for i, c := range calls {
			own := func(a netip.AddrPort) bool { return slices.Contains(c.ports(), a) }
			why := ""
			switch {
			case inMedia(c.block, u.Src) && own(u.Dst):
				if first[i].IsZero() {
					first[i] = u.At
				}
				last[i] = u.At
			// The block's other call may be the one it sends to.
			case inMedia(c.block, u.Src) && !slices.ContainsFunc(calls, func(o placed) bool {
				return o.block.Name == c.block.Name && slices.Contains(o.ports(), u.Dst)
			}):
				why = fmt.Sprintf("block %s sent media to %s, which is no UA of its calls", c.block.Name, u.Dst)
			case own(u.Src) && slices.ContainsFunc(calls, func(o placed) bool { return o.block.Name != c.block.Name && inMedia(o.block, u.Dst) }):
				why = fmt.Sprintf("%s of call %s sent media to %s, not in block %s", u.Src, c.name, u.Dst, c.block.Name)
			}
			if why != "" && !seen[why] {
				seen[why] = true
				fails = append(fails, why+", at "+u.At.UTC().Format(time.RFC3339Nano))
			}
		}
	}
	b := slices.IndexFunc(calls, func(c placed) bool { return c.name == "b" })
	if b < 0 {
		return fails, append(voids, "the variant places no call b"), nil
	}
	for i, c := range calls {
		if i == b {
			continue
		}
		from, to := first[i], last[i]
		if first[b].After(from) {
			from = first[b]
		}
		if last[b].Before(to) {
			to = last[b]
		}
		// Without media of one of the two, to is zero.
		if to.Sub(from) < minOverlap {
			voids = append(voids, fmt.Sprintf("the capture does not show call b's media beside call %s's for %v", c.name, minOverlap))
		}
	}
	return fails, voids, nil
}
