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

package executor

import (
	"errors"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestPingUDP(t *testing.T) {
	for name, c := range map[string]struct {
		skip   int // the pings without an answer
		answer string
		ok     bool
	}{
		"at once":        {0, "COOKIE d6:result4:ponge", true},
		"at the third":   {2, "COOKIE d6:result4:ponge", true},
		"never":          {3, "COOKIE d6:result4:ponge", false},
		"another cookie": {0, "x d6:result4:ponge", false},
		"an error":       {0, "COOKIE d6:result5:errore", false},
	} {
		t.Run(name, func(t *testing.T) {
			relay, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = relay.Close() }()
			go func() {
				buf := make([]byte, 1500)
				for i := 0; ; i++ {
					n, from, err := relay.ReadFrom(buf)
					if err != nil {
						return
					}
					cookie, body, _ := strings.Cut(string(buf[:n]), " ")
					if i >= c.skip && body == "d7:command4:pinge" {
						_, _ = relay.WriteTo([]byte(strings.Replace(c.answer, "COOKIE", cookie, 1)), from)
					}
				}
			}()
			if err := pingUDP(t.Context(), "udp:"+relay.LocalAddr().String()); (err == nil) != c.ok {
				t.Errorf("got %v, want an answer %t", err, c.ok)
			}
		})
	}
}

// The member of an available set is not enabled while its relay is silent,
// and in the next tick when that answers, also within the wait of 5 s after
// the last try.
func TestSilentNotEnabled(t *testing.T) {
	const url = "udp:10.0.0.1:2223"
	for name, c := range map[string]struct {
		candidate bool
		answers   int // seconds after the last answer
	}{"candidate": {true, 20}, "old calls": {false, 20}, "candidate, within the wait": {true, 4}, "old calls, within the wait": {false, 4}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, ctl, api := applier(t)
				if err := e.reconcile(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctl.idle[url] = true
				if c.candidate {
					api.set.Spec.Revision, api.set.Spec.Candidate = 5, true
				}
				tries := keepInactive(t, e, ctl)
				if at, want := tries(time.Duration(c.answers)*time.Second), []int{0}; !slices.Equal(at, want) {
					t.Errorf("a silent relay's member was tried at %v s, want %v", at, want)
				}
				delete(ctl.down, url)
				if at, want := tries(30*time.Second), []int{c.answers + 1}; !slices.Equal(at, want) || ctl.idle[url] || (ctl.tables["cand"]["sets"] == "7") != c.candidate {
					t.Errorf("tried at %v s once it answers, want %v; cand sets is %q", at, want, ctl.tables["cand"]["sets"])
				}
			})
		})
	}
}

// A round forgets the relay of a set that is not available any more.
func TestPingForgets(t *testing.T) {
	e, ctl, api := applier(t)
	ctl.down = map[string]bool{"udp:10.0.0.1:2223": true}
	for range 3 {
		_ = e.reconcile(t.Context())
	}
	if !e.relays["udp:10.0.0.1:2223"].silent() {
		t.Fatalf("relays %+v, want set 7's silent", e.relays)
	}
	off(&api.set.Spec)
	api.set.Spec.Revision = 5
	if err := e.reconcile(t.Context()); err != nil || len(e.relays) != 0 {
		t.Errorf("reconcile: %v, relays %+v; want none", err, e.relays)
	}
}

// While the record cannot be read, the rows, the members and what the rounds
// found of the relays stay as they are, also when a relay's answers change.
func TestRecordUnreadKeepsMembers(t *testing.T) {
	for _, silent := range []bool{false, true} {
		e, ctl, _ := applier(t)
		if silent {
			e, ctl, _ = silenced(t)
		} else {
			runTick(t, e)
		}
		unreadable(t, e)
		rows, nodes, relays := slices.Clone(ctl.db.rows), slices.Clone(ctl.nodes), maps.Clone(e.relays)
		ctl.down = map[string]bool{member7: !silent}
		for range silentRounds + 1 {
			if err := e.reconcile(t.Context()); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("silent %t: reconcile = %v, want %v", silent, err, os.ErrPermission)
			}
		}
		if !slices.Equal(ctl.db.rows, rows) || !slices.Equal(ctl.nodes, nodes) || !maps.Equal(e.relays, relays) {
			t.Errorf("silent %t: rows %+v, nodes %+v, relays %+v; want %+v, %+v, %+v", silent, ctl.db.rows, ctl.nodes, e.relays, rows, nodes, relays)
		}
	}
}
