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
	"errors"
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
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// minOverlap is in how many seconds both call b and call a, or call c,
// must get RTP for x04-crosstalk to say anything of the two.
const minOverlap = 5

// placed is a call that the driver placed: its name, the row that places
// it, its UAs, their RTP port and the block of its relay.
type placed struct {
	name  string
	row   string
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

// callCPort is the RTP port of both UAs in call c.
const callCPort = lab.SecondRTPPort

// callRows are the calls of the variants, each placed in its row.
var callRows = []struct {
	name, row, caller, callee string
	port                      uint16
}{{"a", "2", "ua-a", "ua-b", 4000}, {"b", "6", "ua-c", "ua-d", 4000}, {"c", "19", "ua-a", "ua-b", callCPort}}

// CallUAs returns the UAs of the calls that variant places, each with its
// RTP port, as g0b.StartUANetem takes them.
func CallUAs(variant string) ([]string, error) {
	steps, err := Steps(variant)
	if err != nil {
		return nil, err
	}
	var uas []string
	for _, c := range callRows {
		if slices.Contains(steps, c.row) {
			uas = append(uas, fmt.Sprintf("%s:%d", c.caller, c.port), fmt.Sprintf("%s:%d", c.callee, c.port))
		}
	}
	return uas, nil
}

// placedCalls returns the calls that variant places, in order, with an
// error for each file it cannot read and each block it cannot find. A
// call's block has no name then.
func placedCalls(dir, variant string) ([]placed, error) {
	steps, err := Steps(variant)
	if err != nil {
		return nil, err
	}
	var claims map[string]string
	errs := []error{g2.ReadJSON(dir, "claims.json", &claims)}
	epochs, err := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "watch-relayepochs.json"))
	var eos v1alpha1.EndpointOwnershipList
	errs = append(errs, err, g2.ReadJSON(dir, "endpointownerships.json", &eos))
	t := topology.G0b()
	var calls []placed
	for _, c := range callRows {
		if !slices.Contains(steps, c.row) {
			continue
		}
		p := placed{name: c.name, row: "row " + c.row, port: c.port}
		for i, name := range []string{c.caller, c.callee} {
			if p.uas[i], err = t.UA(name); err != nil {
				return nil, err
			}
		}
		i := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool { return claims[c.name] != "" && re.Spec.ClaimUID == claims[c.name] })
		if i < 0 {
			err = fmt.Errorf("the relay of call %s has no RelayEpoch", c.name)
		} else {
			p.block, err = g2.BlockOf(eos.Items, epochs[i])
		}
		errs, calls = append(errs, err), append(calls, p)
	}
	return calls, errors.Join(errs...)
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

// bridgeHoles says why the bridge capture in dir, read with st, may have
// missed a datagram between row 2 and the last of steps, which began at
// at.
func bridgeHoles(dir string, st capture.Stats, steps []string, at []time.Time) []string {
	cr, why := g2.CaptureHoles(dir, "bridge", st)
	if i := slices.Index(steps, "row 2"); i < 0 || cr.Start.After(at[i]) || cr.End.Before(at[len(at)-1]) {
		why = append(why, "the bridge capture does not cover the steps from row 2 to the last")
	}
	return why
}

// strayMedia judges on the lab's bridge capture that the media ports of
// each block send only to the UAs of its own calls, to each from the row
// that places the call on, and that a call's UAs send only to its own
// block. It is void when call b and another call do not both get RTP in
// minOverlap seconds, and when the capture has holes.
func strayMedia(dir string, calls []placed) (fails, voids []string, err error) {
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, nil, err
	}
	steps, at, err := stepTimes(dir)
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	voids = append(voids, bridgeHoles(dir, st, steps, at)...)
	from := map[string]time.Time{}       // when the driver began to place each call
	heard := map[string]map[int64]bool{} // the seconds in which each call's block sent its UAs RTP
	for _, c := range calls {
		heard[c.name] = map[int64]bool{}
		if i := slices.Index(steps, c.row); i >= 0 {
			from[c.name] = at[i]
		} else {
			voids = append(voids, "steps.txt has no "+c.row)
		}
	}
	seen := map[string]bool{}
	for _, u := range udps {
		for _, c := range calls {
			own := func(a netip.AddrPort) bool { return slices.Contains(c.ports(), a) }
			why := ""
			switch {
			case inMedia(c.block, u.Src) && own(u.Dst) && !u.At.Before(from[c.name]):
				if u.Dst.Port() == c.port {
					heard[c.name][u.At.Unix()] = true
				}
			// The block's other call may be the one it sends to, or a call
			// whose block is not known.
			case inMedia(c.block, u.Src) && !slices.ContainsFunc(calls, func(o placed) bool {
				return (o.block.Name == c.block.Name || o.block.Name == "") && slices.Contains(o.ports(), u.Dst) && !u.At.Before(from[o.name])
			}):
				why = fmt.Sprintf("block %s sent media to %s, which is no UA of its calls by then", c.block.Name, u.Dst)
			case c.block.Name != "" && own(u.Src) && slices.ContainsFunc(calls, func(o placed) bool { return o.block.Name != c.block.Name && inMedia(o.block, u.Dst) }):
				why = fmt.Sprintf("%s of call %s sent media to %s, not in block %s", u.Src, c.name, u.Dst, c.block.Name)
			}
			if why != "" && !seen[why] {
				seen[why] = true
				fails = append(fails, why+", at "+u.At.UTC().Format(time.RFC3339Nano))
			}
		}
	}
	if !slices.ContainsFunc(calls, func(c placed) bool { return c.name == "b" }) {
		return fails, append(voids, "the variant places no call b"), nil
	}
	for _, c := range calls {
		both := 0
		for sec := range heard[c.name] {
			if heard["b"][sec] {
				both++
			}
		}
		if c.name != "b" && both < minOverlap {
			voids = append(voids, fmt.Sprintf("the capture shows RTP of both call b and call %s in %d seconds, fewer than %d", c.name, both, minOverlap))
		}
	}
	return fails, voids, nil
}
