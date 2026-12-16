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
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A stuck database holds a worker for a bounded time: with PostgreSQL
// paused, the caller's BYE gets its 200 within requestFrom's 10 s, and the
// settled row's write that timed out is logged.
func TestG2DbStuck(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("db-stuck", offer, u)
	u.next(t, "ACK")
	if err := k.rt.Pause(t.Context(), k.db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := k.rt.Unpause(context.Background(), k.db); err != nil {
			t.Error(err)
		}
	})
	start := time.Now()
	if _, m := c.send("BYE", ""); m.Status != 200 {
		t.Errorf("BYE: final response %d, want 200", m.Status)
	}
	t.Logf("BYE answered after %v", time.Since(start))
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DLG-ROW-NOT-ENDED tuple=1:claim-1:ep-1 ci=db-stuck", 10*time.Second); err != nil {
		t.Error(err)
	}
}

// A dialog row INSERT that timed out still runs once the database answers,
// and the dialog module sends it again: the call has one row and counts
// once after a restart.
func TestG2DialogWriteOnce(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	locked := make(chan error, 1)
	go func() {
		_, err := k.rt.ExecOutput(t.Context(), k.db, "psql", "-U", "kamailio", "-d", "kamailio", "-c",
			"BEGIN; LOCK TABLE dialog IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(7); COMMIT;")
		locked <- err
	}()
	if !eventually(func() bool {
		return k.psql("kamailio", "SELECT count(*) FROM pg_locks l JOIN pg_class c ON c.oid = l.relation "+
			"WHERE c.relname = 'dialog' AND l.mode = 'AccessExclusiveLock' AND l.granted") == "1"
	}) {
		t.Fatal("the dialog table is not locked")
	}
	k.dial("write-once", offer, u)
	if err := <-locked; err != nil {
		t.Fatal(err)
	}
	u.next(t, "ACK")
	busy := "SELECT count(*) FROM pg_stat_activity WHERE datname = 'kamailio' AND state = 'active' AND pid <> pg_backend_pid()"
	if !eventually(func() bool { return k.psql("kamailio", busy) == "0" }) {
		t.Fatal("the database is still busy")
	}
	if n := k.psql("kamailio", "SELECT count(*) FROM dialog WHERE callid = 'write-once'"); n != "1" {
		t.Errorf("the call has %s dialog rows, want 1", n)
	}
	k.restart()
	if got := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", "s:claim-1:ep-1"))); got != "1" {
		t.Errorf("after the restart, profile epoch claim-1:ep-1 has %s calls, want 1", got)
	}
}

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
