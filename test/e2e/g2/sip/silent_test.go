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
	"bytes"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// silentCallee returns r whose ua-b got the INVITE of call c and sent
// nothing, so that Kamailio answered ua-a with 408 after 2 minutes.
func silentCallee(r Run, c call) Run {
	// The capture is of a pjsua call, and sipua's INVITE has CSeq 1.
	cseq := regexp.MustCompile(`CSeq: \d+ INVITE`)
	n := 1 + slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		m, err := sipmsg.Parse(u.Payload)
		return err == nil && m.IsRequest && m.Method == "INVITE" && u.Dst == uaBSIP
	})
	frames := len(r.Bridge) - n - 1
	r.Bridge = slices.Clone(r.Bridge[:n])
	for i, u := range r.Bridge {
		r.Bridge[i].Payload = cseq.ReplaceAll(bytes.Clone(u.Payload), []byte("CSeq: 1 INVITE"))
	}
	const gaveUp = "SIP/2.0 408 Request Timeout"
	r = withSIP(r, r.Bridge[n-1].At.Add(2*time.Minute), kamSIP, uaASIP, gaveUp, "1 INVITE", c.ID)
	r.BridgeStats.Frames -= frames
	r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
	r.A.SIP = append(slices.Clone(r.A.SIP[:1]), SIPLine{At: r.A.SIP[0].At.Add(2 * time.Minute), Start: gaveUp, Status: 408, CSeq: 1, Method: "INVITE"})
	r.B.SIP = slices.Clone(r.B.SIP[:1])
	r.A.In, r.A.Out, r.B.In, r.B.Out = nil, nil, nil, nil
	return r
}

// A 408 that ua-a got because ua-b fell silent voids each case. It fails
// them when Kamailio did not send the INVITE on, or got a final response.
func TestSilentCallee(t *testing.T) {
	m09, m09c := m09Run(t, 200*time.Second, 600)
	m06, m06c := m06Run(t)
	ng13, ng13c := ng13Run(t)
	hold := func(r Run) ([]g1.Observation, []string) {
		x := m06
		x.Run = r
		return M06Hold(x)
	}
	steady := func(r Run) ([]g1.Observation, []string) {
		fails, voids, notes := Steady(r, r.Bridge[0].At.Add(time.Minute))
		return []g1.Observation{g1.NewObservation("steady", fails, voids)}, notes
	}
	for name, tc := range map[string]struct {
		run   Run
		c     call
		judge func(Run) ([]g1.Observation, []string)
	}{
		"M09":      {m09, m09c, M09},
		"M06 held": {m06.Run, m06c, hold},
		"M06 long": {m09, m09c, M06Long},
		"M13":      {ng13, ng13c, func(r Run) ([]g1.Observation, []string) { return M13(r, nil) }},
		"NG13":     {ng13, ng13c, NG13},
		"steady":   {ng13, ng13c, steady},
	} {
		silent := silentCallee(tc.run, tc.c)
		failed := func(change func(*Run)) bool {
			r := silent
			change(&r)
			obs, _ := tc.judge(r)
			t.Logf("%s: %v", name, obs)
			return slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Result == "fail" })
		}
		voided, _ := tc.judge(silent)
		if failed(func(*Run) {}) || !slices.ContainsFunc(voided, func(o g1.Observation) bool { return o.Result == "void" }) {
			t.Errorf("%s: ua-b silent: %v, want void", name, voided)
		}
		if failed(func(r *Run) { r.Unread = map[string]string{clockRecords["ua-a"]: "missing"} }) {
			t.Errorf("%s: ua-b silent, the clocks without a bound: fails, want void", name)
		}
		if failed(func(r *Run) { r.BridgeStats.Frames--; r.B.SIP = nil }) {
			t.Errorf("%s: ua-b silent, the capture short of a frame, no sip.log of ua-b: fails, want void", name)
		}
		at := silent.Bridge[len(silent.Bridge)-1].At
		if !failed(func(r *Run) {
			drop(r, func(u capture.UDP) bool { return u.Dst == uaBSIP })
			r.B.SIP = nil
		}) {
			t.Errorf("%s: no INVITE to ua-b: holds, want fail", name)
		}
		for _, status := range []string{"200 OK", "486 Busy Here"} {
			if !failed(func(r *Run) {
				*r = withSIP(*r, at.Add(-time.Second), uaBSIP, kamSIP, "SIP/2.0 "+status, "1 INVITE", tc.c.ID)
			}) {
				t.Errorf("%s: ua-b sent %s: does not fail", name, status)
			}
		}
	}
}
