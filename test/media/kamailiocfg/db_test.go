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
	"cmp"
	"context"
	"crypto/md5"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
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
	cs := rpcStructs(k.kamcmd("htable.get", "callset", fmt.Sprintf("s:%x", md5.Sum([]byte("restart")))))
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

// allowDB lets k's PostgreSQL take connections to the kamailio database,
// or ends them and refuses new ones.
func (k *g2) allowDB(allow bool) {
	k.t.Helper()
	k.psql("postgres", "ALTER DATABASE kamailio ALLOW_CONNECTIONS "+strconv.FormatBool(allow))
	if !allow {
		k.psql("postgres", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'kamailio'")
	}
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
	k.allowDB(false)
	c.send("BYE", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DLG-ROW-NOT-ENDED tuple=1:claim-1:ep-1 ci=db-down", 10*time.Second); err != nil {
		t.Error(err)
	}
	k.settled("db-down")
	if open, _, _ := k.tuple(); open != "0" {
		t.Errorf("evo after the call: %s, want 0", open)
	}
	k.allowDB(true)
	if got := k.psql("kamailio", "SELECT state FROM dialog WHERE callid = 'db-down'"); got != "4" {
		t.Errorf("the call's row has state %q, want 4", got)
	}
}

// The time of a call's evidence is that of its count out, also when the
// UPDATE of its row takes seconds: a table lock the test holds keeps it
// waiting.
func TestG2SettleDbSlow(t *testing.T) {
	const id = "db-slow"
	b := newNGBackend(t, false)
	k := startCfg(t, noDBTimeout(t), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	go func() {
		_, _ = k.rt.ExecOutput(t.Context(), k.db, "psql", "-U", "kamailio", "-d", "kamailio", "-c",
			"BEGIN; LOCK TABLE dialog IN SHARE MODE; SELECT pg_sleep(60);")
	}()
	locks := func(mode, granted string) func() bool {
		return func() bool {
			return k.psql("kamailio", "SELECT count(*) FROM pg_locks WHERE relation = 'dialog'::regclass AND mode = '"+mode+"' AND granted = "+granted) == "1"
		}
	}
	if !eventually(locks("ShareLock", "true")) {
		t.Fatal("the table is not locked")
	}
	callee.reply(inv, "486 Busy Here", "")
	if !eventually(locks("RowExclusiveLock", "false")) {
		t.Fatal("the UPDATE does not wait for the table")
	}
	// now is evt now in ns, or 0 before the first write.
	now := func() int {
		ns, _, _ := strings.Cut(cmp.Or(k.dump("evt")["now"], "0"), ":")
		n, err := strconv.Atoi(ns)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if !eventually(func() bool { return now() > 0 }) {
		t.Fatal("no evt now in 10 s")
	}
	first := now()
	if !eventually(func() bool { return now()-first > int(3*time.Second) }) {
		t.Fatalf("evt now went from %d to %d in 10 s", first, now())
	}
	if open, _, reply := k.tuple(); open != "1" || reply != "0" {
		t.Errorf("evo %s, reply time %s while the UPDATE waits, want 1 and 0", open, reply)
	}
	freed := now()
	k.psql("kamailio", "SELECT pg_terminate_backend(pid) FROM pg_locks WHERE relation = 'dialog'::regclass AND mode = 'ShareLock' AND granted")
	k.settled(id)
	open, _, reply := k.tuple()
	if s, err := strconv.Atoi(reply); open != "0" || err != nil || s*int(time.Second) < freed {
		t.Errorf("evo %s, reply time %s s; want 0 and a time after %d ns, when the table was locked", open, reply, freed)
	}
}

// noDBTimeout returns g2.cfg without its database timeout, for a test that
// keeps a query waiting longer.
func noDBTimeout(t *testing.T) []byte {
	t.Helper()
	cfg := bytes.Replace(kamailio.G2, []byte(`modparam("db_postgres", "timeout", 2)`), []byte(`modparam("db_postgres", "timeout", 0)`), 1)
	if bytes.Equal(cfg, kamailio.G2) {
		t.Fatal("g2.cfg has no database timeout of 2 s")
	}
	return cfg
}

// A 2xx whose dialog row the database refused does not reach the caller,
// and the call settles once the callee ends its leg.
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
	k.calleeEnds(u.c, u.next(t, "INVITE"), "row-refused")
}

// The dialog keeps the first To tag answered only: the 2xx of a second
// tag, which comes while the first tag's row is being written and would
// have no row, does not reach the caller, which gets the first tag's 2xx.
// Without SDP it does not fail the call either. An advisory lock the test
// holds keeps the first INSERT waiting.
func TestG2SecondTagDropped(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ name, sdp string }{{"with SDP", answerSDP}, {"without SDP", ""}} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			// The test holds the INSERT longer than the database timeout.
			k := startCfg(t, noDBTimeout(t), uaList, b.sock(1))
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
			callee.replyAs(inv, "tag-b", "200 OK", v.sdp)
			k.psql("kamailio", "SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND granted")
			if !eventually(func() bool {
				return k.logLines("G2-DROP 2xx-second-tag tt=tag-b ci=second-tag", "G2-DROP 2xx-no-transaction ci=second-tag",
					"G2-DROP reply-no-transaction rs=200") != ""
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
			if d := k.deletes(); len(d) != 0 {
				t.Errorf("deletes recorded: %v, want none\nKamailio logged:\n%s", d, k.logLines("G2-"))
			}
		})
	}
}

