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
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Hold judges x04-a-hold on the lab's bridge capture: in row 7 Kamailio
// sent the gate of A's block the offer and the answer of call a's hold,
// and from row 8 to row 9 no RTP went between the call's UAs and that
// block. The scripted UAs send no RTCP, so nothing is said of it.
func Hold(dir, variant string) (g1.Observation, error) {
	e := readEars(dir, variant)
	fails, voids, err := e.held(dir)
	if err != nil {
		voids = append(voids, fmt.Sprintf("the hold is not judged: %v", g0a.MaskText(dir, err.Error())))
	}
	return g1.NewObservation("x04-a-hold", fails, append(voids, e.holes...)), nil
}

func (e *ears) held(dir string) (fails, voids []string, err error) {
	a, ok := e.calls["a"]
	if !ok || a.block.Name == "" {
		return nil, nil, errors.New("call a's block is not known")
	}
	steps, at, err := stepTimes(dir)
	i := slices.Index(steps, "row 7")
	if i < 0 || i+1 == len(steps) {
		return nil, nil, errors.Join(err, errors.New("steps.txt has no row 7 with a row after it"))
	}
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	fails, void, err := e.holdSent(dir, a, lab.Window{From: at[i], To: at[i+1]})
	if voids = append(voids, void...); err != nil { // RTP in the hold still fails
		voids = append(voids, fmt.Sprintf("the hold's offer and answer are not judged: %v", g0a.MaskText(dir, err.Error())))
	}
	// A run that stopped is judged as far as it came.
	j := slices.Index(steps, "row 9")
	if j < 0 {
		j = len(steps) - 1
		voids = append(voids, "steps.txt has no row 9")
	}
	f, v := e.quiet(a, lab.Window{From: at[i+1], To: at[j]})
	return append(fails, f...), append(voids, v...), nil
}

// holdSent judges that in w Kamailio sent c's gate an offer and an answer:
// ua-a's INVITE needs the first, ua-b's 2xx to it the second.
func (e *ears) holdSent(dir string, c placed, w lab.Window) (fails, voids []string, err error) {
	id, err := callID(dir, c.name)
	if err == nil && id == "" {
		err = fmt.Errorf("call %s has no Call-ID", c.name)
	}
	if err != nil {
		return nil, nil, err
	}
	t := topology.G0b()
	gate, err := netip.ParseAddrPort(fmt.Sprintf("%s:%d", c.block.GateIngress.BindIP, c.block.GateIngress.Port))
	if err != nil {
		return nil, nil, err
	}
	in := slices.DeleteFunc(slices.Clone(e.bridge), func(u capture.UDP) bool { return u.At.Before(w.From) || !u.At.Before(w.To) })
	reqs, err := g2.KamailioRequests(in, t.Kamailio.IP, gate, id)
	if err != nil {
		return nil, nil, err
	}
	for i, cmd := range []string{"offer", "answer"} {
		ua := netip.AddrPortFrom(c.uas[i].IP, t.SIPPort)
		asked := slices.ContainsFunc(in, func(u capture.UDP) bool {
			m, err := sipmsg.Parse(u.Payload)
			return err == nil && u.Src == ua && m.CallID == id && m.CSeqMethod == "INVITE" && (cmd == "offer" && m.IsRequest || cmd == "answer" && m.Status/100 == 2)
		})
		sent := slices.ContainsFunc(reqs, func(r ngstream.Message) bool { return r.Value["command"] == cmd })
		switch {
		case sent:
		case !asked:
			voids = append(voids, fmt.Sprintf("the bridge capture has no SDP of the hold from %s, and no %s of it to A's gate", c.uas[i].Name, cmd))
		case len(e.lost) > 0:
			voids = append(voids, fmt.Sprintf("the bridge capture has no %s of the hold to A's gate, but may lack it", cmd))
		default:
			fails = append(fails, fmt.Sprintf("Kamailio sent A's gate no %s of the hold", cmd))
		}
	}
	return fails, voids, nil
}

// quiet judges that no RTP went between c's UAs and its block in w. What
// the relay sent fails it, unless a UA sent some or the capture may lack
// that: x04-a-resume-audio judges the direction that each UA was given.
func (e *ears) quiet(c placed, w lab.Window) (fails, voids []string) {
	var up, down int
	for _, u := range e.bridge {
		if u.At.Before(w.From) || !u.At.Before(w.To) {
			continue
		}
		for _, ua := range c.uas {
			switch rtp := netip.AddrPortFrom(ua.IP, c.port); {
			case u.Src == rtp && inMedia(c.block, u.Dst):
				up++
			case inMedia(c.block, u.Src) && u.Dst == rtp:
				down++
			}
		}
	}
	why := fmt.Sprintf("during the hold A's block sent the UAs %d RTP packets and got %d from them", down, up)
	switch {
	case down > 0 && up == 0 && len(e.lost) == 0:
		fails = append(fails, why)
	case down > 0 || up > 0:
		voids = append(voids, why)
	}
	return fails, voids
}
