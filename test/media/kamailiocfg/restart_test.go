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
	"maps"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// kill sends Kamailio signal sig, waits for it to exit and starts it
// again on the same database.
func (k *g2) kill(sig string) {
	k.t.Helper()
	argv := k.rt.Argv("kill", "--signal", sig, k.name)
	if out, err := exec.CommandContext(k.t.Context(), argv[0], argv[1:]...).CombinedOutput(); err != nil {
		k.t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	ctx, cancel := context.WithTimeout(k.t.Context(), 30*time.Second)
	defer cancel()
	if _, err := k.rt.Wait(ctx, k.name); err != nil {
		k.t.Fatalf("kamailio did not exit on SIG%s: %v", sig, err)
	}
	k.restart()
}

// m07Call is an answered call of M07, between UAs of its own.
type m07Call struct {
	*call
	caller *ua
	set    int // whose relay holds the call's session
}

// m07Calls makes answered calls through k until the relays ms of sets 1
// and 2 have two calls each.
func m07Calls(k *g2, sig string, ms []*ngModel) []m07Call {
	k.t.Helper()
	var calls []m07Call
	on := map[int]int{}
	for i := 0; on[1] < 2 || on[2] < 2; i++ {
		if i == 20 {
			k.t.Fatalf("20 calls, %d on set 1 and %d on set 2; want two on each", on[1], on[2])
		}
		id := fmt.Sprintf("m07-%s-%d", sig, i)
		caller, callee := newUA(k.t, "", ""), newUA(k.t, "callee", answerSDP)
		callee.re.Store(200)
		c := k.dialFrom(caller, id, callee)
		c.ack()
		callee.next(k.t, "ACK")
		set := 0
		for i, m := range ms {
			if m.session(id) {
				set = i + 1
			}
		}
		if set == 0 {
			k.t.Fatalf("no relay has a session of %s", id)
		}
		on[set]++
		calls = append(calls, m07Call{call: c, caller: caller, set: set})
	}
	return calls
}

// profiles returns the number of calls in the epoch profile of each set's
// Claim UID and epoch.
func (k *g2) profiles() map[int]int {
	k.t.Helper()
	got := map[int]int{}
	for s := 1; s <= 2; s++ {
		n := strings.TrimSpace(string(k.kamcmd("dlg.profile_get_size", "epoch", fmt.Sprintf("s:claim-%d:ep-%d", s, s))))
		if got[s], _ = strconv.Atoi(n); n != strconv.Itoa(got[s]) {
			k.t.Fatalf("profile of set %d: %q, want a number", s, n)
		}
	}
	return got
}

// M07: Kamailio killed with SIGTERM or SIGKILL while answered calls on two
// sets run loads each call's dialog again, with the same set, Claim UID
// and epoch, and refuses new calls until the executor opens it again.
func TestG2RestartKeepsCalls(t *testing.T) {
	for _, sig := range []string{"TERM", "KILL"} {
		t.Run(sig, func(t *testing.T) {
			ms := []*ngModel{newNGModel(t), newNGModel(t)}
			k := startG2(t, ms[0].sock(1)+ms[1].sock(2))
			cands := map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"}
			k.open(cands)
			calls := m07Calls(k, sig, ms)
			dra := map[string]string{}
			for _, c := range calls {
				dra[c.id] = k.dlgVars(c.id)["dra"]
				if want := fmt.Sprintf("%d:claim-%d:ep-%d:", c.set, c.set, c.set); !strings.HasPrefix(dra[c.id], want) {
					t.Errorf("%s on set %d has dra %q, want one that starts with %s", c.id, c.set, dra[c.id], want)
				}
			}
			want := map[int]int{}
			for _, c := range calls {
				want[c.set]++
			}
			if got := k.profiles(); !maps.Equal(got, want) {
				t.Errorf("before the restart: calls by set %v, want %v", got, want)
			}

			k.kill(sig)
			for _, c := range calls {
				if got := k.dlgVars(c.id)["dra"]; got != dra[c.id] {
					t.Errorf("after the restart, %s has dra %q, want %q", c.id, got, dra[c.id])
				}
			}
			if got := k.profiles(); !maps.Equal(got, want) {
				t.Errorf("after the restart: calls by set %v, want %v", got, want)
			}
			notReady(k, "m07-"+sig+"-closed")
		})
	}
}
