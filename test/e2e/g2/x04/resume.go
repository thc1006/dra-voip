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
	"strings"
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
// accepted, on the two sides of the node's restart, with the call's media
// addresses unchanged and no BYE before row 10, and each UA's recording
// has its peer's tone after the resume.
func ResumeAudio(dir, variant string) (g1.Observation, error) {
	sent, fails, voids, err := sameDialog(dir)
	void := func(err error) {
		if err != nil {
			voids = append(voids, fmt.Sprintf("call a's resume is not judged: %v", g0a.MaskText(dir, err.Error())))
		}
	}
	void(err)
	f, v, err := resumed(dir, variant, sent)
	fails, voids = append(fails, f...), append(voids, v...)
	void(err)
	return g1.NewObservation("x04-a-resume-audio", fails, voids), nil
}

// reinvite is when ua-a sent an INVITE of call a, got the 2xx and sent
// its ACK.
type reinvite struct{ asked, accepted, acked time.Time }

// unsent reports whether ua-a left the 2xx without an ACK.
func (r reinvite) unsent() bool { return !r.accepted.IsZero() && r.acked.IsZero() }

// around reports whether at is no more than resumeEdge outside r.
func (r reinvite) around(at time.Time) bool {
	return !at.Before(r.asked.Add(-resumeEdge)) && !at.After(r.accepted.Add(resumeEdge))
}

// reinvites returns the INVITEs that caller sent kamailio in udps, the SIP
// of one call.
func reinvites(udps []capture.UDP, caller, kamailio netip.AddrPort) []reinvite {
	var out []reinvite
	var last uint32 // the CSeq number of the last of out
	for _, u := range udps {
		m, err := sipmsg.Parse(u.Payload)
		switch n := len(out); {
		case err != nil:
		case m.IsRequest && m.Method == "INVITE" && u.Src == caller && u.Dst == kamailio && (n == 0 || m.CSeqNum > last):
			out, last = append(out, reinvite{asked: u.At}), m.CSeqNum
		case m.Status/100 == 2 && m.CSeqMethod == "INVITE" && u.Src == kamailio && u.Dst == caller && n > 0 && m.CSeqNum == last && out[n-1].accepted.IsZero():
			out[n-1].accepted = u.At
		case m.IsRequest && m.Method == "ACK" && u.Src == caller && u.Dst == kamailio && n > 0 && m.CSeqNum == last && out[n-1].acked.IsZero():
			out[n-1].acked = u.At
		}
	}
	return out
}

// sameDialog judges the SIP of call a and returns ua-a's INVITEs. Beside
// holes in the capture a failed CheckDialog voids it, as does an INVITE
// or ACK that ua-a did not send or an INVITE out of its row: the driver
// has it send them. A BYE, 408, 481 or refused INVITE before row 10, or
// before the last row under 10 when steps.txt has no row 10, and a changed
// media address fail it.
func sameDialog(dir string) (sent []reinvite, fails, voids []string, err error) {
	id, err := callID(dir, "a")
	if err == nil && id == "" {
		err = errors.New("call a has no Call-ID")
	}
	if err != nil {
		return nil, nil, nil, err
	}
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, nil, nil, err
	}
	steps, at, err := stepTimes(dir)
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	holes := bridgeHoles(dir, st, steps, at)
	row := map[string]time.Time{} // the start of each step
	var end time.Time             // of row 10, or of the last row before it
	for i, s := range steps {
		row[s] = at[i]
		if s == "row 10" || strings.HasPrefix(s, "row ") && len(s) == len("row 9") {
			end = at[i]
		}
	}
	for _, r := range []string{"row 8", "row 9", "row 10"} {
		if row[r].IsZero() {
			voids = append(voids, "steps.txt has no "+r)
		}
	}

	t := topology.G0b()
	a, errA := t.UA("ua-a")
	b, errB := t.UA("ua-b")
	if err := errors.Join(errA, errB); err != nil {
		return nil, nil, nil, err
	}
	caller, kamailio := netip.AddrPortFrom(a.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
	media := map[[2]netip.AddrPort]netip.AddrPort{} // the first on each hop
	udps = slices.DeleteFunc(udps, func(u capture.UDP) bool {
		m, err := sipmsg.Parse(u.Payload)
		return err != nil || m.CallID != id
	})
	for _, u := range udps {
		m, _ := sipmsg.Parse(u.Payload) // parsed above
		if u.At.Before(end) && (m.IsRequest && m.Method == "BYE" || m.Status == 408 || m.Status == 481 ||
			m.Status >= 300 && m.CSeqMethod == "INVITE" && u.Dst == caller) {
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
	sent = reinvites(udps, caller, kamailio)
	offers := []g0a.Offer{{Dir: "sendrecv"}, {Dir: "inactive"}, {Dir: "sendrecv"}}
	for i, c := range g0a.CheckDialog(udps, caller, kamailio, netip.AddrPortFrom(b.IP, t.SIPPort), offers) {
		switch {
		case c.Err == nil:
		case len(holes) > 0 || len(sent) == 0 || i < len(offers) && (i >= len(sent) || sent[i].unsent()):
			voids = append(voids, fmt.Sprintf("call a's %s, with a hole in the capture or not sent by ua-a: %v", c.Name, c.Err))
		default:
			fails = append(fails, fmt.Sprintf("call a's %s: %v", c.Name, c.Err))
		}
	}
	voids = append(voids, holes...)
	if len(sent) < len(offers) || row["row 8"].IsZero() || row["row 9"].IsZero() {
		return sent, fails, voids, nil
	}
	// The driver has ua-a send each; the 2xx is the product's.
	if hold := sent[1]; !hold.asked.Before(row["row 8"]) || sent[2].asked.Before(row["row 9"]) {
		voids = append(voids, "ua-a did not send the hold before row 8 and the resume in row 9")
	} else if !hold.accepted.Before(row["row 8"]) {
		fails = append(fails, "call a's hold was accepted after row 8 began")
	}
	return sent, fails, voids, nil
}

// resumed judges what each UA of call a recorded after its peer, which
// sent nothing from the hold to the resume, the second and third of sent,
// sent again.
func resumed(dir, variant string, sent []reinvite) (fails, voids []string, err error) {
	calls, err := placedCalls(dir, variant) // an error is of a block, not needed here
	if len(calls) == 0 {
		return nil, nil, err
	}
	if len(sent) < 3 {
		return nil, nil, errors.New("the capture has no hold and resume of ua-a")
	}
	p, err := oracle.LoadByHash(oracleG0b)
	if err != nil {
		return nil, nil, err
	}
	batch, err := p.Batch("g0b")
	if err != nil {
		return nil, nil, err
	}
	voids = callExit(dir, "a")
	for _, s := range readSides(dir, calls[0]) {
		if len(s.holes) > 0 {
			voids = append(voids, s.holes...)
			continue
		}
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
		if from, to := s.Out[again-1].At, s.Out[again].At; !sent[1].around(from) || !sent[2].around(to) {
			voids = append(voids, fmt.Sprintf("%s's pause from %s to %s is not from call a's hold to its resume", s.from, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)))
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
