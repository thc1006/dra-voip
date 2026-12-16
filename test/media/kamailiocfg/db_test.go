//go:build g0a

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
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// An answered call is in the database with its set and dra-* fields, and a
// Kamailio that restarts has the call again.
func TestG2DialogRestart(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 200)
	if _, m := k.invite("restart", "callee@"+callee); m.Status != 200 {
		t.Fatalf("INVITE: final response %d, want the callee's 200", m.Status)
	}
	cs := rpcStructs(k.kamcmd("htable.get", "callset", "s:restart"))
	if len(cs) != 1 {
		t.Fatalf("htable.get callset restart: %v", cs)
	}
	dra := cs[0]["value"]
	// State 3: answered, and this test sends no ACK.
	q := "SELECT d.state, v.dialog_value FROM dialog d JOIN dialog_vars v USING (hash_entry, hash_id) " +
		"WHERE d.callid = 'restart' AND v.dialog_key = 'dra'"
	out, err := k.rt.ExecOutput(t.Context(), k.db, "psql", "-U", "kamailio", "-d", "kamailio", "-At", "-c", q)
	if got := strings.TrimSpace(string(out)); err != nil || got != "3|"+dra {
		t.Errorf("the database has %q of the call (%v), want state 3 and dra %s", got, err, dra)
	}
	k.restart()
	list := string(k.kamcmd("dlg.list"))
	for _, want := range []string{"call-id: restart", "state: 3", "dra: " + dra} {
		if !strings.Contains(list, want) {
			t.Errorf("after the restart, dlg.list has no %q:\n%s", want, list)
		}
	}
}

// A call counts in the profile of its set's Claim UID and epoch, also after
// a restart; a set whose offer failed does not count it.
func TestG2EpochProfile(t *testing.T) {
	bad, good := newNGBackend(t, true), newNGBackend(t, false)
	k := startG2(t, bad.sock(1)+good.sock(2))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	callee, _ := newCallee(t, "", 200)
	// The Call-ID picks the first set to try; call until one tried set 1.
	calls := 0
	for ; len(bad.got) == 0 && calls < 20; calls++ {
		if _, m := k.invite(fmt.Sprintf("epoch-%d", calls), "callee@"+callee); m.Status != 200 {
			t.Fatalf("INVITE %d: final response %d, want the callee's 200", calls, m.Status)
		}
	}
	if len(bad.got) == 0 {
		t.Fatal("no Call-ID started at set 1")
	}
	check := func(when string) {
		t.Helper()
		for v, want := range map[string]int{"claim-1:ep-1": 0, "claim-2:ep-2": calls} {
			if got := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", "s:"+v))); got != strconv.Itoa(want) {
				t.Errorf("%s: profile epoch %s has %s calls, want %d", when, v, got, want)
			}
		}
	}
	check("before the restart")
	k.restart()
	check("after the restart")
}

