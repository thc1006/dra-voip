//go:build g0a && linux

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

package kamailiocfg_test

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// noFinal fails if caller got a 2xx.
func noFinal(t *testing.T, caller *ua) {
	t.Helper()
	for len(caller.got) > 0 {
		if r := <-caller.got; bytes.HasPrefix(r, []byte("SIP/2.0 2")) {
			t.Errorf("the caller got\n%s", r)
		}
	}
}

// An RPC that ends a ringing call, as end-calls does when the callee
// ignores the CANCEL of tm.cancel, records the call's delete in
// dialog:failed. The callee then sends nothing, or a 200 that is dropped
// and gets no answer, and the caller keeps its 480.
func TestG2DialogFailedDelete(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee := newRawUA(t)
	calls := []string{"failed-silent", "failed-200"}
	for _, call := range calls {
		caller := newUA(t, "", "")
		inv := ringing(t, k, call, caller, callee)
		k.kamcmd("tm.cancel", "s:"+call, "s:1")
		callee.next(t, "CANCEL ")
		k.endDialog(call)
		caller.next(t, "SIP/2.0 480")
		if call == "failed-200" {
			callee.reply(inv, "200 OK", answerSDP)
			k.dropped(call)
			k.calleeEnds(callee.c, inv.b, call)
		}
		noFinal(t, caller)
	}
	for deadline := time.Now().Add(3 * time.Second); m.session(calls[0]) || m.session(calls[1]); time.Sleep(100 * time.Millisecond) { //nolint:forbidigo // poll interval
		if time.Now().After(deadline) {
			break
		}
	}
	d := k.deletes()
	if len(d) != 2 {
		t.Errorf("deletes recorded: %v, want one of each call", d)
	}
	for _, call := range calls {
		wantDelete(t, d, call, 1)
		if m.session(call) {
			t.Errorf("the relay still has a session of %s 3 s after the 480", call)
		}
	}
	for len(m.got) > 0 {
		if r := <-m.got; ngField(r, "command") == "answer" {
			t.Errorf("the 2xx after the 480 got an answer:\n%s", r)
		}
	}
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("failed-200")))]; v != "0" {
		t.Errorf("ans has tc %q for a 2xx that was dropped, want 0", v)
	}
}

// An RPC that ends a ringing call records its delete in dialog:failed,
// before the 480 goes out; a 2xx that comes then is dropped, for the
// delete or, if the 480 went out first, for no transaction. The caller
// holds no session, and the callee's BYE settles the call. A test variant
// holds dialog:failed 3 s.
func TestG2CallDeletedSettles(t *testing.T) {
	route := []byte("event_route[dialog:failed] {\n\troute(DLG_DELETE);\n")
	cfg := bytes.Replace(g2WithUsleep(), route, append(route, "\txlog(\"L_NOTICE\", \"G2-HELD\\n\");\n\tusleep(\"3000000\");\n"...), 1)
	m := newNGModel(t)
	k := startCfg(t, cfg, uaList, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	inv := ringing(t, k, "deleted-settles", caller, callee)
	entry, id := k.dialog("deleted-settles")
	ended := make(chan error, 1)
	go func() {
		c, err := binrpc.Dial(t.Context(), filepath.Join(k.ctl, "kamailio_ctl"))
		if err == nil {
			e, _ := strconv.Atoi(entry)
			i, _ := strconv.Atoi(id)
			_, err = c.Call(t.Context(), "dlg.end_dlg", e, i)
			_ = c.Close()
		}
		ended <- err
	}()
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-HELD", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	callee.reply(inv, "200 OK", answerSDP)
	k.dropped("deleted-settles")
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	caller.next(t, "SIP/2.0 480")
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("deleted-settles")))]; v != "0" {
		t.Errorf("ans tc %q after the dropped 2xx, want 0", v)
	}
	k.calleeEnds(callee.c, inv.b, "deleted-settles")
	noFinal(t, caller)
}