// With PostgreSQL refusing connections, the caller of an answered INVITE
// gets 500, and the call's media is deleted.
func TestG2DatabaseRefused(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	k.allowDB(false)
	if raw, m := k.invite("db-refused", "callee@"+u.addr); m.Status != 500 {
		t.Fatalf("INVITE: got\n%s\nwant 500", raw)
	}
	wantDelete(t, k.deletes(), "db-refused", 1)
	k.allowDB(true)
	k.restart()
	if got := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", "s:claim-1:ep-1"))); got != "0" {
		t.Errorf("after the restart, the profile has %s calls, want 0", got)
	}
}

// A call whose database refuses only its ACK stays answered, and its row
// of the 2xx counts it after a restart.
func TestG2DatabaseRefusedAtAck(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dialFrom(newUA(t, "", ""), "db-ack", u)
	k.allowDB(false)
	c.ack()
	u.next(t, "ACK")
	k.allowDB(true)
	k.restart()
	if got := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", "s:claim-1:ep-1"))); got != "1" {
		t.Errorf("after the restart, the profile has %s calls, want 1", got)
	}
}

// The first 2xx of a call has one Contact value, which the call's row needs:
// without it the caller gets 500, the relay no answer, and the call's delete
// is recorded. A comma in angle brackets, or in quotes as Kamailio reads them,
// starts no second value.
func TestG2AnswerContact(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	for id, tc := range map[string]struct{ contact, want string }{
		"none":        {"", "500"},
		"empty":       {" ", "500"},
		"star":        {"*", "500"},
		"open":        {"<sip:a@127.0.0.1:9", "500"},
		"two":         {"<sip:a@127.0.0.1:9>, <sip:b@127.0.0.1:9>", "500"},
		"two-bare":    {"sip:a@127.0.0.1:9,sip:b@127.0.0.1:9", "500"},
		"two-param":   {"<sip:a@127.0.0.1:9>;p >sip:b@127.0.0.1:9", "500"},
		"two-single":  {"<sip:a@127.0.0.1:9>;p='x'>sip:b@127.0.0.1:9", "500"},
		"two-quotes":  {`<sip:a@127.0.0.1:9>;p=a"b,sip:c"d"`, "500"},
		"two-token":   {`<sip:a@127.0.0.1:9>;p=a="b,sip:c@127.0.0.1:9;r"`, "500"},
		"two-escape":  {`<sip:a@127.0.0.1:9>;p="a\",sip:c@127.0.0.1:9;r"`, "500"},
		"two-escapes": {`<sip:a@127.0.0.1:9>;p="a\",sip:b@127.0.0.1:9;q=\"d"`, "500"},
		"two-equals":  {`<sip:a@127.0.0.1:9>;p==",<sip:a@127.0.0.1:9>;"`, "500"},
		"two-inner":   {`<sip:a@127.0.0.1:9>;p=x=",sip:b@127.0.0.1:9;"`, "500"},
		"two-mixed":   {`<sip:a@127.0.0.1:9>;p='=";q=',sip:c@127.0.0.1:9;r"`, "500"},
		"two-name":    {`"a\\" <sip:a@127.0.0.1:9>;p="x sip:b@127.0.0.1:9,sip:c@127.0.0.1:9;q"`, "500"},
		"two-vtab":    {"<sip:a@127.0.0.1:9>;p=\v\"x,sip:c@127.0.0.1:9;r\"", "500"},
		"two-folded":  {"<sip:a@127.0.0.1:9>\r\n , <sip:b@127.0.0.1:9>", "500"},
		"two-nul":     {"<sip:a@127.0.0.1:9>;p=\x00, <sip:b@127.0.0.1:9>", "500"},
		"folded":      {"<sip:a@127.0.0.1:9>\r\n ;methods=\"INVITE,\r\n ACK\"", "200"},
		"comma-bare":  {`sip:a@127.0.0.1:9;methods="INVITE, ACK"`, "200"},
		"param-angle": {"sip:a@127.0.0.1:9;p=<x>", "200"},
		"param-space": {"<sip:a@127.0.0.1:9> ; expires = 60 ;\tq=0.5", "200"},
		"comma-apos":  {"<sip:a@127.0.0.1:9>;p='x, y'", "200"},
		"instance":    {`<sip:a@127.0.0.1:9>;+sip.instance = "<urn:uuid:1>"`, "200"},
		"comma-name":  {`"Doe \"J\", J" <sip:a@127.0.0.1:9>`, "200"},
		"comma-uri":   {"A B <sip:a,b@127.0.0.1:9>;p", "200"},
		"comma-param": {`<sip:a@127.0.0.1:9>;q=1;methods="INVITE, ACK";p`, "200"},
	} {
		t.Run(id, func(t *testing.T) {
			for len(b.got) > 0 {
				<-b.got
			}
			callee, caller := newRawUA(t), newUA(t, "", "")
			callee.noContact = true
			caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
			inv := callee.next(t, "INVITE ")
			recv(t, b.got, "offer")
			status := "200 OK"
			if tc.contact != "" {
				status += "\r\nContact: " + tc.contact
			}
			callee.reply(inv, status, answerSDP)
			caller.next(t, "SIP/2.0 "+tc.want)
			rows := k.psql("kamailio", "SELECT count(*) FROM dialog WHERE callid = '"+id+"'")
			if tc.want == "200" {
				recv(t, b.got, "answer")
				if rows != "1" {
					t.Errorf("%s: %s rows, want 1", id, rows)
				}
				return
			}
			if len(b.got) != 0 || rows != "0" {
				t.Errorf("%s: %d answers at the relay and %s rows, want none", id, len(b.got), rows)
			}
			wantDelete(t, k.deletes(), id, 1)
		})
	}
}

