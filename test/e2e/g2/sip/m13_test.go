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
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// m13Logs returns ua-a's and ua-b's sip.log of an M13 call.
func m13Logs(t *testing.T) (a, b []SIPLine) {
	t.Helper()
	a, err := ReadSIPLog(filepath.Join("testdata", "m13", "ua-a", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	b, err = ReadSIPLog(filepath.Join("testdata", "m13", "ua-b", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func TestM13SIP(t *testing.T) {
	a, b := m13Logs(t)
	t0, first, ok := established(a)
	cs := reinvites(a, first)
	if !ok || !t0.Equal(a[3].At) || first != 1 || !slices.Equal(cs, []uint32{2, 3}) {
		t.Fatalf("got t0 %s, INVITE %d, re-INVITEs %v, %v; want %s, 1, [2 3]", t0, first, cs, ok, a[3].At)
	}
	if _, _, ok := established(slices.Delete(slices.Clone(a), 3, 4)); ok {
		t.Error("no 200 at ua-a: the call was established")
	}
	at := func(lines []SIPLine, start string, cseq uint32) int {
		return slices.IndexFunc(lines, func(l SIPLine) bool { return strings.HasPrefix(l.Start, start) && l.CSeq == cseq })
	}
	for _, c := range []struct {
		name string
		edit func(a, b []SIPLine) ([]SIPLine, []SIPLine)
		want string
	}{
		{"the fixture", func(a, b []SIPLine) ([]SIPLine, []SIPLine) { return a, b }, ""},
		{"a 488 of Kamailio's", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return a, slices.Delete(b, at(b, "INVITE", 2), at(b, "SIP/2.0 488", 2)+1)
		}, "re-INVITE 2 did not reach ua-b"},
		{"a 486 of ua-b's", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "SIP/2.0 488", 2)].Status = 486
			return a, b
		}, "ua-b answered re-INVITE 2 with 486, want 488"},
		{"a 500 at ua-a", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[at(a, "SIP/2.0 491", 3)].Status = 500
			return a, b
		}, "ua-a got 500 to re-INVITE 3, ua-b sent 491"},
		{"one re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, at(a, "INVITE", 3), at(a, "ACK", 3)+1), b
		}, "ua-a sent re-INVITEs [2], want 2"},
		{"an early BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[at(a, "BYE", 4)].At = t0.Add(29 * time.Second)
			return a, b
		}, "ua-a: the BYE at 04:00:29 came before 04:00:30"},
		{"a CANCEL", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "BYE", 4), SIPLine{Sent: true, Start: "CANCEL sip:ua-b@10.77.0.22:5060 SIP/2.0", CSeq: 3, Method: "CANCEL"}), b
		}, `ua-a: "CANCEL sip:ua-b@10.77.0.22:5060 SIP/2.0" (3 CANCEL) came first`},
		{"a 100 to a re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "SIP/2.0 488", 2), SIPLine{Start: "SIP/2.0 100 trying", Status: 100, CSeq: 2, Method: "INVITE"}), b
		}, ""},
		{"ua-b's clock behind", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "BYE", 4)].At = t0.Add(m13Length - 500*time.Microsecond)
			return a, b
		}, ""},
		{"a 408", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "BYE", 4), SIPLine{Start: "SIP/2.0 408 Request Timeout", Status: 408, CSeq: 4, Method: "INFO"}), b
		}, `ua-a: "SIP/2.0 408 Request Timeout" (4 INFO) came first`},
		{"a 481", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "BYE", 4), SIPLine{Start: "SIP/2.0 481 Call/Transaction Does Not Exist", Status: 481, CSeq: 4, Method: "INFO"}), b
		}, `ua-a: "SIP/2.0 481 Call/Transaction Does Not Exist" (4 INFO) came first`},
		{"a BYE ua-b got early", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "BYE", 4)].At = t0.Add(29 * time.Second)
			return a, b
		}, "ua-b: the BYE at 04:00:29 came before 04:00:30"},
		{"a BYE ua-b sent", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "BYE", 4)].Sent = true
			return a, b
		}, `ua-b: "BYE sip:ua-b@10.77.0.22:5060 SIP/2.0" (4 BYE) came first`},
		{"no BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return a[:at(a, "BYE", 4)], b
		}, "ua-a: no BYE"},
	} {
		ca, cb := c.edit(slices.Clone(a), slices.Clone(b))
		if got := strings.Join(m13SIP(ca, cb, t0, reinvites(ca, first), time.Millisecond), "; "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
