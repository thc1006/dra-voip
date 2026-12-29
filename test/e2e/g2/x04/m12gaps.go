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
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// callGaps judges m12-c-gaps: from a second after the answer of call c,
// whose Call-ID is call, to its BYE, neither UA waits more than sip.MaxGap
// for a packet from the relay. sip.Way.Gaps says which gaps are void. What
// the bridge capture lacks is a void, and the UAs' logs are judged without
// it. In them that time is shorter at both ends by what the clocks may
// differ, but not in a capture that has the answer and the BYE.
func callGaps(dir, call string) g1.Observation {
	const kind = "m12-c-gaps"
	if call == "" {
		return g1.NewObservation(kind, nil, []string{noCall})
	}
	_, batch, err := labOracle()
	if err != nil {
		return g1.NewObservation(kind, nil, []string{err.Error()})
	}
	bridge, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	_, voids := g2.CaptureHoles(dir, "bridge", st)
	if err != nil {
		voids = append(voids, err.Error())
	}
	lost := strings.Join(voids, "; ")
	diff, known := clockDiff(dir)
	if !known {
		voids = append(voids, "clocks.txt does not show how far the clocks of the UAs and the driver differ")
	}

	t := topology.G0b()
	names := []string{"ua-a", "ua-b"}
	out := []string{filepath.Join("ua", "c-caller"), filepath.Join("ua", "c-callee")}
	var sipOf, rtpOf []netip.AddrPort
	for _, name := range names {
		u, err := t.UA(name)
		if err != nil {
			return g1.NewObservation(kind, nil, []string{err.Error()})
		}
		sipOf, rtpOf = append(sipOf, netip.AddrPortFrom(u.IP, t.SIPPort)), append(rtpOf, netip.AddrPortFrom(u.IP, callCPort))
	}
	e := sip.Establish(bridge, call, sipOf[0], netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort))
	start := e.From.Add(time.Second)
	seen := !e.From.IsZero() && e.To.After(start)
	if e.From.IsZero() {
		voids = append(voids, "the bridge capture lacks the 200 to call c's INVITE")
		log, _ := sip.ReadSIPLog(filepath.Join(dir, out[0], "sip.log")) // a line that cannot be read leaves From zero
		if i := slices.IndexFunc(log, func(l sip.SIPLine) bool { return l.Status == 200 && l.Method == "INVITE" }); i >= 0 {
			e.From = log[i].At
		}
	}
	if e.To.IsZero() {
		voids = append(voids, "the bridge capture lacks call c's BYE")
	}
	var fails []string
	for i, sender := range names {
		peer, to := 1-i, e.To
		add := func(f, v []string) { // a gap of the capture may come twice
			for _, w := range []struct {
				all  *[]string
				whys []string
			}{{&fails, f}, {&voids, v}} {
				for _, why := range w.whys {
					if why = sender + " to " + names[peer] + ": " + why; !slices.Contains(*w.all, why) {
						*w.all = append(*w.all, why)
					}
				}
			}
		}
		if to.IsZero() { // until the sender stopped
			ps, _ := sip.ReadPackets(filepath.Join(dir, out[i], "rtp-out.tsv"))
			if len(ps) > 0 {
				to = ps[len(ps)-1].At
			}
		}
		// The relay runs where the oracle's relay-1 ran.
		bound := batch.DDirMs[sender+"/relay-1/"+names[peer]]
		way := sip.Way{Sender: sender, Peer: names[peer], SIP: sipOf[i], PeerSIP: sipOf[peer], Call: call, Up: e.Relay[sipOf[i]], Down: rtpOf[peer],
			Bridge: bridge, Lost: lost, Bound: time.Duration(bound * float64(time.Millisecond)), Clock: diff}
		if seen {
			in, _ := sip.ReadPackets(filepath.Join(dir, out[peer], "rtp-in.tsv")) // JudgeLog says why it cannot be read
			add(way.Gaps(in, start, start, e.To))
		}
		if from, to := e.From.Add(time.Second+diff), to.Add(-diff); !e.From.IsZero() && to.After(from) {
			add(way.JudgeLog(dir, out[peer], from, to))
		} else {
			voids = append(voids, fmt.Sprintf("no time of call c is known in which %s hears %s", names[peer], sender))
		}
	}
	for _, whys := range [][]string{fails, voids} {
		for i := range whys {
			whys[i] = g0a.MaskText(dir, whys[i])
		}
	}
	return g1.NewObservation(kind, fails, voids)
}
