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
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// strict is cfg with WITH_STRICT_SOURCE defined, as the chart runs it.
func strict(cfg []byte) []byte {
	return append([]byte("#!define WITH_STRICT_SOURCE\n"), cfg...)
}

// With WITH_STRICT_SOURCE, every offer and answer of a call sets
// strict-source, a re-INVITE's and a restore's too; without it none does.
func TestG2StrictSource(t *testing.T) {
	for _, v := range []struct {
		name string
		cfg  []byte
		want bool
	}{
		{"off", kamailio.G2, false},
		{"on", strict(kamailio.G2), true},
		{"srtp", strict(srtpCfg), true},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, v.cfg, uaList, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			u := newUA(t, "callee", answerSDP)
			u.re.Store(200)
			c := k.dial("strict", offer, u)
			if _, m := c.send("INVITE", hold); m.Status != 200 {
				t.Fatalf("re-INVITE: final response %d, want 200", m.Status)
			}
			c.ack()
			u.re.Store(488)
			if _, m := c.send("INVITE", offer); m.Status != 488 {
				t.Fatalf("second re-INVITE: final response %d, want the callee's 488", m.Status)
			}
			for _, what := range []string{"offer", "answer", "re-INVITE's offer", "its answer", "rejected offer", "restore's offer", "restore's answer"} {
				if req := recv(t, b.got, what); bytes.Contains(req, []byte("13:strict-source")) != v.want {
					t.Errorf("%s with strict-source %v, want %v:\n%s", what, !v.want, v.want, req)
				}
			}
		})
	}
}

// A restore sends the flags of its record: a call recorded before the
// chart turned WITH_STRICT_SOURCE on is restored without strict-source,
// while the re-INVITE's own offer has it.
func TestG2RestoreRecordedFlags(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("restore-flags", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	// As the chart's kamailio.strictSource does it, in a new container.
	k.spec.Args = append(k.spec.Args, "-A", "WITH_STRICT_SOURCE")
	k.restart()
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u.re.Store(488)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Fatalf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	for _, s := range []struct {
		what string
		want bool
	}{{"re-INVITE's offer", true}, {"restore's offer", false}, {"restore's answer", false}} {
		if req := recv(t, b.got, s.what); bytes.Contains(req, []byte("13:strict-source")) != s.want {
			t.Errorf("%s with strict-source %v, want %v:\n%s", s.what, !s.want, s.want, req)
		}
	}
}
