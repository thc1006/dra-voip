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

package m05

import (
	"cmp"
	"errors"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// c1UAs and c2UAs are the callers and the callees of c1 and c2.
var c1UAs, c2UAs = [2]string{"ua-a", "ua-b"}, [2]string{"ua-c", "ua-d"}

// callMedia judges m05-NAME-media for call name, c1 or c2, between uas: from
// a second after its answer to its BYE, neither UA waits more than sip.MaxGap
// for a packet from R, but for the hold that c1 plans. rtp.pcap has the UAs'
// media as R's node saw it, and lost says why bridge is not whole.
// sip.Way.Gaps says which gaps are void.
func callMedia(dir string, t topology.Topology, name string, uas [2]string, bridge []capture.UDP, lost error, ids []string, b oracle.Batch) g1.Observation {
	media, err := g2.ReadCapture(dir, "rtp.pcap", "rtp.pcap.stderr")
	why := ""
	if err := cmp.Or(lost, err); err != nil {
		why = err.Error()
	}
	kind, files := "m05-"+name+"-media", name+"-1"
	void := func(why string) g1.Observation { return g1.NewObservation(kind, nil, []string{why}) }
	uaA, aerr := t.UA(uas[0])
	uaB, berr := t.UA(uas[1])
	if err := cmp.Or(aerr, berr); err != nil {
		return void(err.Error())
	}
	if len(ids) == 0 {
		return void("no try of " + name + " is known")
	}
	sipOf := func(u topology.UA) netip.AddrPort { return netip.AddrPortFrom(u.IP, t.SIPPort) }
	c := sip.Establish(bridge, ids[0], sipOf(uaA), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort))
	// A line that cannot be read can only leave a time unknown.
	logA, _ := sip.ReadSIPLog(filepath.Join(dir, files, uaA.Name, "out", "sip.log"))
	var fails, voids []string
	if c.From.IsZero() {
		no200 := "the bridge capture lacks the 200 to " + name + "'s INVITE"
		i := slices.IndexFunc(logA, func(l sip.SIPLine) bool { return l.Status == 200 && l.Method == "INVITE" && l.CSeq == 1 })
		if i < 0 {
			return void(no200 + ", and so does " + uaA.Name + "'s log")
		}
		c.From, voids = logA[i].At, append(voids, no200)
	}
	noBYE := c.To.IsZero()
	if noBYE {
		// A gap can still show up to the call's last media in the capture's time,
		// which the UAs' logs have too if rtp.pcap is missing or cut.
		voids = append(voids, "the bridge capture lacks "+name+"'s BYE")
		var seen []time.Time
		for _, u := range media {
			if u.Dst == c.Relay[sipOf(uaA)] || u.Dst == c.Relay[sipOf(uaB)] {
				seen = append(seen, u.At)
			}
		}
		for _, u := range []topology.UA{uaA, uaB} {
			in, _ := sip.ReadPackets(filepath.Join(dir, files, u.Name, "out", "rtp-in.tsv"))
			for _, p := range in {
				seen = append(seen, p.At)
			}
		}
		for _, at := range seen {
			if at.After(c.To) && !at.After(bridge[len(bridge)-1].At) {
				c.To = at
			}
		}
	}
	from := c.From.Add(time.Second)
	all := slices.SortedStableFunc(slices.Values(slices.Concat(bridge, media)), func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	if !c.To.After(from) {
		voids = append(voids, "nothing of "+name+" can be judged from a second after its answer on")
	}
	for i, d := range [][2]topology.UA{{uaA, uaB}, {uaB, uaA}} {
		s, h := d[0], d[1]
		// R runs where the oracle's relay-1 ran, and c2's UAs where c1's do.
		key := c1UAs[i] + "/relay-1/" + c1UAs[1-i]
		ms, ok := b.DDirMs[key]
		if !ok {
			voids = append(voids, "the oracle has no transit bound for "+key)
		}
		way := sip.Way{Sender: s.Name, Peer: h.Name, SIP: sipOf(s), PeerSIP: sipOf(h), Call: ids[0], Holds: c.Hold,
			Up: c.Relay[sipOf(s)], Down: netip.AddrPortFrom(h.IP, h.RTPPort), Bridge: all, Lost: why, Bound: time.Duration(ms * float64(time.Millisecond))}
		// Only ua-b stops sending in the hold.
		way.Pauses, way.HoldLog, way.NoEnd = s.Name == "ua-b", logA, noBYE
		if lost == nil || errors.Is(lost, errUnseen) {
			way.Covers = bridge[len(bridge)-1].At
		}
		f, v := way.JudgeLog(dir, filepath.Join(files, h.Name, "out"), from, c.To)
		for _, why := range f {
			fails = append(fails, name+", "+s.Name+" to "+h.Name+": "+why)
		}
		for _, why := range v {
			voids = append(voids, name+", "+s.Name+" to "+h.Name+": "+why)
		}
	}
	for _, whys := range [][]string{fails, voids} {
		for i := range whys {
			whys[i] = g0a.MaskText(dir, whys[i])
		}
	}
	return g1.NewObservation(kind, fails, voids)
}
