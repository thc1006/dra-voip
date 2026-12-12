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