// Two Contact values in an INVITE get it 500 before the relay has an offer.
// In a re-INVITE or its 2xx they leave the call's row as it was.
func TestG2TwoContacts(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	const two = "Contact: <sip:a@127.0.0.1:9>, <sip:b@127.0.0.1:9>"
	contact := regexp.MustCompile("Contact: .+>")
	u, caller := newUA(t, "callee", answerSDP), newUA(t, "", "")
	caller.send(k, contact.ReplaceAllString(inviteRequest(caller.addr, "two-invite", "callee@"+u.addr, offer), two))
	caller.next(t, "SIP/2.0 500")
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}

	c := k.dialFrom(caller, "two-reinvite", u)
	c.ack()
	u.next(t, "ACK")
	row := func() string {
		return k.psql("kamailio", "SELECT state, caller_contact, callee_contact FROM dialog WHERE callid = 'two-reinvite'")
	}
	want := "4|sip:caller@" + caller.addr + "|sip:callee@" + u.addr
	raw := &rawUA{c: u.c, addr: u.addr, tag: u.tag}
	for _, status := range []string{"200 OK", "200 OK\r\n" + two} {
		c.cseq++
		req := c.in("INVITE", caller.addr, offer)
		if status == "200 OK" {
			req = contact.ReplaceAllString(req, two)
		}
		caller.send(k, req)
		raw.reply(rawMsg{u.next(t, "INVITE"), net.UDPAddrFromAddrPort(k.sip)}, status, answerSDP)
		caller.next(t, "SIP/2.0 200")
		c.ack()
		u.next(t, "ACK")
		if !eventually(func() bool { return row() == want }) {
			t.Errorf("the row has %s, want %s", row(), want)
		}
	}
	if d := fmt.Sprint(k.deletes()); strings.Contains(d, "two-reinvite") {
		t.Errorf("the call's delete is recorded: %s", d)
	}
}