// An RPC that ends a call while the answer of its 2xx is out has the delete
// sent again once the answer is back, as the answer cancels a pending end
// of the session, and the 2xx dropped.
func TestG2AnswerDuringEnd(t *testing.T) {
	m := newNGModel(t)
	m.deleteDelay = 3 * time.Second
	release := m.hold("7:command6:answer", 0)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	inv := ringing(t, k, "answer-end", caller, callee)
	callee.reply(inv, "200 OK", answerSDP)
	m.next(t, "answer", "")
	k.endDialog("answer-end")
	release()
	caller.next(t, "SIP/2.0 480")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-ended-during-answer tt=callee ci=answer-end", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("answer-end")))]; v != "0" {
		t.Errorf("ans has tc %q for a 2xx that was dropped, want 0", v)
	}
	m.noSession(t, "answer-end", 6*time.Second)
	noFinal(t, caller)
	k.calleeEnds(callee.c, inv.b, "answer-end")
}

// A copy of the callee's 2xx after a BYE is answered again, which cancels
// the pending end of the session, so the delete is sent again after it.
func TestG2AnswerAfterBye(t *testing.T) {
	m := newNGModel(t)
	m.deleteDelay = 3 * time.Second
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "answer-bye", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: "answer-bye", u: &ua{addr: callee.addr, tag: "callee"}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	c.cseq++
	c.post(c.in("BYE", "127.0.0.1:9", ""))
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	m.next(t, "delete", "")
	callee.reply(inv, "200 OK", answerSDP)
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DELETE-RESENT key="+fmt.Sprintf("%x", md5.Sum([]byte("answer-bye"))), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	m.noSession(t, "answer-bye", 6*time.Second)
}

