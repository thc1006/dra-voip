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

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// resumeEdge is what ResumeAudio leaves out of the audio after the resume
// at each end: the resume's own SIP exchange, and that of the BYE.
const resumeEdge = time.Second

// ResumeAudio judges x04-a-resume-audio: in the lab's bridge capture the
// hold and the resume of call a are re-INVITEs of its one dialog, both
// accepted, with the call's media addresses unchanged and no BYE before
// row 10, and each UA's recording has its peer's tone after the resume.
func ResumeAudio(dir, variant string) (g1.Observation, error) {
	fails, voids, err := sameDialog(dir)
	void := func(err error) {
		if err != nil {
			voids = append(voids, fmt.Sprintf("call a's resume is not judged: %v", g0a.MaskText(dir, err.Error())))
		}
	}
	void(err)
	f, v, err := resumed(dir, variant)
	fails, voids = append(fails, f...), append(voids, v...)
	void(err)
	return g1.NewObservation("x04-a-resume-audio", fails, voids), nil
}

// sameDialog judges the SIP of call a. With holes in the capture a
// failed CheckDialog voids it; a BYE, 408 or 481 before row 10 or a
// changed media address still fails it.
func sameDialog(dir string) (fails, voids []string, err error) {
	id, err := callID(dir, "a")
	if err == nil && id == "" {
		err = errors.New("call a has no Call-ID")
	}
	if err != nil {
		return nil, nil, err
	}
	steps, at, err := stepTimes(dir)
	if err != nil {
		return nil, nil, err
	}
	end := slices.Index(steps, "row 10")
	if end < 0 {
		return nil, nil, errors.New("steps.txt has no row 10")
	}
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, nil, err
	}
	_, holes := captureHoles(dir, "bridge", st)

	t := topology.G0b()
	a, errA := t.UA("ua-a")
	b, errB := t.UA("ua-b")
	if err := errors.Join(errA, errB); err != nil {
		return nil, nil, err
	}
	kamailio := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	media := map[[2]netip.AddrPort]netip.AddrPort{} // the first on each hop
	udps = slices.DeleteFunc(udps, func(u capture.UDP) bool {
		m, err := sipmsg.Parse(u.Payload)
		return err != nil || m.CallID != id
	})
	for _, u := range udps {
		m, _ := sipmsg.Parse(u.Payload) // parsed above
		if u.At.Before(at[end]) && (m.IsRequest && m.Method == "BYE" || m.Status == 408 || m.Status == 481) {
			what := fmt.Sprint(m.Status)
			if m.IsRequest {
				what = m.Method
			}
			fails = append(fails, fmt.Sprintf("call a had a %s, CSeq %d %s, before row 10", what, m.CSeqNum, m.CSeqMethod))
		}
		s, err := g0a.AudioSDP(m)
		if err != nil {
			continue
		}
		hop, to := [2]netip.AddrPort{u.Src, u.Dst}, netip.AddrPortFrom(s.ConnAddr, s.Audio.Port)
		if first, ok := media[hop]; !ok {
			media[hop] = to
		} else if first != to {
			fails = append(fails, fmt.Sprintf("an SDP of call a from %s to %s names %s, the first %s", u.Src, u.Dst, to, first))
		}
	}
	offers := []g0a.Offer{{Dir: "sendrecv"}, {Dir: "inactive"}, {Dir: "sendrecv"}}
	for _, c := range g0a.CheckDialog(udps, netip.AddrPortFrom(a.IP, t.SIPPort), kamailio, netip.AddrPortFrom(b.IP, t.SIPPort), offers) {
		switch {
		case c.Err == nil:
		case len(holes) > 0:
			voids = append(voids, fmt.Sprintf("call a's %s, with a hole in the capture: %v", c.Name, c.Err))
		default:
			fails = append(fails, fmt.Sprintf("call a's %s: %v", c.Name, c.Err))
		}
	}
	return fails, append(voids, holes...), nil
}

// resumed judges what each UA of call a recorded after its peer, which
// sent nothing during the hold, sent again.
func resumed(dir, variant string) (fails, voids []string, err error) {
	calls, err := placedCalls(dir, variant)
	if err != nil {
		return nil, nil, err
	}
	sides, err := readSides(dir, calls[0])
	if err != nil {
		return nil, nil, err
	}
	p, err := oracle.LoadByHash(oracleG0b)
	if err != nil {
		return nil, nil, err
	}
	batch, err := p.Batch("g0b")
	if err != nil {
		return nil, nil, err
	}
	for _, s := range sides {
		again, pause := 0, sip.MaxGap
		for i := 1; i < len(s.Out); i++ {
			if d := s.Out[i].At.Sub(s.Out[i-1].At); d > pause {
				again, pause = i, d
			}
		}
		if again == 0 {
			voids = append(voids, fmt.Sprintf("%s sent without a pause for the hold", s.from))
			continue
		}
		res, err := s.Pass(s.Out[again].At.Add(resumeEdge), s.Out[len(s.Out)-1].At.Add(-resumeEdge), p, batch)
		if err != nil {
			voids = append(voids, fmt.Sprintf("%s after the resume: %v", s.to, err))
			continue
		}
		for _, why := range res.Reasons {
			why = fmt.Sprintf("%s after the resume: %s", s.to, why)
			if res.Result == "fail" {
				fails = append(fails, why)
			} else {
				voids = append(voids, why)
			}
		}
	}
	return fails, voids, nil
}
