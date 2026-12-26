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
	"crypto/md5"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// With WITH_ROLLBACK and two sets, each a gate in front of an RTPengine,
// one of 26.0 and one of 26.3, a rejected re-INVITE of a call of the 26.3
// set is rolled back, and one of the 26.0 set gets the restore.
func TestG2RollbackMixedSets(t *testing.T) {
	old, cur := startRTPengine(t, g0a.RTPengineImage), startRTPengine(t, g0a.RTPengine263Image)
	k := startCfg(t, append([]byte("#!define WITH_ROLLBACK\n"), kamailio.G2...), uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s'), (2, 'udp:%s');\n",
			startGate(t, old, "claim-1").LocalAddr(), startGate(t, cur, "claim-2").LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch, 2: "1:1:claim-2:" + gateEpoch})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(488)
	// The Call-ID picks the set; dial until each set has a call.
	calls := map[string]*call{}
	offers := 0 // of the calls of set 1
	for i := 0; i < 20 && len(calls) < 2; i++ {
		id := fmt.Sprintf("rollback-mixed-%d", i)
		c := k.dial(id, offer, u)
		set, _, _ := strings.Cut(k.dump("callset")[fmt.Sprintf("%x", md5.Sum([]byte(id)))], ":")
		if calls[set] == nil {
			calls[set] = c
		}
		if set == "1" {
			offers++
		}
	}
	if calls["1"] == nil || calls["2"] == nil {
		t.Fatalf("sets with a call: %v, want 1 and 2", slices.Sorted(maps.Keys(calls)))
	}
	if !eventually(func() bool { return old.commands(t, "offer") == offers }) {
		t.Errorf("RTPengine 26.0 got %d offers, want the %d of its calls", old.commands(t, "offer"), offers)
	}
	for _, set := range []string{"1", "2"} {
		if _, m := calls[set].send("INVITE", hold); m.Status != 488 {
			t.Fatalf("re-INVITE of set %s: final response %d, want the callee's 488", set, m.Status)
		}
	}
	// Set 1's re-INVITE and its restore each send an offer.
	if !eventually(func() bool { return old.commands(t, "offer") == offers+2 }) {
		t.Errorf("RTPengine 26.0 got %d offers, want %d", old.commands(t, "offer"), offers+2)
	}
	if n := k.value("rbk1", 2); n != "1" {
		t.Errorf("rollbacks of set 2: %s, want 1", n)
	}
	if n := k.value("rbk0", 1); n != "1" {
		t.Errorf("refused rollbacks of set 1: %s, want 1", n)
	}
	if log := k.settledLog("G2-RESTORE", "G2-PENDING"); log != "" {
		t.Errorf("the restore of set 1 did not succeed:\n%s", log)
	}
}
