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

package sip

import (
	"errors"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// CaptureJudges returns the oracle's sdp and packets judgments of call d,
// caller to callee, of planned length dur, from udps, what capture point
// point saw, and the call's legs. relay is the relay that took the call's
// first offer. The SDPs are those of the call's first INVITE transaction;
// without all four in udps, it returns an error.
func CaptureJudges(udps []capture.UDP, point string, t topology.Topology, d judge.Direction, dur time.Duration, relay topology.Relay) ([]judge.Judgment, judge.Legs, error) {
	// CheckSIP takes only a length that pjsua does, whole seconds up to 30
	// minutes, and does not use it otherwise.
	l, _ := g0a.CheckSIP(udps, t, g0a.Call{Caller: d.From, Callee: d.To, Duration: min(dur, 30*time.Minute).Truncate(time.Second)})
	s := l.SDPs
	s.Evidence = point
	for _, m := range []judge.SDPMsg{s.Offer, s.RelayOffer, s.RelayAnswer, s.Answer} {
		if m.At.IsZero() {
			return nil, judge.Legs{}, errors.New("the capture lacks an SDP of the call's first INVITE transaction")
		}
	}
	legs, js := judge.JudgeSDP(d, s, relay)
	return append(js, judge.JudgePackets(d, legs, udps, point, false)), legs, nil
}
