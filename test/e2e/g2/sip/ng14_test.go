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
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// ng14Run returns a run of NG14's variant cancel: M13's, in which a CANCEL
// comes 5 ms before the end of each re-INVITE and that is a 487.
func ng14Run(t *testing.T) (Run, call) {
	t.Helper()
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = m13Logs(t)
	t0, _, _ := established(r.A.SIP)
	scripted(&r, t0, 31)
	bridged(&r, c.Legs)
	r.Epochs = []v1alpha1.RelayEpoch{{}}
	for _, u := range []*UA{&r.A, &r.B} {
		var ls []SIPLine
		for _, l := range u.SIP {
			if l.Status == 488 || l.Status == 491 {
				l.Start, l.Status = "SIP/2.0 487 Request Terminated", 487
				toKam := u == &r.A
				for _, m := range []SIPLine{{Sent: toKam, Start: "CANCEL sip:ua-b@10.77.0.22:5060 SIP/2.0"}, {Sent: !toKam, Start: "SIP/2.0 200 OK", Status: 200}} {
					m.At, m.CSeq, m.Method = l.At.Add(-5*time.Millisecond), l.CSeq, "CANCEL"
					ls = append(ls, m)
				}
			}
			ls = append(ls, l)
		}
		u.SIP = ls
	}
	r = byeAfter(answeredAt(r, t0), m13Length)
	b, _ := r.Topology.UA("ua-b")
	bSIP := netip.AddrPortFrom(b.IP, r.Topology.SIPPort)
	// Of ua-b's side only its 100s and the CANCELs.
	lines := slices.Clone(r.A.SIP)
	for _, l := range r.B.SIP {
		if l.Method == "CANCEL" {
			lines = append(lines, l)
		}
		if l.Method == "INVITE" && l.Status == 0 {
			lines = append(lines, SIPLine{At: l.At.Add(time.Millisecond), Sent: true, Start: "SIP/2.0 100 Trying", Status: 100, CSeq: l.CSeq, Method: "INVITE"})
		}
	}
	for i, l := range lines {
		if l.CSeq != 2 && l.CSeq != 3 {
			continue
		}
		src, dst := uaASIP, kamSIP
		if i >= len(r.A.SIP) {
			src = bSIP
		}
		if !l.Sent {
			src, dst = dst, src
		}
		m := sipua.Msg{Start: l.Start, Hdrs: [][2]string{{"call-id", c.ID}, {"to", "<sip:ua-b@10.77.0.22>;tag=b"}, {"cseq", fmt.Sprint(l.CSeq, " ", l.Method)}}}
		r.Bridge = append(r.Bridge, capture.UDP{At: l.At, Src: src, Dst: dst, Payload: m.Bytes()})
	}
	slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	return r, c
}

