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
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// PortBlockChecks are the smoke checks of a port-block run, from its bridge
// capture pcap and its injections; none of them is a judgment of 8.1.
// The block must have been observed and have dropped packets, and no
// packet the caller sent relay-1 after E_max may reach the callee, which
// only the capture time on the bridge, before relay-1's netns, can tell
// for sure.
func PortBlockChecks(pcap string, t topology.Topology, c Call, injs []runjson.Injection) []Check {
	udps, _, err := capture.ReadUDP(pcap)
	if err != nil {
		_, inj := blockInjection(injs)
		return []Check{inj, {Name: leakName(c), Err: err}}
	}
	return portBlockChecks(udps, t, c, injs)
}

func leakName(c Call) string { return "no leak to " + c.Callee }

func portBlockChecks(udps []capture.UDP, t topology.Topology, c Call, injs []runjson.Injection) []Check {
	in, inj := blockInjection(injs)
	leak := Check{Name: leakName(c)}
	_, legs, ok := sipCall(udps, t, c)
	switch {
	case in == nil || in.EMax == nil:
		leak.Err = errors.New("no E_max")
	case !ok:
		leak.Err = errors.New("no RTP addresses in the SDP")
	default:
		leak.Detail, leak.Err = checkLeak(udps, legs, *in.EMax)
	}
	return []Check{inj, leak}
}

// blockInjection checks the block's injection and returns it, if any.
func blockInjection(injs []runjson.Injection) (*runjson.Injection, Check) {
	c := Check{Name: "inject " + blockID}
	i := slices.IndexFunc(injs, func(in runjson.Injection) bool { return in.ID == blockID })
	if i < 0 {
		c.Err = errors.New("no injection")
		return nil, c
	}
	in := &injs[i]
	var parts []string
	if in.WidthMs != nil {
		parts = append(parts, fmt.Sprintf("width %.3f ms", *in.WidthMs))
	}
	if n := in.NFTCounter; n != nil {
		parts = append(parts, fmt.Sprintf("counter %d to %d", n.Before, n.After))
	}
	c.Detail = strings.Join(parts, ", ")
	switch n := in.NFTCounter; {
	case !in.Observed:
		c.Err = fmt.Errorf("not observed: %s", in.NotObservedReason)
	case n == nil:
		c.Err = errors.New("no counter")
	case n.After <= n.Before:
		c.Err = fmt.Errorf("counter %d to %d: the rule dropped nothing", n.Before, n.After)
	}
	return in, c
}

// checkLeak matches each packet relay-1 sent the callee to the latest
// packet with its SSRC and sequence number the caller sent relay-1 before
// it; one whose match was captured after eMax leaked.
func checkLeak(udps []capture.UDP, l Legs, eMax time.Time) (string, error) {
	type key struct {
		ssrc uint32
		seq  uint16
	}
	sent := map[key][]time.Time{}
	matched, unmatched := 0, 0
	var leaks []string
	for _, u := range udps {
		h, _, err := rtp.Parse(u.Payload)
		if err != nil {
			continue
		}
		k := key{h.SSRC, h.Seq}
		switch {
		case u.Src == l.Caller && u.Dst == l.RelayForCaller:
			sent[k] = append(sent[k], u.At)
		case u.Src == l.RelayForCallee && u.Dst == l.Callee:
			ts := sent[k]
			i := len(ts) - 1
			for i >= 0 && ts[i].After(u.At) {
				i--
			}
			if i < 0 {
				unmatched++
				continue
			}
			matched++
			if ts[i].After(eMax) {
				leaks = append(leaks, fmt.Sprintf("seq %d, sent %s", h.Seq, ts[i].Sub(eMax)))
			}
		}
	}
	detail := fmt.Sprintf("%d packets to the callee matched the caller's, %d did not", matched, unmatched)
	switch {
	case len(leaks) > 0:
		return detail, fmt.Errorf("%d packets the caller sent after E_max reached the callee: %s", len(leaks),
			strings.Join(leaks[:min(len(leaks), 5)], "; "))
	case matched == 0:
		return detail, errors.New("no packet to the callee matched one from the caller by SSRC and sequence number")
	}
	return detail, nil
}
