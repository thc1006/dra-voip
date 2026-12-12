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
	"fmt"
	"strconv"
	"strings"
	"testing"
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
