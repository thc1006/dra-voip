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

package g0a

import (
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// dialogMsg is sipMsg for call c1 with From tag from and To tag to, if any.
func dialogMsg(start, cseq, from, to, body string) []byte {
	m := sipMsg(start, cseq, "c1", "ua-a", body)
	m = bytes.Replace(m, []byte(";tag=a\r\n"), []byte(";tag="+from+"\r\n"), 1)
	if to != "" {
		m = bytes.Replace(m, []byte("10.77.10.22>\r\n"), []byte("10.77.10.22>;tag="+to+"\r\n"), 1)
	}
	return m
}

// dirSDP is sdp with session version v and direction dir.
func dirSDP(ip string, port, v int, dir string) string {
	return strings.Replace(sdp(ip, port), "o=- 1 1", fmt.Sprintf("o=- 1 %d", v), 1) + "a=" + dir + "\r\n"
}

// tx is an INVITE transaction of call c1 through Kamailio and relay-1.
// The UA tagged from (a for ua-a, b for ua-b) sends the INVITE with CSeq n
// and an offer of SDP version v for direction dir, the other UA answers in
// a 200 with version w, and the sender ACKs it, each over both hops. The
// INVITE carries To tag to, which is empty for the caller's first one.
func tx(from, to string, n, v, w int, dir string) []sipStep {
	ua := map[string]netip.AddrPort{"a": sipA, "b": sipB}
	r := map[string]string{"a": "b", "b": "a"}[from]
	s, u := ua[from], ua[r]
	inv, ack := "INVITE sip:x@"+u.Addr().String()+" SIP/2.0", "ACK sip:x@"+u.Addr().String()+" SIP/2.0"
	cseq, ackSeq := fmt.Sprint(n, " INVITE"), fmt.Sprint(n, " ACK")
	return []sipStep{
		{s, sipKam, dialogMsg(inv, cseq, from, to, dirSDP(s.Addr().String(), 4000, v, dir))},
		{sipKam, s, dialogMsg("SIP/2.0 100 Trying", cseq, from, to, "")},
		{sipKam, u, dialogMsg(inv, cseq, from, to, dirSDP("10.77.10.11", 20000, v, dir))},
		{u, sipKam, dialogMsg("SIP/2.0 200 OK", cseq, from, r, dirSDP(u.Addr().String(), 4000, w, dir))},
		{sipKam, s, dialogMsg("SIP/2.0 200 OK", cseq, from, r, dirSDP("10.77.10.11", 20002, w, dir))},
		{s, sipKam, dialogMsg(ack, ackSeq, from, r, "")},
		{sipKam, u, dialogMsg(ack, ackSeq, from, r, "")},
	}
}

// Indexes into the steps of tx.
const (
	txInvite = iota
	txTrying
	txInviteOn
	txAnswer
	txAnswerOn
	txAck
	txAckOn
	txSteps
)

// holdCall is call c1 that ua-a puts on hold and resumes, with the CSeq
// numbers of a lab call of pjsua through Kamailio and RTPengine and the
// last digits of its SDP versions.
func holdCall() []sipStep {
	return slices.Concat(tx("a", "", 2866, 11, 12, "sendrecv"), tx("a", "b", 2867, 12, 13, "inactive"),
		tx("a", "b", 2868, 13, 14, "sendrecv"))
}

// calleeHold is call c1 that ua-b puts on hold and resumes, with the CSeq
// numbers of another lab call: each UA numbers its own requests.
func calleeHold() []sipStep {
	return slices.Concat(tx("a", "", 25888, 419, 420, "sendrecv"), tx("b", "a", 3941, 421, 420, "inactive"),
		tx("b", "a", 3942, 422, 421, "sendrecv"))
}

var (
	holdOffers   = []Offer{{Dir: "sendrecv"}, {Dir: "inactive"}, {Dir: "sendrecv"}}
	calleeOffers = []Offer{{Dir: "sendrecv"}, {FromCallee: true, Dir: "inactive"}, {FromCallee: true, Dir: "sendrecv"}}
)

func checkDialog(steps []sipStep, offers []Offer) map[string]error {
	return failed(CheckDialog(sipFlow(steps), sipA, sipKam, sipB, offers))
}

func TestCheckDialogHoldResume(t *testing.T) {
	if f := checkDialog(holdCall(), holdOffers); len(f) > 0 {
		t.Errorf("failed %v", f)
	}
	// Retransmissions on every hop.
	s := holdCall()
	for i := range s {
		if f := checkDialog(slices.Insert(holdCall(), i+1, s[i]), holdOffers); len(f) > 0 {
			t.Errorf("step %d twice: failed %v", i, f)
		}
	}
	// An INFO between them starts no INVITE transaction.
	info := sipStep{sipA, sipKam, dialogMsg("INFO sip:x@10.77.10.22 SIP/2.0", "2867 INFO", "a", "b", "")}
	s = slices.Concat(tx("a", "", 2866, 11, 12, "sendrecv"), []sipStep{info}, tx("a", "b", 2868, 12, 13, "inactive"),
		tx("a", "b", 2869, 13, 14, "sendrecv"))
	if f := checkDialog(s, holdOffers); len(f) > 0 {
		t.Errorf("with an INFO: failed %v", f)
	}
	// The callee was to send them.
	f := checkDialog(holdCall(), calleeOffers)
	wantOnly(t, f, "sip invite 2", "sip invite 3")
	if err := f["sip invite 2"]; err == nil || !strings.Contains(err.Error(), "comes from 10.77.10.21:5060") {
		t.Errorf("sip invite 2: %v, want the sender", err)
	}
}

// refused is a re-INVITE of ua-a with CSeq n and SDP version v that
// Kamailio refuses with a 488, as g0.cfg does.
func refused(n, v int, dir string) []sipStep {
	cseq := fmt.Sprint(n, " INVITE")
	return []sipStep{
		{sipA, sipKam, dialogMsg("INVITE sip:x@10.77.10.22 SIP/2.0", cseq, "a", "b", dirSDP("10.77.10.21", 4000, v, dir))},
		{sipKam, sipA, dialogMsg("SIP/2.0 488 Not Acceptable Here", cseq, "a", "b", "")},
		{sipA, sipKam, dialogMsg("ACK sip:x@10.77.10.22 SIP/2.0", fmt.Sprint(n, " ACK"), "a", "b", "")},
	}
}

func TestCheckDialogRefused(t *testing.T) {
	// A lab call through g0.cfg: pjsua resumes with the SDP it had before
	// the refused hold, which takes the version back.
	call := slices.Concat(tx("a", "", 17765, 643, 644, "sendrecv"), refused(17766, 644, "inactive"),
		refused(17767, 643, "sendrecv"))
	f := checkDialog(call, holdOffers)
	wantOnly(t, f, "sip invite 2", "sip invite 3")
	if got := fmt.Sprint(f["sip invite 2"], "; ", f["sip invite 3"]); got != "CSeq 17766 INVITE refused with 488; "+
		"SDP from 10.77.10.21:5060 to 10.77.10.5:5060 for CSeq 17767 has version 643 after 644\n"+
		"CSeq 17767 INVITE refused with 488" {
		t.Errorf("got %s, want the refusals and the version", got)
	}
	// After the refusal, an offer takes the next version or repeats the
	// refused SDP whole.
	resume := func(v int) error {
		return checkDialog(slices.Concat(call[:txSteps+3], refused(17767, v, "sendrecv")), holdOffers)["sip invite 3"]
	}
	if err := resume(645); err == nil || err.Error() != "CSeq 17767 INVITE refused with 488" {
		t.Errorf("resume with version 645: %v, want only the refusal", err)
	}
	if err := resume(644); err == nil || !strings.Contains(err.Error(), "repeats version 644 with another body") {
		t.Errorf("resume with version 644: %v, want the version", err)
	}
	// The caller ACKs the 488.
	f = checkDialog(slices.Delete(call, txSteps+2, txSteps+3), holdOffers)
	if err := f["sip invite 2"]; err == nil || !strings.Contains(err.Error(), "no ACK from 10.77.10.21:5060") {
		t.Errorf("sip invite 2: %v, want the missing ACK", err)
	}
	// ua-b refuses the hold that Kamailio forwards, and ua-a resumes with
	// the version after the refused one.
	hold := tx("a", "b", 2867, 12, 13, "inactive")
	for _, i := range []int{txAnswer, txAnswerOn} {
		hold[i].msg = dialogMsg("SIP/2.0 488 Not Acceptable Here", "2867 INVITE", "a", "b", "")
	}
	f = checkDialog(slices.Concat(holdCall()[:txSteps], hold, tx("a", "b", 2868, 13, 13, "sendrecv")), holdOffers)
	wantOnly(t, f, "sip invite 2")
	if err := f["sip invite 2"]; err == nil || err.Error() != "CSeq 2867 INVITE refused with 488" {
		t.Errorf("sip invite 2: %v, want only the refusal", err)
	}
}

func TestCheckDialogHops(t *testing.T) {
	for i, want := range map[int]string{txInviteOn: "no INVITE from 10.77.10.5:5060 to 10.77.10.22:5060",
		txAnswer: "no final response from 10.77.10.22:5060", txAnswerOn: "no final response from 10.77.10.5:5060"} {
		// Taken from the resume: without one of the hold's, the resume's SDP
		// would also skip a version on that hop.
		s := slices.Delete(holdCall(), 2*txSteps+i, 2*txSteps+i+1)
		wantFailed(t, checkDialog(s, holdOffers), "sip invite 3", want)
		// Or on another hop.
		s = holdCall()
		s[2*txSteps+i].dst = netip.AddrPortFrom(s[2*txSteps+i].dst.Addr(), 5070)
		wantFailed(t, checkDialog(s, holdOffers), "sip invite 3", want)
	}
	// The resume goes to another port of Kamailio.
	s := holdCall()
	s[2*txSteps].dst = netip.AddrPortFrom(s[2*txSteps].dst.Addr(), 5070)
	f := checkDialog(s, holdOffers)
	wantOnly(t, f, "sip invite 3", "sip no other invite transaction")
	if err := f["sip invite 3"]; err == nil || !strings.Contains(err.Error(), "only 2 INVITE transactions") {
		t.Errorf("sip invite 3: %v, want the missing transaction", err)
	}
	// The resume is missing.
	wantFailed(t, checkDialog(holdCall()[:2*txSteps], holdOffers), "sip invite 3", "only 2 INVITE transactions")
	// No INVITE from the caller to Kamailio.
	wantOnly(t, checkDialog(nil, holdOffers), "sip invite 1", "sip invite 2", "sip invite 3", "sip no other invite transaction")
}

func TestCheckDialogNoAck(t *testing.T) {
	for _, i := range []int{txAck, txAckOn} {
		s := holdCall()
		hop := fmt.Sprintf("no ACK from %s to %s", s[txSteps+i].src, s[txSteps+i].dst)
		wantFailed(t, checkDialog(slices.Delete(s, txSteps+i, txSteps+i+1), holdOffers), "sip invite 2", hop)
		// An ACK with the CSeq method INVITE does not count.
		s = holdCall()
		s[txSteps+i].msg = bytes.Replace(s[txSteps+i].msg, []byte("2867 ACK"), []byte("2867 INVITE"), 1)
		wantFailed(t, checkDialog(s, holdOffers), "sip invite 2", hop)
	}
}

func TestCheckDialogTags(t *testing.T) {
	for _, i := range []int{txInvite, txInviteOn, txAnswer, txAnswerOn, txAck, txAckOn} {
		s := holdCall()
		s[txSteps+i].msg = bytes.Replace(s[txSteps+i].msg, []byte("tag=b"), []byte("tag=c"), 1)
		wantFailed(t, checkDialog(s, holdOffers), "sip invite 2", `"c"`, `want "a" and "b"`)
	}
	// The callee's requests swap them.
	s := calleeHold()
	s[txSteps+txAck].msg = dialogMsg("ACK sip:x@10.77.10.21 SIP/2.0", "3941 ACK", "c", "a", "")
	wantFailed(t, checkDialog(s, calleeOffers), "sip invite 2", `want "b" and "a"`)
	// The callee's tag is the one in its 200.
	s = holdCall()
	for i := range s {
		s[i].msg = bytes.ReplaceAll(s[i].msg, []byte("tag=b"), []byte("tag=x"))
	}
	if f := checkDialog(s, holdOffers); len(f) > 0 {
		t.Errorf("callee tag x: failed %v", f)
	}
	// The caller's first INVITE has no To tag.
	s = holdCall()
	s[txInvite].msg = dialogMsg("INVITE sip:x@10.77.10.22 SIP/2.0", "2866 INVITE", "a", "b", dirSDP("10.77.10.21", 4000, 11, "sendrecv"))
	wantFailed(t, checkDialog(s, holdOffers), "sip invite 1", `want "a" and ""`)
	// A dialog without one of its tags is no dialog.
	for tag, want := range map[string]string{";tag=a": `From tag "" and To tag "b"`, ";tag=b": `From tag "a" and To tag ""`} {
		s = holdCall()
		for i := range s {
			s[i].msg = bytes.ReplaceAll(s[i].msg, []byte(tag), nil)
		}
		wantFailed(t, checkDialog(s, holdOffers), "sip invite 1", want)
	}
}

func TestCheckDialogAnswer(t *testing.T) {
	// The hold's 200s carry the resume's answer, and the other way round.
	s := holdCall()
	for _, i := range []int{txAnswer, txAnswerOn} {
		hold, resume := s[txSteps+i].msg, s[2*txSteps+i].msg
		s[txSteps+i].msg = bytes.Replace(resume, []byte("2868 INVITE"), []byte("2867 INVITE"), 1)
		s[2*txSteps+i].msg = bytes.Replace(hold, []byte("2867 INVITE"), []byte("2868 INVITE"), 1)
	}
	f := checkDialog(s, holdOffers)
	wantOnly(t, f, "sip invite 2", "sip invite 3")
	for _, want := range []string{"has a=sendrecv, want a=inactive", "has version 14 after 12"} {
		if err := f["sip invite 2"]; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("sip invite 2: %v, want %q", err, want)
		}
	}
	// The SDP on each hop counts.
	for _, i := range []int{txInvite, txInviteOn, txAnswer, txAnswerOn} {
		s := holdCall()
		s[txSteps+i].msg = bytes.Replace(s[txSteps+i].msg, []byte("a=inactive"), []byte("a=sendrecv"), 1)
		want := fmt.Sprintf("SDP from %s to %s for CSeq 2867 has a=sendrecv", s[txSteps+i].src, s[txSteps+i].dst)
		wantFailed(t, checkDialog(s, holdOffers), "sip invite 2", want)
	}
	// A hold that offers a=sendonly, as pjsua's legacy one does, gets
	// a=recvonly, and the other way round.
	for offer, answer := range map[string]string{"sendonly": "recvonly", "recvonly": "sendonly"} {
		s := slices.Concat(holdCall()[:txSteps], tx("a", "b", 2867, 12, 13, offer), holdCall()[2*txSteps:])
		for _, i := range []int{txAnswer, txAnswerOn} {
			s[txSteps+i].msg = bytes.Replace(s[txSteps+i].msg, []byte("a="+offer), []byte("a="+answer), 1)
		}
		if f := checkDialog(s, []Offer{{Dir: "sendrecv"}, {Dir: offer}, {Dir: "sendrecv"}}); len(f) > 0 {
			t.Errorf("hold with a=%s: failed %v", offer, f)
		}
	}
	// A 200 with the CSeq of another transaction or method answers nothing.
	for _, cseq := range []string{"2867 INVITE", "2868 UPDATE"} {
		s := holdCall()
		s[2*txSteps+txAnswerOn].msg = dialogMsg("SIP/2.0 200 OK", cseq, "a", "b", dirSDP("10.77.10.11", 20002, 14, "sendrecv"))
		wantFailed(t, checkDialog(s, holdOffers), "sip invite 3", "no final response from 10.77.10.5:5060 to 10.77.10.21:5060")
	}
}

