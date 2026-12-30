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
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/executor"
)

// reload has Kamailio load its set database.
func (k *g2) reload() {
	k.t.Helper()
	// Kamailio refuses a reload within 10 s of its start.
	_, err := k.call("rtpengine.reload")
	for range 12 {
		if err == nil {
			break
		}
		time.Sleep(time.Second) //nolint:forbidigo // retry interval
		_, err = k.call("rtpengine.reload")
	}
	if err != nil {
		k.t.Fatal(err)
	}
}

// A member whose row is disabled gets no command once Kamailio has loaded
// the row.
func TestG2ReloadUnavailable(t *testing.T) {
	for _, c := range []struct {
		method, body string
		status       int
	}{{"BYE", "", 200}, {"INVITE", hold, 500}} {
		t.Run(c.method, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startG2(t, b.sock(7))
			sas := authorities{drawSet(rand.New(rand.NewPCG(1, 0)), 7, b.addr)}
			e := k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: registrable(sas...), EndpointOwnerships: owned("127.0.0.1", sas), Warn: event, Note: event})
			u := newUA(t, "callee", answerSDP)
			u.re.Store(200)
			old := k.dial("old", offer, u)

			s := &sas[0].Spec
			s.Revision, s.Available, s.Candidate = s.Revision+1, false, false
			if err := e.Apply(t.Context(), 7); err != nil {
				t.Fatal(err)
			}
			if err := e.Reenable(t.Context(), sas); err != nil {
				t.Fatal(err)
			}
			k.reload()
			for len(b.got) > 0 {
				<-b.got
			}
			if _, m := old.send(c.method, c.body); m.Status != c.status {
				t.Errorf("%s: final response %d, want %d", c.method, m.Status, c.status)
			}
			select {
			case r := <-b.got:
				t.Errorf("after the reload the relay got\n%s", r)
			case r := <-b.deleted:
				t.Errorf("after the reload the relay got\n%s", r)
			case <-time.After(3 * time.Second):
			}
		})
	}
}

// Kamailio does not ping a silent relay after a reload. Once the relay
// answers, the executor enables its member, and a call it carries goes on.
func TestG2ReloadSilent(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(7))
	sas := authorities{drawSet(rand.New(rand.NewPCG(1, 0)), 7, b.addr)}
	e := k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: registrable(sas...), EndpointOwnerships: owned("127.0.0.1", sas), Warn: event, Note: event})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	old := k.dial("old", offer, u)
	// check runs n ticks and compares the row and Kamailio's member.
	check := func(n int, row, disabled, active string) {
		t.Helper()
		for range n {
			if err := errors.Join(e.Reenable(t.Context(), sas), e.Ping(t.Context())); err != nil {
				t.Fatal(err)
			}
		}
		got := rpcStructs(k.kamcmd("rtpengine.show", "all"))
		if r := k.psql("kamailio", "SELECT disabled FROM rtpengine"); r != row || len(got) != 1 || got[0]["disabled"] != disabled || got[0]["active"] != active {
			t.Fatalf("after %d ticks: row disabled %s, member %v; want %s, disabled %s, active %s", n, r, got, row, disabled, active)
		}
	}
	check(2, "0", "0", "1")

	ping := "7:command4:ping"
	b.dropOn.Store(&ping)
	check(4, "1", "0", "1")
	k.reload()
	for len(b.got) > 0 {
		<-b.got
	}
	check(0, "1", "1", "0")
	select {
	case r := <-b.got:
		t.Errorf("after the reload Kamailio sent the silent relay\n%s", r)
	default:
	}
	check(1, "1", "1", "0")

	b.dropOn.Store(nil)
	check(1, "1", "1", "0")
	check(1, "1", "0", "1")
	check(1, "0", "0", "1")
	if _, m := old.send("INVITE", hold); m.Status != 200 {
		t.Errorf("re-INVITE once the relay answers: final response %d, want 200", m.Status)
	}
}
