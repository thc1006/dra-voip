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
	"net/netip"
	"regexp"
	"slices"
	"strings"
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

// A delete of the bystander's call before a 408 that only ua-a's sip.log
// has, without the INVITE, fails M08. One after the 408 does not.
func TestSilentBystander(t *testing.T) {
	for _, tc := range []struct {
		after time.Duration // from the 408 to the delete
		want  string        // the start of m08-others
	}{
		{-time.Second, "m08-others fail: a delete of call "},
		{time.Millisecond, "m08-others void: "},
	} {
		r, c := m08Run(t)
		r.Run = silentCallee(r.Run, c)
		n := len(r.Bridge) - 1 // the 408
		at := r.Bridge[n].At
		r.Bridge = r.Bridge[:n]
		r.Clock = 20 * time.Millisecond
		r.A.SIP = r.A.SIP[1:]
		r.A.SIP[0].At = at.Add(r.Clock / 2)
		del := ngDatagram(99999, kamNG, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort), "command", "delete", "call-id", c.ID)
		del.At = at.Add(tc.after)
		r.add(del)
		r.BridgeStats.Frames-- // not whole
		obs, _ := M08(r)
		if got := said(obs); len(got) != 4 || !strings.HasPrefix(got[3], tc.want) {
			t.Errorf("a delete %s after the 408: got %q, want %q", tc.after, got, tc.want)
		}
	}
}

// A 408 that ua-a got because ua-b fell silent voids each case. It fails
// them when Kamailio did not send the INVITE on, or got a final response.
func TestSilentCallee(t *testing.T) {
	t.Parallel()
	m09, m09c := m09Run(t, 200*time.Second, 600)
	m06, m06c := m06Run(t)
	ng13, ng13c := ng13Run(t)
	hold := func(r Run) ([]g1.Observation, []string) {
		x := m06
		x.Run = r
		return M06Hold(x)
	}
	begun := ng13.Bridge[0].At.Add(time.Minute)
	steady := func(r Run) ([]g1.Observation, []string) {
		fails, voids, notes := Steady(r, begun)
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
		if failed(func(r *Run) {
			r.Bridge = r.Bridge[:len(r.Bridge)-1]
			r.BridgeStats.Frames--
		}) {
			t.Errorf("%s: ua-b silent, the 408 not captured: fails, want void", name)
		}
		if !failed(func(r *Run) {
			r.Bridge = r.Bridge[:len(r.Bridge)-1]
			r.BridgeStats.Frames--
			r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
		}) {
			t.Errorf("%s: a 408 that a whole capture lacks: does not fail", name)
		}
		if failed(func(r *Run) { r.BridgeStats.Frames--; r.A.SIP = r.A.SIP[:1] }) {
			t.Errorf("%s: ua-b silent, the 408 only captured, the capture short of a frame: fails, want void", name)
		}
		if failed(func(r *Run) {
			r.Bridge, r.Unread = nil, map[string]string{"capture/bridge.pcap": "missing"}
		}) {
			t.Errorf("%s: ua-b silent, no capture: fails, want void", name)
		}
		// ua-a's clock, 3 minutes behind and without a bound, cuts nothing.
		behind := silent
		behind.Bridge = silent.Bridge[:len(silent.Bridge)-1]
		behind.BridgeStats.Frames--
		behind.Unread = map[string]string{clockRecords["ua-a"]: "missing"}
		behind.A.SIP = slices.Clone(silent.A.SIP)
		for i := range behind.A.SIP {
			behind.A.SIP[i].At = behind.A.SIP[i].At.Add(-3 * time.Minute)
		}
		for _, from := range []int{0, 1} { // with ua-a's INVITE in its log, and without
			r := behind
			r.A.SIP = behind.A.SIP[from:]
			if got := r.untilStop(time.Hour); got.Stopped == "" || len(got.Bridge) != len(r.Bridge) {
				t.Errorf("%s: the 408 not captured, ua-a's clock behind, its log from line %d: stopped %q with %d of %d frames, want all",
					name, from, got.Stopped, len(got.Bridge), len(r.Bridge))
			}
		}
		// ua-b's own log counts only when the capture is not whole.
		answered := append(slices.Clone(silent.B.SIP), SIPLine{At: silent.B.SIP[0].At.Add(time.Second), Sent: true, Start: "SIP/2.0 200 OK", Status: 200, CSeq: 1, Method: "INVITE"})
		if failed(func(r *Run) { r.B.SIP = answered }) {
			t.Errorf("%s: ua-b's 200 only in its sip.log, the capture whole: fails, want void", name)
		}
		if !failed(func(r *Run) { r.B.SIP = answered; r.BridgeStats.Frames-- }) {
			t.Errorf("%s: ua-b's 200 in its sip.log, the capture short of a frame: does not fail", name)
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