// A 2xx that passed the delete check before an RPC ended its ringing call
// is still relayed by tm and brings the dialog back; with the delete
// pending, Kamailio ends it 4 s after the ACK. A test variant holds the
// 2xx after the check until the caller got the RPC's 480, 20 s at most.
func TestG2RevivalShortTimeout(t *testing.T) {
	cfg := bytes.Replace(g2WithUsleep(), []byte("\tset_body(\"$var(new)\", \"application/sdp\");\n\tif ($sht(ans=>$var(ak)) == $null) {\n\t\troute(RECORD_ANSWER);"),
		[]byte("\tif (is_present_hf(\"X-Stall\")) {\n\t\txlog(\"L_NOTICE\", \"G2-STALLED ci=$ci\\n\");\n\t\t$var(i) = 0;\n\t\twhile ($shv(release) == 0 && $var(i) < 100) {\n\t\t\tusleep(\"200000\");\n\t\t\t$var(i) = $var(i) + 1;\n\t\t}\n\t}\n"+
			"\tset_body(\"$var(new)\", \"application/sdp\");\n\tif ($sht(ans=>$var(ak)) == $null) {\n\t\troute(RECORD_ANSWER);"), 1)
	m := newNGModel(t)
	k := startCfg(t, cfg, uaList, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	inv := ringing(t, k, "revival", caller, callee)
	callee.reply(inv, "200 OK\r\nX-Stall: 1", answerSDP)
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-STALLED ci=revival", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	k.endDialog("revival")
	caller.next(t, "SIP/2.0 480")
	k.kamcmd("pv.shvSet", "release", "int", "1")
	resp := caller.next(t, "SIP/2.0 200")
	(&call{k: k, id: "revival", u: &ua{addr: callee.addr, tag: "callee"}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}).ack()
	start := time.Now()
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-SHORT-TIMEOUT ci=revival", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	callee.next(t, "ACK ")
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	caller.next(t, "BYE")
	if d := time.Since(start); d > 7*time.Second {
		t.Errorf("Kamailio's BYEs came %v after the ACK, want about 4 s", d)
	}
	k.settled("revival")
	m.noSession(t, "revival", 3*time.Second)
}

// A re-INVITE whose offer comes back after an RPC ended the call gets 500
// and does not go on, and the delete is sent again after the offer, which
// cancels the session's pending end.
func TestG2ReinviteDuringEnd(t *testing.T) {
	m := newNGModel(t)
	m.deleteDelay = 3 * time.Second
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("reinvite-end", offer, u)
	u.next(t, "ACK")
	entry, id := k.dialog("reinvite-end")
	release := m.hold("-ro", 0)
	k.sent = func() {
		m.next(t, "offer", "-ro")
		k.kamcmd("dlg.end_dlg", entry, id)
		m.next(t, "delete", "reinvite-end")
		release()
	}
	if _, resp := c.send("INVITE", offer); resp.Status != 500 {
		t.Errorf("re-INVITE during the end: final response %d, want 500", resp.Status)
	}
	k.sent = nil
	m.noSession(t, "reinvite-end", 6*time.Second)
	for len(u.got) > 0 {
		if r := <-u.got; bytes.HasPrefix(r, []byte("INVITE ")) {
			t.Errorf("the callee got the re-INVITE:\n%s", r)
		}
	}
}

// A re-INVITE whose offer gets no reply while an RPC ends the call has the
// delete sent again: the relay may apply the offer after the delete.
func TestG2ReinviteNoReplyDuringEnd(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1)+"modparam(\"rtpengine\", \"rtpengine_disable_tout\", 1)\n")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("noreply-end", offer, u)
	u.next(t, "ACK")
	entry, id := k.dialog("noreply-end")
	releaseOffer := m.hold("-ro", 0)
	var releaseDelete func()
	k.sent = func() {
		m.next(t, "offer", "-ro")
		k.kamcmd("dlg.end_dlg", entry, id)
		m.next(t, "delete", "noreply-end")
		m.noSession(t, "noreply-end", 5*time.Second)
		// From now on only a later delete waits, until the offer is applied.
		releaseDelete = m.hold("7:command6:delete", 0)
	}
	if _, resp := c.send("INVITE", offer); resp.Status != 500 {
		t.Errorf("re-INVITE whose offer got no reply: final response %d, want 500", resp.Status)
	}
	k.sent = nil
	// The resent delete covers the offer: it is not counted as unknown.
	if _, err := k.call("htable.get", "resu", "s:1"); err == nil {
		t.Errorf("unknown outcomes of set 1: %s, want none", k.value("resu", 1))
	}
	if log := k.settledLog("ci=noreply-end"); strings.Contains(log, "G2-RESTORE-UNKNOWN") {
		t.Errorf("the offer was counted as unknown:\n%s", log)
	}
	releaseOffer()
	if !eventually(func() bool { return m.session("noreply-end") }) {
		t.Fatal("the relay never applied the held offer")
	}
	releaseDelete()
	m.noSession(t, "noreply-end", 10*time.Second)
}

// A restore whose offer comes back after an RPC ended the call has the
// delete sent again after it.
func TestG2RestoreDuringEnd(t *testing.T) {
	m := newNGModel(t)
	m.deleteDelay = 3 * time.Second
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("restore-end", offer, u)
	u.next(t, "ACK")
	u.re.Store(488)
	release := m.hold("-xo", 0)
	k.sent = func() {
		m.next(t, "offer", "-xo")
		k.endDialog("restore-end")
		release()
	}
	if _, resp := c.send("INVITE", hold); resp.Status != 488 {
		t.Errorf("rejected re-INVITE: final response %d, want 488", resp.Status)
	}
	k.sent = nil
	m.noSession(t, "restore-end", 6*time.Second)
}

// endCalls does what the executor's end-calls does to an early call: the
// marker of set 1's tuple, then tm.cancel of the call's INVITE.
func (k *g2) endCalls(call string) {
	k.t.Helper()
	k.kamcmd("htable.seti", "endc", "s:1:claim-1:ep-1", "1")
	k.kamcmd("tm.cancel", "s:"+call, "s:1")
}

