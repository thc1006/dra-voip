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

package offline

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/evidence"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// forked judges, by g0a.ForkBranch, the branch of call c to in.Fork that
// only rang: on the first point, which sees Kamailio's SIP and NG, and on
// the point that sees in.Fork. A check with no call to check is void. So is
// one that misses a message on a first point that is not whole, which adds a
// void of its own beside the checks. Without Kamailio's pick the check of the
// NG delete never holds; see notDeleted.
func forked(r runjson.Run, in Input, c g0a.Call, pts []seen, sight sights) []judge.Judgment {
	t, ring := in.Topology, in.Fork
	anyRelay := slices.Contains(in.NoPick, c.Caller)
	if anyRelay && len(t.Relays) > 0 {
		// ForkBranch checks no call without a relay, which only ngDeleted reads.
		t.Sets = map[string]int{c.Caller: t.Relays[0].SetID}
	}
	i := slices.IndexFunc(pts, func(p seen) bool { return p.ID == sight.point(ring) })
	ev := slices.Compact([]string{pts[0].ID, pts[i].ID})
	whole, why := fileHealth(r, pts[0]).Complete(r.Start, r.End)
	var js []judge.Judgment
	for _, ch := range g0a.ForkBranch(pts[0].udps, pts[i].udps, t, c, ring) {
		j := judge.Judgment{Kind: judge.Fork, Result: judge.Holds, Evidence: ev, EvidenceFrom: r.Start, EvidenceTo: r.End}
		noRelay := anyRelay && ch.Name == ngDeleted
		if noRelay && !errors.Is(ch.Err, g0a.ErrForkInput) {
			ch.Err = notDeleted(pts[0].udps, t, c, ring)
		}
		switch {
		case noRelay && ch.Err == nil:
			j.Result, j.Reasons = judge.Void, []string{noPick}
		case errors.Is(ch.Err, g0a.ErrForkInput), errors.Is(ch.Err, g0a.ErrForkMissing) && !whole:
			j.Result, j.Reasons = judge.Void, []string{judge.ObservationInput.Reason(ch.Name + ": " + ch.Err.Error())}
		case ch.Name == "fork no media":
			js = append(js, unheard(r, t, c, ring, pts[0], pts[i], ch.Err)...)
			continue
		case ch.Err != nil:
			j.Result, j.Reasons = judge.Fail, []string{judge.Content(judge.Fork).Reason(ch.Name + ": " + ch.Err.Error())}
		}
		js = append(js, j)
	}
	if !whole {
		js = append(js, judge.Judgment{Kind: judge.CaptureCompleteness, Result: judge.Void, Reasons: why,
			Evidence: []string{pts[0].ID}, EvidenceFrom: r.Start, EvidenceTo: r.End})
	}
	return js
}

// ngDeleted is ForkBranch's one check that reads the NG of the relay in the
// caller's set.
const ngDeleted = "fork ng deleted"

// notDeleted is the error of ngDeleted without Kamailio's pick, which may
// be any relay: nil if the check holds on one of them, otherwise the errors
// on all of them, joined. One g0a.ErrForkMissing among them is enough for
// errors.Is.
func notDeleted(udps []capture.UDP, t topology.Topology, c g0a.Call, ring string) error {
	var failed error
	for _, relay := range t.Relays {
		t.Sets = map[string]int{c.Caller: relay.SetID}
		checks := g0a.ForkBranch(udps, nil, t, c, ring)
		i := slices.IndexFunc(checks, func(ch g0a.Check) bool { return ch.Name == ngDeleted })
		if checks[i].Err == nil {
			return nil
		}
		err := fmt.Errorf("%s: %w", relay.Name, checks[i].Err)
		if failed != nil {
			err = fmt.Errorf("%w; %w", failed, err)
		}
		failed = err
	}
	return failed
}

// fileHealth is p's health in run.json, whose drops are the kernel's, with
// what p's file lost taken as drops too.
func fileHealth(r runjson.Run, p seen) evidence.Health {
	h := pointHealth(r.CaptureHealth, p.ID)
	if err := p.st.Lost(); err != nil {
		h.DropsOK, h.Reasons = false, append(h.Reasons, judge.ObservationCaptureDrops.Reason(p.ID+" "+err.Error()))
	}
	return h
}

// unheard judges ForkBranch's media check, whose error is err, as nothing
// seen at tap, the point that sees ring, from c's connect to its first BYE
// in cp. tap is ready for it only with SIP both to and from ring.
func unheard(r runjson.Run, t topology.Topology, c g0a.Call, ring string, cp, tap seen, err error) []judge.Judgment {
	_, connect, bye, _ := g0a.CallTimes(cp.udps, t, c)
	h := fileHealth(r, tap)
	ru, _ := t.UA(ring)
	sip := netip.AddrPortFrom(ru.IP, t.SIPPort)
	if !slices.ContainsFunc(tap.udps, func(u capture.UDP) bool { return u.Dst == sip }) ||
		!slices.ContainsFunc(tap.udps, func(u capture.UDP) bool { return u.Src == sip }) {
		h.ReadyOK, h.Reasons = false, append(h.Reasons, judge.ObservationCaptureReady.Reason("no SIP to and from "+ring))
	}
	var s judge.Seen
	if err != nil {
		s.Definite = 1
	}
	js := judge.NotSeen(judge.Fork, judge.Direction{}, s, []judge.Point{{ID: tap.ID, Health: h, Need: judge.Interval{From: connect, To: bye}}})
	if err != nil {
		js[0].Reasons = []string{judge.Content(judge.Fork).Reason("fork no media: " + err.Error())}
		// A failure needs evidence times, also when cp lacks the connect or the BYE.
		if js[0].EvidenceFrom.IsZero() {
			js[0].EvidenceFrom, js[0].EvidenceTo = r.Start, r.End
		}
	}
	return js
}
