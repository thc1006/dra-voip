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
	"fmt"
	"slices"
	"time"
)

// m13Codes are the codes ua-b refuses M13's two re-INVITEs with.
var m13Codes = []int{488, 491}

// m13Length is how long M13's call lasts from t0.
const m13Length = 30 * time.Second

// established returns t0, when ua-a got the 200 to its first INVITE, and
// that INVITE's CSeq, from a, ua-a's sip.log; ok is false without both.
func established(a []SIPLine) (t0 time.Time, cseq uint32, ok bool) {
	i := slices.IndexFunc(a, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" })
	if i < 0 {
		return time.Time{}, 0, false
	}
	j := slices.IndexFunc(a, func(l SIPLine) bool { return !l.Sent && l.Status == 200 && l.Method == "INVITE" })
	if j < 0 {
		return time.Time{}, 0, false
	}
	return a[j].At, a[i].CSeq, true
}

// reinvites returns the CSeq of each INVITE ua-a sent after its first.
func reinvites(a []SIPLine, first uint32) []uint32 {
	var cs []uint32
	for _, l := range a {
		if l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq != first && !slices.Contains(cs, l.CSeq) {
			cs = append(cs, l.CSeq)
		}
	}
	return cs
}

// final returns the first final response to INVITE cseq that a UA's
// lines show it sent, or received.
func final(lines []SIPLine, sent bool, cseq uint32) SIPLine {
	i := slices.IndexFunc(lines, func(l SIPLine) bool {
		return l.Sent == sent && l.Status >= 200 && l.Method == "INVITE" && l.CSeq == cseq
	})
	if i < 0 {
		return SIPLine{}
	}
	return lines[i]
}

// reached reports whether a UA's lines show it got INVITE cseq.
func reached(lines []SIPLine, cseq uint32) bool {
	return slices.ContainsFunc(lines, func(l SIPLine) bool { return !l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == cseq })
}

// byeFirst returns an error unless the first BYE, CANCEL, 408 or 481 of
// a UA's lines is a BYE it sent, as sent says, no earlier than end.
func byeFirst(lines []SIPLine, sent bool, end time.Time) error {
	i := slices.IndexFunc(lines, func(l SIPLine) bool {
		return l.Method == "BYE" || l.Method == "CANCEL" || l.Status == 408 || l.Status == 481
	})
	switch {
	case i < 0:
		return errors.New("no BYE")
	case lines[i].Status != 0 || lines[i].Method != "BYE" || lines[i].Sent != sent:
		return fmt.Errorf("%q (%d %s) came first", lines[i].Start, lines[i].CSeq, lines[i].Method)
	case lines[i].At.Before(end):
		return fmt.Errorf("the BYE at %s came before %s", lines[i].At.Format(time.TimeOnly), end.Format(time.TimeOnly))
	}
	return nil
}

// m13SIP returns why a and b, ua-a's and ua-b's sip.log, do not show M13
// from t0 with re-INVITEs cs: each reached ua-b, which refused it with
// its code of m13Codes, and ua-a got that code; then the call ended with
// ua-a's BYE at t0 plus m13Length, and no CANCEL, 408 or 481 before it.
// eps is how far the UAs' clocks may be apart.
func m13SIP(a, b []SIPLine, t0 time.Time, cs []uint32, eps time.Duration) []string {
	var fails []string
	if len(cs) != len(m13Codes) {
		fails = append(fails, fmt.Sprintf("ua-a sent re-INVITEs %v, want %d", cs, len(m13Codes)))
	}
	for i, c := range cs[:min(len(cs), len(m13Codes))] {
		sent, got := final(b, true, c), final(a, false, c)
		switch {
		case !reached(b, c):
			fails = append(fails, fmt.Sprintf("re-INVITE %d did not reach ua-b", c))
		case sent.Status != m13Codes[i]:
			fails = append(fails, fmt.Sprintf("ua-b answered re-INVITE %d with %d, want %d", c, sent.Status, m13Codes[i]))
		case got.Status != sent.Status:
			fails = append(fails, fmt.Sprintf("ua-a got %d to re-INVITE %d, ua-b sent %d", got.Status, c, sent.Status))
		}
	}
	if err := byeFirst(a, true, t0.Add(m13Length)); err != nil {
		fails = append(fails, "ua-a: "+err.Error())
	}
	if err := byeFirst(b, false, t0.Add(m13Length-eps)); err != nil {
		fails = append(fails, "ua-b: "+err.Error())
	}
	return fails
}
