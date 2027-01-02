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
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// rollbackCfg is g2.cfg with WITH_ROLLBACK defined.
var rollbackCfg = append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...)

// With WITH_ROLLBACK, a re-INVITE's offer asks RTPengine for a checkpoint,
// and a rejection gets the gate's rollback query in place of a restore.
// A refused rollback falls back to the restore; one with no reply gets
// nothing more and counts as unknown.
func TestG2Rollback(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList, b.sock(1)+shortTries)
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("rollback", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	h := fmt.Sprintf("%x", md5.Sum([]byte("rollback")))
	u.re.Store(488)
	for _, tc := range []struct {
		name          string
		fail, drop    *string
		restore, more bool // more: copies of the query
	}{
		{"rolled back", nil, nil, false, false},
		{"refused", new("6:dra-op"), nil, true, false},
		{"no reply", nil, new("6:dra-op"), false, true},
	} {
		b.failOn.Store(tc.fail)
		b.dropOn.Store(tc.drop)
		if _, m := c.send("INVITE", hold); m.Status != 488 {
			t.Errorf("%s: re-INVITE: final response %d, want the callee's 488", tc.name, m.Status)
		}
		if req := recv(t, b.got, "offer of the re-INVITE"); !bytes.Contains(req, []byte("5:flagsl11:track-statee")) {
			t.Errorf("%s: the re-INVITE's offer has no flag track-state:\n%s", tc.name, req)
		}
		id := fmt.Sprintf("%s-%d-c-", h, c.cseq)
		req := recv(t, b.got, "rollback query")
		for _, f := range []string{"7:command5:query", "7:call-id21:dra-rollback:rollback", "8:from-tag10:f-rollback",
			"6:to-tag6:callee", "6:dra-op8:rollback", "14:dra-request-id" + fmt.Sprint(len(id)+2) + ":" + id + "rb",
			"13:dra-claim-uid7:claim-1", "15:dra-relay-epoch4:ep-1"} {
			if !bytes.Contains(req, []byte(f)) {
				t.Errorf("%s: the rollback query has no %s:\n%s", tc.name, f, req)
			}
		}
		if tc.restore {
			for _, step := range []string{"xo", "xa"} {
				if req := recv(t, b.got, "restore's "+step); !bytes.Contains(req, []byte(id+"v1-"+step)) {
					t.Errorf("%s: want the restore's %s, got\n%s", tc.name, step, req)
				}
			}
		}
		for len(b.got) > 0 {
			if req := <-b.got; !tc.more || !bytes.Contains(req, []byte(id+"rb")) {
				t.Errorf("%s: the relay got more:\n%s", tc.name, req)
			}
		}
	}
	for table, want := range map[string]string{"rbk1": "1", "rbk0": "1", "resu": "1"} {
		if n := k.value(table, 1); n != want {
			t.Errorf("%s of set 1: %s, want %s", table, n, want)
		}
	}
	for _, want := range []string{"G4-ROLLBACK-REFUSED set=1 ci=rollback\n", "G2-RESTORE-UNKNOWN rc=-6 set=1 ci=rollback\n"} {
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, want, 10*time.Second); err != nil {
			t.Error(err)
		}
	}
	// A rollback that was sent and got no reply is an error of its own first.
	if log := k.settledLog("ERROR: "); !regexp.MustCompile(`(?s)send_rtpp_command\(\): .* no available proxies\n[^\n]* G2-RESTORE-UNKNOWN `).MatchString(log) {
		t.Errorf("log:\n%s\nwant the error of the query with no reply before the unknown outcome", log)
	}
	if log := k.settledLog("G4-ROLLBACK", "G2-RESTORE", "G2-PENDING"); strings.Count(log, "\n") != 2 {
		t.Errorf("log:\n%s\nwant one refused rollback and one without a reply", log)
	}
}