// A call whose value is longer than its column in the dialog table gets
// 500, the caller's values before the INVITE goes on, the callee's at its
// 2xx; one at the limit is answered and has its row. A Contact leaves room
// for a NAT alias, and the callee's route set is the Record-Routes the 2xx
// has beyond the INVITE's, here with this proxy's own.
func TestG2ValueTooLong(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	pad := func(n int) string { return strings.Repeat("x", n) }
	bare := func(host string, n int) string { return "sip:" + pad(n-len("sip:@"+host)) + "@" + host }
	after := func(host string, n int) string { return "<sip:a@" + host + ">" + pad(n-len("<sip:a@>"+host)) }
	rows := func(call string) string {
		return k.psql("kamailio", "SELECT count(*) FROM dialog WHERE callid = '"+call+"'")
	}
	u := newUA(t, "callee", answerSDP)
	for _, tc := range []struct {
		name  string
		limit int
		set   func(req, me string, n int) string
	}{
		{"Call-ID", 255, func(req, me string, n int) string {
			id := sipID(req)
			return strings.Replace(req, "Call-ID: "+id+"\r\n", "Call-ID: "+id+pad(n-len(id))+"\r\n", 1)
		}},
		{"From URI", 255, func(req, me string, n int) string {
			return strings.Replace(req, "From: <sip:caller@"+me, "From: <sip:"+pad(n-len("sip:@"+me))+"@"+me, 1)
		}},
		{"To URI", 255, func(req, me string, n int) string {
			return strings.Replace(req, "To: <sip:callee@"+u.addr, "To: <sip:"+pad(n-len("sip:@"+u.addr))+"@"+u.addr, 1)
		}},
		{"From tag", 128, func(req, me string, n int) string {
			return strings.Replace(req, ";tag=f-"+sipID(req), ";tag="+pad(n), 1)
		}},
		{"R-URI", 255, func(req, me string, n int) string {
			return strings.Replace(req, "INVITE sip:callee@"+u.addr, "INVITE sip:"+pad(n-len("sip:@"+u.addr))+"@"+u.addr, 1)
		}},
		{"Contact", 225, func(req, me string, n int) string {
			return strings.Replace(req, "Contact: <sip:caller@"+me, "Contact: <sip:"+pad(n-len("sip:@"+me))+"@"+me, 1)
		}},
		{"Contact of another scheme", 225, func(req, me string, n int) string {
			return strings.Replace(req, "Contact: <sip:caller@"+me, "Contact: <x:"+pad(n-len("x:")), 1)
		}},
		{"Contact with a bracketed parameter", 225, func(req, me string, n int) string {
			return strings.Replace(req, "Contact: <sip:caller@"+me+">", "Contact: "+bare(me, n)+";p=<x>", 1)
		}},
		{"Contact with an open bracket in a parameter", 225, func(req, me string, n int) string {
			return strings.Replace(req, "Contact: <sip:caller@"+me+">", "Contact: "+bare(me, n)+";p=<x", 1)
		}},
		{"Contact with text after its brackets", 225, func(req, me string, n int) string {
			return strings.Replace(req, "Contact: <sip:caller@"+me+">", "Contact: "+after(me, n), 1)
		}},
		{"Record-Route", 512, func(req, me string, n int) string {
			rr := "Record-Route: <sip:" + pad(n-len("<sip:@192.0.2.1;lr>")) + "@192.0.2.1;lr>\r\n"
			return strings.Replace(req, "Max-Forwards: 70\r\n", "Max-Forwards: 70\r\n"+rr, 1)
		}},
	} {
		for _, n := range []int{tc.limit, tc.limit + 1} {
			id := fmt.Sprintf("long-%s-%d", strings.ReplaceAll(tc.name, " ", "-"), n)
			raw, m := k.request("INVITE "+id, func(me string) string {
				return tc.set(inviteRequest(me, id, "callee@"+u.addr, offer), me, n)
			})
			if n > tc.limit && m.Status != 500 {
				t.Errorf("caller's %s of %d: got\n%s\nwant 500", tc.name, n, raw)
			}
			if n == tc.limit && (m.Status != 200 || rows(m.CallID) != "1") {
				t.Errorf("caller's %s of %d: got\n%s\nwant 200 and a row", tc.name, n, raw)
			}
		}
	}
	for _, tc := range []struct {
		name  string
		limit int
		reply func(callee *rawUA, inv rawMsg, n int)
	}{
		{"To tag", 128, func(callee *rawUA, inv rawMsg, n int) { callee.replyAs(inv, pad(n), "200 OK", answerSDP) }},
		{"Contact", 225, func(callee *rawUA, inv rawMsg, n int) {
			callee.contact = "sip:" + pad(n-len("sip:@"+callee.addr)) + "@" + callee.addr
			callee.reply(inv, "200 OK", answerSDP)
		}},
		{"Contact of another scheme", 225, func(callee *rawUA, inv rawMsg, n int) {
			callee.contact = "x:" + pad(n-len("x:"))
			callee.reply(inv, "200 OK", answerSDP)
		}},
		{"Contact with a bracketed parameter", 225, func(callee *rawUA, inv rawMsg, n int) {
			callee.reply(inv, "200 OK\r\nContact: "+bare(callee.addr, n)+";p=<x>", answerSDP)
		}},
		{"Contact with an open bracket in a parameter", 225, func(callee *rawUA, inv rawMsg, n int) {
			callee.reply(inv, "200 OK\r\nContact: "+bare(callee.addr, n)+";p=<x", answerSDP)
		}},
		{"Contact with text after its brackets", 225, func(callee *rawUA, inv rawMsg, n int) {
			callee.reply(inv, "200 OK\r\nContact: "+after(callee.addr, n), answerSDP)
		}},
		{"Record-Route", 512, func(callee *rawUA, inv rawMsg, n int) {
			own := len(recordRoute.FindSubmatch(inv.b)[1])
			rr := "<sip:" + pad(n-own-1-len("<sip:@192.0.2.2;lr>")) + "@192.0.2.2;lr>"
			callee.reply(inv, "200 OK\r\nRecord-Route: "+rr, answerSDP)
		}},
	} {
		for _, n := range []int{tc.limit, tc.limit + 1} {
			id := fmt.Sprintf("long-callee-%s-%d", strings.ReplaceAll(tc.name, " ", "-"), n)
			callee, caller := newRawUA(t), newUA(t, "", "")
			caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
			tc.reply(callee, callee.next(t, "INVITE "), n)
			want := "SIP/2.0 200"
			if n > tc.limit {
				want = "SIP/2.0 500"
			}
			caller.next(t, want)
			if n == tc.limit && rows(id) != "1" {
				t.Errorf("callee's %s of %d: no row", tc.name, n)
			}
			if n > tc.limit {
				wantDelete(t, k.deletes(), id, 1)
			}
		}
	}
}