func TestCheckDialogVersion(t *testing.T) {
	for _, tc := range []struct {
		i    int
		tx   []sipStep
		want string
	}{
		{1, tx("a", "b", 2867, 14, 13, "inactive"), "has version 14 after 11"},
		{1, tx("a", "b", 2867, 11, 13, "inactive"), "repeats version 11 with another body"},
		// The resume repeats the first offer and answer whole.
		{2, tx("a", "b", 2868, 11, 12, "sendrecv"), "has version 11 after 12"},
		{2, tx("a", "b", 2868, 13, 12, "sendrecv"), "has version 12 after 13"},
	} {
		s := holdCall()
		name := fmt.Sprint("sip invite ", tc.i+1)
		f := checkDialog(slices.Concat(s[:tc.i*txSteps], tc.tx, s[(tc.i+1)*txSteps:]), holdOffers)
		if err := f[name]; err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// A second hold repeats the first whole.
	s := slices.Concat(holdCall()[:2*txSteps], tx("a", "b", 2868, 12, 13, "inactive"))
	if f := checkDialog(s, []Offer{{Dir: "sendrecv"}, {Dir: "inactive"}, {Dir: "inactive"}}); len(f) > 0 {
		t.Errorf("hold twice: failed %v", f)
	}
}

func TestCheckDialogCSeq(t *testing.T) {
	if f := checkDialog(calleeHold(), calleeOffers); len(f) > 0 {
		t.Errorf("hold by the callee: failed %v", f)
	}
	// The resume takes a number below the hold's.
	call := slices.Concat(tx("a", "", 2866, 11, 12, "sendrecv"), tx("a", "b", 2868, 12, 13, "inactive"),
		tx("a", "b", 2867, 13, 14, "sendrecv"))
	f := checkDialog(call, holdOffers)
	wantOnly(t, f, "sip invite 2", "sip invite 3")
	if err := f["sip invite 3"]; err == nil || !strings.Contains(err.Error(), "CSeq 2867 INVITE follows CSeq 2868") {
		t.Errorf("sip invite 3: %v, want the CSeq order", err)
	}
	// The callee skips a number.
	call = slices.Concat(calleeHold()[:2*txSteps], tx("b", "a", 3943, 422, 421, "sendrecv"))
	wantFailed(t, checkDialog(call, calleeOffers), "sip invite 3", "CSeq 3943 INVITE follows CSeq 3941")
}

func TestCheckDialogOtherInvite(t *testing.T) {
	more := slices.Concat(holdCall(), tx("a", "b", 2869, 14, 15, "sendrecv"))
	wantFailed(t, checkDialog(more, holdOffers), "sip no other invite transaction", "CSeq 2869")
	// The same re-INVITE of another call is not one.
	other := tx("a", "b", 2869, 14, 15, "sendrecv")
	for i := range other {
		other[i].msg = bytes.Replace(other[i].msg, []byte("Call-ID: c1\r\n"), []byte("Call-ID: c2\r\n"), 1)
	}
	if f := checkDialog(slices.Concat(holdCall(), other), holdOffers); len(f) > 0 {
		t.Errorf("with another call's re-INVITE: failed %v", f)
	}
	// Kamailio sends the caller an INVITE that ua-b never sent it.
	s := slices.Insert(holdCall(), txSteps, tx("b", "a", 9, 1, 2, "sendrecv")[txInviteOn])
	wantFailed(t, checkDialog(s, holdOffers), "sip no other invite transaction", "CSeq 9",
		"from 10.77.10.5:5060 to 10.77.10.21:5060")
	// A datagram that does not parse may be one.
	s = slices.Insert(holdCall(), txSteps, sipStep{sipKam, sipA, []byte("INVITE x\r\n\r\n")})
	wantFailed(t, checkDialog(s, holdOffers), "sip no other invite transaction", "did not parse: 1")
}