// With WITH_DTLS too, a re-INVITE's offer asks for no checkpoint, and a
// rejection gets the restore.
func TestG2RollbackNotDTLS(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), dtlsCfg...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", strings.NewReplacer("o=- 1 1", "o=- 2 1", "actpass", "active").Replace(dtls))
	c := k.dial("rollback-dtls", dtls, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.re.Store(488)
	if _, m := c.send("INVITE", strings.Replace(dtls, "sendrecv", "sendonly", 1)); m.Status != 488 {
		t.Errorf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	id := fmt.Sprintf("%x-2-c-", md5.Sum([]byte(c.id)))
	for _, step := range []string{"ro", "v1-xo", "v1-xa"} {
		if req := recv(t, b.got, step); ngField(req, "dra-request-id") != id+step || bytes.Contains(req, []byte("track-state")) {
			t.Errorf("the relay got\n%s\nwant request %s without track-state", req, id+step)
		}
	}
	if log := k.settledLog("G2-RESTORE", "G4-ROLLBACK"); log != "" || len(b.got) != 0 {
		t.Errorf("the relay got %d more requests, and Kamailio logged:\n%s", len(b.got), log)
	}
}

// A rejection that finds the relay disabled, as the executor leaves one that
// ended, sends no rollback: Kamailio logs that it has no relay to ask, and
// the outcome as unknown.
func TestG2RollbackRelayDisabled(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, rollbackCfg, uaList, b.sock(1)+shortTries)
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("rollback-disabled", offer, u)
	u.re.Store(0)
	k.sent = func() {
		select {
		case reject := <-u.later:
			k.kamcmd("rtpengine.enable", "udp:"+b.addr, "0")
			reject(488)
		case <-time.After(5 * time.Second):
			t.Error("the re-INVITE did not reach the callee")
		}
	}
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Errorf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	k.sent = nil
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-RESTORE-UNKNOWN rc=-6 set=1 ci=rollback-disabled\n", 10*time.Second); err != nil {
		t.Error(err)
	}
	for len(b.got) > 0 {
		if req := <-b.got; bytes.Contains(req, []byte("6:dra-op")) {
			t.Errorf("the disabled relay got a rollback:\n%s", req)
		}
	}
	// test/e2e/g2/sip reads these two lines, which follow each other in the
	// errors of one process.
	log := k.settledLog("ERROR: ")
	m := regexp.MustCompile(`(\d+\(\d+\)) ERROR: rtpengine .*: rtpp_function_call\(\): no available proxies\n *(\d+\(\d+\)) ERROR: <script>: G2-RESTORE-UNKNOWN `).FindStringSubmatch(log)
	if m == nil || m[1] != m[2] || strings.Contains(log, "send_rtpp_command(): ") {
		t.Errorf("log:\n%s\nwant no available proxies and then the unknown outcome, with nothing sent", log)
	}
}

