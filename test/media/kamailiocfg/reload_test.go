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
	"math/rand/v2"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/executor"
)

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
				t.Fatal(err)
			}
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