// A re-INVITE with a longer Contact than an INVITE may have gets 500 before
// it changes the call's row, and the relay no offer. One at the limit is
// answered, and the row has its Contact and CSeq.
func TestG2ReinviteContactTooLong(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	c := k.dial("long-reinvite", offer, u)
	u.next(t, "ACK")
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	me := c.from.LocalAddr().String()
	long := func(before, after string, n int) string {
		return before + strings.Repeat("x", n-len(before+after)) + after
	}
	for _, tc := range []struct {
		contact string
		want    int
	}{
		{"<" + long("sip:", "@"+me, 225) + ">", 200},
		{"<" + long("sip:", "@"+me, 226) + ">", 500},
		{"<" + long("x:", "", 226) + ">", 500},
		{"<" + long("sip:", "@127.0.0.1:99999999", 226) + ">", 500},
		{long("sip:", "@"+me, 226) + ";p=<x>", 500},
		{long("sip:", "@"+me, 226) + ";p=<x", 500},
		{long("<sip:a@"+me+">", "", 226), 500},
	} {
		c.cseq++
		raw, m := k.requestFrom(c.from, "re-INVITE", func(me string) string {
			return strings.Replace(c.in("INVITE", me, offer), "Contact: <sip:caller@"+me+">", "Contact: "+tc.contact, 1)
		})
		if m.Status != tc.want {
			t.Errorf("Contact %s: got\n%s\nwant %d", tc.contact, raw, tc.want)
		}
		if tc.want != 200 {
			continue
		}
		c.ack()
		recv(t, b.got, "offer")
		recv(t, b.got, "answer")
		row := func() string {
			return k.psql("kamailio", "SELECT caller_cseq, caller_contact FROM dialog WHERE callid = 'long-reinvite'")
		}
		if want := "2|" + strings.Trim(tc.contact, "<>"); !eventually(func() bool { return row() == want }) {
			t.Errorf("the row has %s, want %s", row(), want)
		}
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
	c.send("INVITE", offer)
	if got := k.psql("kamailio", "SELECT caller_cseq FROM dialog WHERE callid = 'long-reinvite'"); got != strconv.Itoa(c.cseq) {
		t.Errorf("the row has CSeq %s after the next re-INVITE, want %d", got, c.cseq)
	}
}

// sipID returns the Call-ID of SIP message msg.
func sipID(msg string) string {
	m, _ := sipmsg.Parse([]byte(msg))
	return m.CallID
}

// A call whose offer or answer, with its Call-ID and both tags, is more
// than the gate takes in a restore gets 500 at its 2xx.
func TestG2ExchangeTooLarge(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	pad := strings.Repeat("a=x-pad:0123456789\r\n", 27)
	tag := newUA(t, strings.Repeat("t", 64), answerSDP)
	if raw, m := k.inviteSDP("long-offer", "callee@"+tag.addr, offer+pad); m.Status != 500 {
		t.Errorf("INVITE with a long offer and To tag: got\n%s\nwant 500", raw)
	}
	answer := newUA(t, "callee", answerSDP+pad+strings.Repeat("a=x-pad:0123456789\r\n", 3))
	if raw, m := k.invite("long-answer", "callee@"+answer.addr); m.Status != 500 {
		t.Errorf("INVITE with a long answer: got\n%s\nwant 500", raw)
	}
}

// pauseDB freezes k's PostgreSQL until the test ends.
func (k *g2) pauseDB() {
	k.t.Helper()
	if err := k.rt.Pause(k.t.Context(), k.db); err != nil {
		k.t.Fatal(err)
	}
	k.t.Cleanup(func() {
		if err := k.rt.Unpause(context.Background(), k.db); err != nil {
			k.t.Error(err)
		}
	})
}

// lockDB holds both dialog tables of k's PostgreSQL until the test calls
// release, or for 60 s, and returns once they are held.
func (k *g2) lockDB() (release func()) {
	k.t.Helper()
	ended := make(chan string, 1)
	go func() {
		out, err := k.rt.ExecOutput(k.t.Context(), k.db, "psql", "-U", "kamailio", "-d", "kamailio", "-c",
			"SET application_name = 'dialog-lock'; BEGIN; LOCK TABLE dialog, dialog_vars IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(60); COMMIT;")
		ended <- fmt.Sprintf("%v\n%s", err, out)
	}()
	start := time.Now()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !k.dbLocked() {
		if time.Since(start) > 30*time.Second {
			k.t.Fatal("the dialog tables are not locked after 30 s")
		}
		select {
		case out := <-ended:
			k.t.Fatalf("the dialog tables are not locked, psql ended: %s", out)
		case <-tick.C:
		}
	}
	k.t.Logf("the dialog tables are locked after %v", time.Since(start))
	return func() {
		k.t.Helper()
		if k.psql("kamailio", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = 'dialog-lock'") != "t" {
			k.t.Fatal("the dialog tables were unlocked before the test released them")
		}
		<-ended
	}
}

// releaseOnWait ends lockDB's lock as soon as a query like pattern waits
// for it. The database itself polls: from the test, the poll and the
// release took over the database timeout on a loaded host. It returns once
// the poll runs; the channel gets its result.
func (k *g2) releaseOnWait(pattern string) <-chan error {
	k.t.Helper()
	done := make(chan error, 1)
	go func() {
		out, err := k.rt.ExecOutput(k.t.Context(), k.db, "psql", "-U", "kamailio", "-d", "kamailio", "-v", "ON_ERROR_STOP=1", "-c",
			"SET application_name = 'dialog-release'; DO $$ BEGIN FOR i IN 1..3000 LOOP "+
				"PERFORM pg_stat_clear_snapshot(); "+
				"IF EXISTS (SELECT FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '"+pattern+"') THEN "+
				"PERFORM pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = 'dialog-lock'; RETURN; END IF; "+
				"PERFORM pg_sleep(0.01); END LOOP; RAISE 'no query waited for the lock in 30 s'; END $$;")
		if err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
		done <- err
	}()
	if !eventually(func() bool {
		return k.psql("kamailio", "SELECT count(*) FROM pg_stat_activity WHERE application_name = 'dialog-release'") == "1"
	}) {
		k.t.Fatal("the release does not poll")
	}
	return done
}

// dbLocked reports whether lockDB holds both dialog tables.
func (k *g2) dbLocked() bool {
	k.t.Helper()
	return k.psql("kamailio", "SELECT count(*) FROM pg_locks WHERE mode = 'AccessExclusiveLock' AND granted "+
		"AND relation IN ('dialog'::regclass, 'dialog_vars'::regclass)") == "2"
}

// With PostgreSQL paused, a request of a call is answered once each of its
// database calls failed: 4 s for the first, 2 s for each later reconnect.
func TestG2DatabasePaused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		method string
		ack    bool
		within time.Duration
	}{
		{name: "bye", method: "BYE", ack: true, within: 10 * time.Second},
		// The ACK's two row updates, then the BYE's: 12.0 s measured.
		{name: "ack-bye", method: "BYE", within: 15 * time.Second},
		// The INVITE's row update, the media address the route keeps for
		// the side and the 2xx's dialog variables: 16.1 s.
		{name: "reinvite", method: "INVITE", ack: true, within: 20 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startG2(t, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			u := newUA(t, "callee", answerSDP)
			u.re.Store(200)
			s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			raw, _ := k.requestFrom(s, "INVITE", func(me string) string { return inviteRequest(me, "db-paused", "callee@"+u.addr, offer) })
			c := &call{k: k, id: "db-paused", u: u, from: s, route: string(recordRoute.FindSubmatch(raw)[1]), cseq: 1}
			if tc.ack {
				c.ack()
				u.next(t, "ACK")
			}
			k.pauseDB()
			start := time.Now()
			if !tc.ack {
				c.ack()
			}
			sdp := ""
			if tc.method == "INVITE" {
				sdp = offer
			}
			c.cseq++
			if _, err := s.WriteToUDP([]byte(c.in(tc.method, s.LocalAddr().String(), sdp)), net.UDPAddrFromAddrPort(k.sip)); err != nil {
				t.Fatal(err)
			}
			if err := s.SetReadDeadline(start.Add(tc.within)); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 65535)
			for {
				n, err := s.Read(buf)
				if err != nil {
					t.Fatalf("%s: no final response within %v: %v", tc.method, tc.within, err)
				}
				if m, err := sipmsg.Parse(buf[:n]); err == nil && m.Status >= 200 && m.CSeqNum == uint32(c.cseq) && m.CSeqMethod == tc.method {
					t.Logf("%s: %d after %v", tc.method, m.Status, time.Since(start))
					if m.Status != 200 {
						t.Errorf("%s: final response %d, want 200", tc.method, m.Status)
					}
					return
				}
			}
		})
	}
}

