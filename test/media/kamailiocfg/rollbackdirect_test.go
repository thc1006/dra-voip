//go:build g0a && rtpengine263 && linux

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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// With WITH_ROLLBACK and no gate between Kamailio and RTPengine 26.3, the
// rollback query finds no call under its prefixed call-id, so the rejected
// re-INVITE gets the restore.
func TestG2RollbackWithoutGate(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengine263Image)
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s:%d');\n", r.IP, r.NGPort))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(488)
	c := k.dial("direct-rejected", offer, u)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Fatalf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G4-ROLLBACK-REFUSED set=1 ci=direct-rejected", 10*time.Second); err != nil {
		t.Error(err)
	}
	if !eventually(func() bool {
		return r.commands(t, "query") == 1 && r.commands(t, "offer") == 3 && r.commands(t, "answer") == 2
	}) {
		t.Errorf("RTPengine got %d queries, %d offers and %d answers; want 1, 3 and 2", r.commands(t, "query"), r.commands(t, "offer"), r.commands(t, "answer"))
	}
	if log := k.settledLog("G2-RESTORE", "G2-PENDING"); log != "" {
		t.Errorf("the restore did not succeed:\n%s", log)
	}
	if n := k.value("rbk0", 1); n != "1" {
		t.Errorf("refused rollbacks of set 1: %s, want 1", n)
	}
}