func TestNG14SIP(t *testing.T) {
	t.Parallel()
	good, _ := ng14Run(t)
	is := func(status int, method string, cseq uint32) func(SIPLine) bool {
		return func(l SIPLine) bool { return l.Status == status && l.Method == method && l.CSeq == cseq }
	}
	edit := func(ls []SIPLine, which func(SIPLine) bool, f func(*SIPLine)) []SIPLine {
		ls = slices.Clone(ls)
		f(&ls[slices.IndexFunc(ls, which)])
		return ls
	}
	drop := func(ls []SIPLine, which func(SIPLine) bool) []SIPLine {
		return slices.DeleteFunc(slices.Clone(ls), which)
	}
	// Kamailio keeps the first CANCEL, so ua-b's script does not end.
	b, _ := good.Topology.UA("ua-b")
	keeps := func(r *Run) {
		r.B.SIP, r.B.Exit = drop(r.B.SIP, is(0, "CANCEL", 2)), "1"
		r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool {
			return u.Dst.Addr() == b.IP && bytes.HasPrefix(u.Payload, []byte("CANCEL ")) && bytes.Contains(bytes.ToLower(u.Payload), []byte("cseq: 2 cancel"))
		})
	}
	for _, tc := range []struct {
		name string
		edit func(r *Run)
		want string // the result, and a part of its reasons
		why  string
	}{
		{"canceled twice", func(*Run) {}, "holds", ""},
		{"no CANCEL of the second", func(r *Run) { r.A.SIP = drop(r.A.SIP, is(0, "CANCEL", 3)) }, "fail", "ua-a sent no CANCEL of re-INVITE 3"},
		{"a CANCEL that Kamailio kept", func(r *Run) { r.B.SIP = drop(r.B.SIP, is(0, "CANCEL", 2)) }, "fail", "the CANCEL of re-INVITE 2 did not reach ua-b"},
		{"the same, as ua-b's sipua then ends", keeps, "fail", "Kamailio got ua-a's CANCEL of re-INVITE 2 and sent ua-b none"},
		{"the same, a frame lost", func(r *Run) {
			keeps(r)
			r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames+1, 1)
		}, "void", "ua-b's sipua exited"},
		{"the same, the capture cut within a second", func(r *Run) {
			keeps(r)
			end := r.A.SIP[slices.IndexFunc(r.A.SIP, is(0, "CANCEL", 2))].At.Add(900 * time.Millisecond)
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.At.After(end) })
		}, "void", "ua-b's sipua exited"},
		{"the same, within a second of ua-b's late 100", func(r *Run) {
			keeps(r)
			at := r.A.SIP[slices.IndexFunc(r.A.SIP, is(0, "CANCEL", 2))].At.Add(1500 * time.Millisecond)
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return u.At.After(at.Add(900 * time.Millisecond)) })
			r.Bridge[slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
				return u.Src.Addr() == b.IP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 100 Trying")) && bytes.Contains(bytes.ToLower(u.Payload), []byte("cseq: 2 invite"))
			})].At = at
		}, "void", "ua-b's sipua exited"},
		{"a CANCEL kept as ua-b sent no 100", func(r *Run) { keeps(r); r.Bridge = without(*r, "SIP/2.0 100 Trying").Bridge }, "void", "ua-b's sipua exited"},
		{"ua-b's log cut before the CANCEL", func(r *Run) { r.B.SIP, r.B.Exit = drop(r.B.SIP, is(0, "CANCEL", 2)), "1" }, "void", "ua-b's sipua exited"},
		{"a CANCEL answered with 481", func(r *Run) {
			r.A.SIP = edit(r.A.SIP, is(200, "CANCEL", 2), func(l *SIPLine) { l.Start, l.Status = "SIP/2.0 481 Call/Transaction Does Not Exist", 481 })
		}, "fail", `"SIP/2.0 481 Call/Transaction Does Not Exist" (2 CANCEL) came first`},
		{"a 200 for the 487 at ua-a", func(r *Run) {
			r.A.SIP = edit(r.A.SIP, is(487, "INVITE", 3), func(l *SIPLine) { l.Start, l.Status = "SIP/2.0 200 OK", 200 })
		}, "fail", "ua-a got 200 to re-INVITE 3, want 487"},
		{"a CANCEL of another request", func(r *Run) {
			r.A.SIP = edit(r.A.SIP, is(0, "CANCEL", 3), func(l *SIPLine) { l.CSeq = 4 })
		}, "fail", "(4 CANCEL) came first"},
		// The CANCELs of the capture end no call too early either.
		{"no sip.log of ua-a", func(r *Run) { *r = lacking(*r, "ua-a/out/sip.log"); r.A.SIP = nil }, "void", "ua-a/out/sip.log: missing"},
		// Without the time of the stop, a BYE or CANCEL of ua-a's shows it.
		{"ua-a stopped at an unknown time, after a 500", func(r *Run) {
			r.A.SIP = edit(r.A.SIP, is(487, "INVITE", 3), func(l *SIPLine) { l.Start, l.Status = "SIP/2.0 500 Server Internal Error", 500 })
			r.A.Exit = "1"
			*r = lacking(*r, "ua-a/stopped")
		}, "fail", "ua-a got 500 to re-INVITE 3, want 487"},
	} {
		r := good
		tc.edit(&r)
		obs, _ := NG14(r, nil)
		if got := obs[0]; got.Kind != "ng14-sip" || string(got.Result) != tc.want || !strings.Contains(fmt.Sprint(got.Reasons), tc.why) {
			t.Errorf("%s: %s %s %q, want ng14-sip %s with %q", tc.name, got.Kind, got.Result, got.Reasons, tc.want, tc.why)
		}
	}
	// ua-b refuses M13's re-INVITEs, so a CANCEL there ends the call.
	if obs, _ := M13(good, nil); obs[0].Result != "fail" || !strings.Contains(fmt.Sprint(obs[0].Reasons), "(2 CANCEL) came first") {
		t.Errorf("M13 of canceled re-INVITEs: %s %q, want fail for the CANCEL", obs[0].Result, obs[0].Reasons)
	}
}

// NG14's other rows are M13's, under its own name.
func TestNG14Rows(t *testing.T) {
	r, c := ng14Run(t)
	reply, err := os.ReadFile(filepath.Join("testdata", "m13", "query.bencode"))
	if err != nil {
		t.Fatal(err)
	}
	t0, _, _ := established(r.A.SIP)
	obs, _ := NG14(r, []Query{{Relay: "10.77.0.11:25001", CallID: c.ID, Reply: reply, At: t0.Add(25 * time.Second)}})
	// The capture has no NG of a restore.
	want := "ng14-sip holds, ng14-ng fail, ng14-media holds, ng14-query holds, ng14-block holds"
	if got := kinds(obs); got != want || !strings.Contains(fmt.Sprint(obs[1].Reasons), "re-INVITE 2: no offer") {
		t.Errorf("NG14 = %s, ng14-ng %q; want %s, no restore", got, obs[1].Reasons, want)
	}
}
