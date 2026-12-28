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
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// callB judges on the lab's bridge capture that call b went on without a
// gap over sip.MaxGap to either UA, from the step after row 6, which set
// it up, to row 20, which ends it, or to the last row of a run that
// stopped before.
func callB(dir, variant string) (fails, voids []string) {
	e := readEars(dir, variant)
	voids = e.voids
	b, ok := e.calls["b"]
	plan, err := Steps(variant)
	if !ok || err != nil {
		return nil, append(voids, "the run places no call b")
	}
	steps, at, _ := stepTimes(dir) // readEars reports the error
	i, j := slices.Index(steps, "row "+plan[slices.Index(plan, "6")+1]), slices.Index(steps, "row 20")
	if i < 0 {
		return nil, append(voids, "steps.txt has no row after row 6")
	}
	if j < 0 {
		voids = append(voids, "steps.txt has no row 20")
		for j = len(steps) - 1; !strings.HasPrefix(steps[j], "row "); j-- {
		}
	}
	id, err := callID(dir, "b")
	if err == nil && id == "" {
		err = errors.New("call b has no Call-ID")
	}
	if err != nil { // a gap in which the UA sent on still fails
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	w := lab.Window{From: at[i], To: at[j]}
	if why := e.ended(b, id, w.To); why != "" && len(e.lost) > 0 {
		voids = append(voids, why+", but the capture may lack the UA's")
	} else if why != "" {
		fails = append(fails, why)
	}
	for k := range b.uas {
		f, v := e.gaps(b, id, b.uas[k], b.uas[1-k], w)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	return fails, voids
}

// ended names a BYE of call id that Kamailio sent a UA of c before to,
// although no UA had sent one, or returns "".
func (e *ears) ended(c placed, id string, to time.Time) string {
	t := topology.G0b()
	kamailio := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	sent := false
	for _, u := range e.bridge {
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CallID != id || !m.IsRequest || m.Method != "BYE" || !u.At.Before(to) {
			continue
		}
		if sent = sent || u.Src != kamailio; !sent {
			return fmt.Sprintf("Kamailio sent %s a BYE of call %s at %s that no UA had sent", u.Dst, c.name, u.At.UTC().Format(time.RFC3339Nano))
		}
	}
	return ""
}

// gaps judges, by sip.Way, what c's relay sent the UA to in w, while from
// sent. A gap in a stall of the driver, or when its stalls are not known,
// is void: the lab host may have stalled too.
func (e *ears) gaps(c placed, id string, from, to topology.UA, w lab.Window) (fails, voids []string) {
	sipPort := topology.G0b().SIPPort
	src, dst := netip.AddrPortFrom(from.IP, c.port), netip.AddrPortFrom(to.IP, c.port)
	way := sip.Way{Sender: from.Name, SIP: netip.AddrPortFrom(from.IP, sipPort), Peer: to.Name, PeerSIP: netip.AddrPortFrom(to.IP, sipPort),
		Call: id, Down: dst, Lost: strings.Join(e.lost, "; ")}
	// The oracle's lab has these UAs on another worker's relay.
	if ds := slices.Collect(maps.Values(e.batch.DDirMs)); len(ds) > 0 {
		way.Bound = time.Duration(slices.Max(ds) * float64(time.Millisecond))
	}
	var first, last time.Time
	for _, u := range e.bridge {
		if u.Src == src && inMedia(c.block, u.Dst) {
			if first.IsZero() {
				first, way.Up = u.At, u.Dst
			}
			last = u.At
		}
	}
	who := fmt.Sprintf("call %s, %s to %s", c.name, from.Name, to.Name)
	if first.IsZero() {
		return nil, []string{fmt.Sprintf("%s: the bridge capture has no RTP from %s to the relay", who, from.Name)}
	}
	way.Bridge = slices.DeleteFunc(slices.Clone(e.bridge), func(u capture.UDP) bool { return u.Dst == dst && !inMedia(c.block, u.Src) })
	if first.After(w.From.Add(sip.MaxGap)) || last.Add(sip.MaxGap).Before(w.To) {
		voids = append(voids, fmt.Sprintf("%s: %s sent the relay RTP only from %s to %s", who, from.Name, first.UTC().Format(time.RFC3339Nano), last.UTC().Format(time.RFC3339Nano)))
	}
	start, end := later(w.From, first), earlier(w.To, last)
	at := start
	judge := func(to time.Time, doubt bool) {
		f, v := way.Gaps(nil, at, at, to)
		if doubt {
			f, v = nil, append(v, f...)
		}
		for _, why := range f {
			fails = append(fails, who+": "+why)
		}
		for _, why := range v {
			voids = append(voids, who+": "+why)
		}
		at = later(at, to)
	}
	for _, s := range e.stalls {
		judge(earlier(end, s.From), e.unsure)
		judge(earlier(end, s.To), true)
	}
	judge(end, e.unsure)
	if len(fails)+len(voids) == 0 { // a gap may lie across a stall's edge
		at = start
		judge(end, true)
	}
	return fails, voids
}