// A call whose offer is out when its tuple's calls are ended has no branch
// for tm.cancel, so the INVITE route stops it once the offer is back: the
// caller gets 480, the callee nothing, and the record is settled as one
// whose INVITE never went out, after the call's delete is recorded.
func TestG2EndCallsOffer(t *testing.T) {
	m := newNGModel(t)
	release := m.hold("7:command5:offer", 0)
	k := startCfg(t, holdRecord(g2WithUsleep()), uaList, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "end-offer", "callee@"+callee.addr, offer))
	m.next(t, "offer", "9:end-offer")
	k.endCalls("end-offer")
	release()
	k.seeRecord("end-offer")
	k.settled("end-offer")
	wantDelete(t, k.deletes(), "end-offer", 1)
	caller.next(t, "SIP/2.0 480")
	if open, _, _ := k.tuple(); open != "0" {
		t.Errorf("evo after the call: %s, want 0", open)
	}
	m.noSession(t, "end-offer", 3*time.Second)
	if len(callee.got) > 0 {
		t.Errorf("the callee got\n%s", (<-callee.got).b)
	}
}

// Ending a ringing call cancels the callee; its 487 settles the record and
// reaches the caller as 480.
func TestG2EndCallsRinging(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	inv := ringing(t, k, "end-ringing", caller, callee)
	k.endCalls("end-ringing")
	callee.reply(callee.next(t, "CANCEL "), "200 OK", "")
	callee.reply(inv, "487 Request Terminated", "")
	caller.next(t, "SIP/2.0 480")
	k.settled("end-ringing")
	wantDelete(t, k.deletes(), "end-ringing", 1)
	m.noSession(t, "end-ringing", 3*time.Second)
	for len(caller.got) > 0 {
		if r := <-caller.got; bytes.HasPrefix(r, []byte("SIP/2.0 487")) {
			t.Errorf("the caller got\n%s", r)
		}
	}
}

// A callee whose 2xx crosses the CANCEL is connected as usual, with no 480
// first. Its dialog gets 4 s, after which Kamailio sends both sides a BYE,
// and their replies settle the record.
func TestG2EndCallsCross(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	inv := ringing(t, k, "end-cross", caller, callee)
	k.endCalls("end-cross")
	callee.reply(callee.next(t, "CANCEL "), "200 OK", "")
	callee.reply(inv, "200 OK", answerSDP)
	var resp []byte
	for resp == nil {
		r := recv(t, caller.got, "200 at the caller")
		if bytes.HasPrefix(r, []byte("SIP/2.0 4")) {
			t.Errorf("the caller got\n%s", r)
		}
		if bytes.HasPrefix(r, []byte("SIP/2.0 200")) {
			resp = r
		}
	}
	(&call{k: k, id: "end-cross", u: &ua{addr: callee.addr, tag: "callee"}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}).ack()
	start := time.Now()
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-SHORT-TIMEOUT ci=end-cross", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	callee.next(t, "ACK ")
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	caller.next(t, "BYE")
	if d := time.Since(start); d > 7*time.Second {
		t.Errorf("Kamailio's BYEs came %v after the ACK, want about 4 s", d)
	}
	k.settled("end-cross")
	m.noSession(t, "end-cross", 3*time.Second)
}

// A callee that ignores the CANCEL is ended by RPC, as the executor does
// 8 s on: the caller gets 480, the delete is recorded, and the callee's
// 2xx after it is dropped. A regression check: this held before the
// marker.
func TestG2EndCallsIgnored(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	inv := ringing(t, k, "end-ignored", caller, callee)
	k.endCalls("end-ignored")
	callee.next(t, "CANCEL ")
	k.endDialog("end-ignored")
	caller.next(t, "SIP/2.0 480")
	callee.reply(inv, "200 OK", answerSDP)
	k.dropped("end-ignored")
	wantDelete(t, k.deletes(), "end-ignored", 1)
	m.noSession(t, "end-ignored", 3*time.Second)
	noFinal(t, caller)
}