// New calls while both dialog tables are locked get 500 within 8 s each,
// from either of the two SIP workers. A call whose INVITE is relayed during
// the lock and that is answered after it has one row and counts once after
// a restart; the calls that got 500 have no row.
func TestG2DatabaseLocked(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	release := k.lockDB()
	for i := range 3 {
		start := time.Now()
		raw, m := k.invite(fmt.Sprintf("db-locked-%d", i), "callee@"+u.addr)
		took := time.Since(start)
		if !k.dbLocked() {
			t.Fatalf("the dialog tables were unlocked during INVITE %d", i)
		}
		// g2.cfg allows 2 s for the write and 2 s for a reconnect before and after it.
		if m.Status != 500 || took > 8*time.Second {
			t.Errorf("INVITE %d: got after %v\n%s\nwant 500 within 8 s", i, took, raw)
		}
	}
	callee, caller := newRawUA(t), newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "db-locked-answered", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	release()
	callee.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	k.restart()
	k.countedOnce("db-locked-answered")
	if got := k.psql("kamailio", "SELECT count(*) FROM dialog WHERE callid LIKE 'db-locked-_'"); got != "0" {
		t.Errorf("after the restart, the calls that got 500 have %s rows, want 0", got)
	}
}

// countedOnce checks that call has one row and that the profile of
// claim-1:ep-1 counts one call.
func (k *g2) countedOnce(call string) {
	k.t.Helper()
	if got := k.psql("kamailio", "SELECT count(*) FROM dialog WHERE callid = '"+call+"'"); got != "1" {
		k.t.Errorf("after the restart, the answered call has %s rows, want 1", got)
	}
	if got := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", "s:claim-1:ep-1"))); got != "1" {
		k.t.Errorf("after the restart, the profile has %s calls, want 1", got)
	}
}