// psql runs q on database db of k's PostgreSQL and returns what it prints.
func (k *g2) psql(db, q string) string {
	k.t.Helper()
	out, err := k.rt.ExecOutput(k.t.Context(), k.db, "psql", "-U", "kamailio", "-d", db, "-At", "-c", q)
	if err != nil {
		k.t.Fatalf("psql %s: %v\n%s", q, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A settled call's dialog row is 5, so a Kamailio that restarts before the
// dialog module removes the row loads the call as ended.
func TestG2SettledRowEnded(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("row-ended", offer, u)
	u.next(t, "ACK")
	c.send("BYE", "")
	k.settled("row-ended")
	if got := k.psql("kamailio", "SELECT state FROM dialog WHERE callid = 'row-ended'"); got != "5" {
		t.Errorf("the call's row has state %q, want 5", got)
	}
	k.restart()
	if list := string(k.kamcmd("dlg.list")); strings.Contains(list, "call-id: row-ended") && !strings.Contains(list, "state: 5") {
		t.Errorf("after the restart, dlg.list has the call not ended:\n%s", list)
	}
}

// With its database refusing connections, a settled call's row stays 4,
// which only counts the call after a restart, and the call is counted out
// and its record removed as usual.
func TestG2SettleDbDown(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("db-down", offer, u)
	u.next(t, "ACK")
	k.psql("postgres", "ALTER DATABASE kamailio ALLOW_CONNECTIONS false")
	k.psql("postgres", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'kamailio'")
	c.send("BYE", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DLG-ROW-NOT-ENDED tuple=1:claim-1:ep-1 ci=db-down", 10*time.Second); err != nil {
		t.Error(err)
	}
	k.settled("db-down")
	if open, _, _ := k.tuple(); open != "0" {
		t.Errorf("evo after the call: %s, want 0", open)
	}
	k.psql("postgres", "ALTER DATABASE kamailio ALLOW_CONNECTIONS true")
	if got := k.psql("kamailio", "SELECT state FROM dialog WHERE callid = 'db-down'"); got != "4" {
		t.Errorf("the call's row has state %q, want 4", got)
	}
}

// A 2xx whose dialog row the database refused does not reach the caller.
func TestG2DialogRowRefused(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.psql("kamailio", "CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'refused'; END$$")
	k.psql("kamailio", "CREATE TRIGGER refuse BEFORE INSERT ON dialog FOR EACH ROW EXECUTE FUNCTION refuse()")
	u := newUA(t, "callee", answerSDP)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "row-refused", "callee@"+u.addr, offer))
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-row-not-written ci=row-refused", 10*time.Second); err != nil {
		t.Fatalf("%v\nKamailio logged:\n%s", err, k.logLines("G2-", "ERROR"))
	}
	for len(caller.got) > 0 {
		if m := <-caller.got; !bytes.HasPrefix(m, []byte("SIP/2.0 100 ")) {
			t.Errorf("the caller got\n%s", m)
		}
	}
}

// The dialog keeps the first To tag answered only: the 2xx of a second
// tag, which comes while the first tag's row is being written and would
// have no row, does not reach the caller, which gets the first tag's 2xx.
// An advisory lock the test holds keeps the first INSERT waiting.
func TestG2SecondTagDropped(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.psql("kamailio", "CREATE FUNCTION held() RETURNS trigger LANGUAGE plpgsql AS "+
		"$$BEGIN PERFORM pg_advisory_lock(42); PERFORM pg_advisory_unlock(42); RETURN NEW; END$$")
	k.psql("kamailio", "CREATE TRIGGER held BEFORE INSERT ON dialog FOR EACH ROW EXECUTE FUNCTION held()")
	go func() {
		_, _ = k.rt.ExecOutput(t.Context(), k.db, "psql", "-U", "kamailio", "-d", "kamailio", "-c",
			"SELECT pg_advisory_lock(42); SELECT pg_sleep(60);")
	}()
	waiting := func(granted string) func() bool {
		return func() bool {
			return k.psql("kamailio", "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted = "+granted) == "1"
		}
	}
	if !eventually(waiting("true")) {
		t.Fatal("the advisory lock is not held")
	}
	callee, caller := newRawUA(t), newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "second-tag", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.replyAs(inv, "tag-a", "200 OK", answerSDP)
	if !eventually(waiting("false")) {
		t.Fatal("the first tag's INSERT does not wait for the lock")
	}
	// tag-b's 2xx reaches the script only once the INSERT has ended.
	callee.replyAs(inv, "tag-b", "200 OK", answerSDP)
	k.psql("kamailio", "SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND granted")
	if !eventually(func() bool {
		return k.logLines("G2-DROP 2xx-second-tag tt=tag-b ci=second-tag", "G2-DROP 2xx-no-transaction ci=second-tag") != ""
	}) {
		t.Fatalf("tag-b's 2xx was not dropped:\n%s", k.logLines("G2-"))
	}
	var tags []string
	answered := func(m []byte) {
		if r, err := sipmsg.Parse(m); err == nil && r.Status >= 200 && r.Status < 300 {
			tags = append(tags, r.ToTag)
		}
	}
	for !slices.Contains(tags, "tag-a") {
		answered(recv(t, caller.got, "the first tag's 2xx at the caller"))
	}
	for len(caller.got) > 0 {
		answered(<-caller.got)
	}
	if !slices.Equal(tags, []string{"tag-a"}) {
		t.Errorf("the caller got 2xx of %q, want tag-a's only", tags)
	}
}