// With WITH_ROLLBACK, a re-INVITE whose offer gets an error from the relay
// gets 500 and the rollback. A refused rollback gets no restore, since
// rtpengine_answer refuses an INVITE, and counts as unknown, as does an
// offer with no reply.
func TestG2RollbackOfferError(t *testing.T) {
	b := newNGBackend(t, false)
	// The module pings the relay again at once after it gave no reply.
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList,
		b.sock(1)+shortTries+"modparam(\"rtpengine\", \"rtpengine_disable_tout\", 0)\n")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("rollback-offer-error", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	h := fmt.Sprintf("%x", md5.Sum([]byte("rollback-offer-error")))
	for _, tc := range []struct {
		name string
		fail string // the end of the request IDs that get an error
	}{{"rolled back", "o"}, {"refused", ""}} {
		// The re-INVITE's offer ends in -ro, its rollback in -rb.
		id := fmt.Sprintf("%s-%d-c-r", h, c.cseq+1)
		b.failOn.Store(new(id + tc.fail))
		if _, m := c.send("INVITE", hold); m.Status != 500 {
			t.Errorf("%s: re-INVITE: final response %d, want 500", tc.name, m.Status)
		}
		recv(t, b.got, "offer of the re-INVITE")
		if req := recv(t, b.got, "rollback query"); !bytes.Contains(req, []byte(id+"b")) {
			t.Errorf("%s: want the rollback query, got\n%s", tc.name, req)
		}
		for len(b.got) > 0 {
			t.Errorf("%s: the relay got more:\n%s", tc.name, <-b.got)
		}
	}
	// An offer with no reply gets no rollback, since one could overtake it
	// at the gate. On a call with no earlier rollback: for one that had a
	// rollback, the module would not ping the relay it left out, so a
	// rollback Kamailio tried would never reach the relay and the check
	// would pass anyway.
	b.failOn.Store(nil)
	c = k.dial("rollback-no-reply", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	ro := fmt.Sprintf("%x-%d-c-ro", md5.Sum([]byte("rollback-no-reply")), c.cseq+1)
	b.dropOn.Store(&ro)
	if _, m := c.send("INVITE", hold); m.Status != 500 {
		t.Errorf("no reply: re-INVITE: final response %d, want 500", m.Status)
	}
	for len(b.got) > 0 {
		if req := <-b.got; !bytes.Contains(req, []byte(ro)) {
			t.Errorf("no reply: the relay got more:\n%s", req)
		}
	}
	for table, want := range map[string]string{"rbk1": "1", "rbk0": "1", "resu": "2"} {
		if n := k.value(table, 1); n != want {
			t.Errorf("%s of set 1: %s, want %s", table, n, want)
		}
	}
	// The container's log may not have the line yet.
	if !eventually(func() bool {
		log := k.logLines("G2-RESTORE")
		return strings.Contains(log, "G2-RESTORE-UNKNOWN rc=-7 set=1 ci=rollback-offer-error\n") &&
			strings.Contains(log, "G2-RESTORE-UNKNOWN rc=-8 set=1 ci=rollback-no-reply\n")
	}) {
		t.Errorf("log:\n%s\nwant the unknown outcomes of the refused rollback and the offer with no reply", k.logLines("G4-ROLLBACK", "G2-RESTORE"))
	}
}

// The callee's re-INVITE may have its offer at the relay, which a rollback
// undoes with the caller's: after the rollback that offer goes again, and
// the caller's answer finds it.
func TestG2RollbackGlare(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("rollback-glare", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	caller := newUA(t, "f-rollback-glare", offer)
	caller.re.Store(0)
	u.re.Store(0)
	h := fmt.Sprintf("%x", md5.Sum([]byte("rollback-glare")))
	var ids []string
	var reqs [][]byte
	next := func(want string) {
		t.Helper()
		req := recv(t, b.got, want)
		ids, reqs = append(ids, ngField(req, "dra-request-id")), append(reqs, req)
	}
	sendonly := strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1)
	k.sent = func() {
		var reject func(int)
		select {
		case reject = <-u.later:
		case <-time.After(5 * time.Second):
			t.Fatal("the re-INVITE did not reach the callee")
		}
		next(h + "-2-c-ro")
		k.post(strings.Replace(c.fromCallee(sendonly), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
		next(h + "-1-e-ro")
		reject(491)
	}
	if _, m := c.send("INVITE", hold); m.Status != 491 {
		t.Errorf("re-INVITE: final response %d, want the callee's 491", m.Status)
	}
	k.sent = nil
	next("the rollback query")
	next("the callee's offer again")
	select {
	case accept := <-caller.later:
		accept(200)
	case <-time.After(5 * time.Second):
		t.Fatal("the callee's re-INVITE did not reach the caller")
	}
	next("the answer to the callee's offer")
	want := []string{h + "-2-c-ro", h + "-1-e-ro", h + "-2-c-rb", h + "-2-c-rb-po", h + "-1-f-rollback-glare-a"}
	if !slices.Equal(ids, want) {
		t.Fatalf("the relay got %v, want %v", ids, want)
	}
	if ngField(reqs[3], "from-tag") != "callee" || ngField(reqs[3], "sdp") != ngField(reqs[1], "sdp") {
		t.Errorf("offer sent again\n%s\nwant the callee's\n%s", reqs[3], reqs[1])
	}
}

// After Kamailio restarts, a dialog loaded from the database still gets the
// rollback query for a rejected re-INVITE, with its own claim and epoch even
// when its set has a newer one, and a refused rollback the restore of its
// recorded exchange.
func TestG2RollbackAfterRestart(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("rollback-restart", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	k.restart()
	// The executor opens the sets again after a restart, here with the
	// set's next epoch.
	k.open(map[int]string{1: "1:1:claim-1:ep-2"})
	u.re.Store(488)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Fatalf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	if req := recv(t, b.got, "offer of the re-INVITE"); !bytes.Contains(req, []byte("5:flagsl11:track-statee")) {
		t.Errorf("the re-INVITE's offer has no flag track-state:\n%s", req)
	}
	id := fmt.Sprintf("%x-%d-c-rb", md5.Sum([]byte("rollback-restart")), c.cseq)
	req := recv(t, b.got, "rollback query")
	for _, f := range []string{"7:call-id29:dra-rollback:rollback-restart", "6:dra-op8:rollback", "13:dra-claim-uid7:claim-1",
		"15:dra-relay-epoch4:ep-1", "14:dra-request-id" + fmt.Sprint(len(id)) + ":" + id} {
		if !bytes.Contains(req, []byte(f)) {
			t.Errorf("the rollback query has no %s:\n%s", f, req)
		}
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got more:\n%s", <-b.got)
	}
	if n := k.value("rbk1", 1); n != "1" {
		t.Errorf("rollbacks of set 1: %s, want 1", n)
	}
	b.failOn.Store(new("6:dra-op"))
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Fatalf("second re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	recv(t, b.got, "offer of the second re-INVITE")
	recv(t, b.got, "refused rollback query")
	xid := fmt.Sprintf("%x-%d-c-v1-", md5.Sum([]byte("rollback-restart")), c.cseq)
	for _, step := range []string{"xo", "xa"} {
		if req := recv(t, b.got, "restore's "+step); !bytes.Contains(req, []byte(xid+step)) || !bytes.Contains(req, []byte("15:dra-relay-epoch4:ep-1")) {
			t.Errorf("want the restore's %s of epoch ep-1, got\n%s", step, req)
		}
	}
	if n := k.value("rbk0", 1); n != "1" {
		t.Errorf("refused rollbacks of set 1: %s, want 1", n)
	}
}