// A call whose callee answers while both dialog tables are locked, and
// whose write before the 2xx waits for the lock, is answered once the lock
// ends within the database timeout, and has one row and counts once after
// a restart.
func TestG2DatabaseLockedAnswer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	k.lockDB()
	ended := k.releaseOnWait("WITH d AS (UPDATE dialog %")
	caller.send(k, inviteRequest(caller.addr, "db-locked-answer", "callee@"+callee.addr, offer))
	callee.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
	start := time.Now()
	if err := <-ended; err != nil {
		t.Fatalf("the write before the 2xx does not wait for the lock: %v", err)
	}
	t.Logf("the lock ended %v after the 2xx", time.Since(start))
	caller.next(t, "SIP/2.0 200")
	k.restart()
	k.countedOnce("db-locked-answer")
}

// A Kamailio restarted while the dialog tables are locked loses no call
// whose caller got a 2xx.
func TestG2DatabaseLockedRestart(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	caller := newUA(t, "", "")
	release := k.lockDB()
	caller.send(k, inviteRequest(caller.addr, "db-locked-restart", "callee@"+u.addr, offer))
	answered := 0
	for final := false; !final; {
		m := recv(t, caller.got, "a final response at the caller")
		if bytes.HasPrefix(m, []byte("SIP/2.0 2")) {
			answered = 1
		}
		final = !bytes.HasPrefix(m, []byte("SIP/2.0 1"))
	}
	containertest.RemoveEarly(t, k.rt, k.name)
	if !k.dbLocked() {
		t.Fatal("the dialog tables were unlocked before Kamailio stopped")
	}
	for len(caller.got) > 0 {
		if bytes.HasPrefix(<-caller.got, []byte("SIP/2.0 2")) {
			answered = 1
		}
	}
	release()
	if k.rpc != nil {
		_ = k.rpc.Close()
		k.rpc = nil
	}
	k.start()
	if got := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", "s:claim-1:ep-1"))); got != strconv.Itoa(answered) {
		t.Errorf("after the restart, the profile has %s calls, want %d", got, answered)
	}
}

// A connection PostgreSQL ended fails its next query at once; the write
// before a 2xx is sent again, and the call is answered.
func TestG2DatabaseConnectionEnded(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	for i := range 3 {
		k.psql("postgres", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'kamailio'")
		if raw, m := k.invite(fmt.Sprintf("conn-ended-%d", i), "callee@"+u.addr); m.Status != 200 {
			t.Errorf("INVITE %d: got\n%s\nwant the callee's 200", i, raw)
		}
	}
}
