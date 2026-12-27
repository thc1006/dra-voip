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
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// TestG2FullJournalDrains gives the relay of set 1 a journal with room for
// one call. The next call that finds it full, and each call after that,
// goes through set 2. The call in progress keeps its media, also when its
// re-INVITE finds no room, and once it ends the journal is sealed.
func TestG2FullJournalDrains(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal")
	// A call's first offer keeps room for 14 records, a re-INVITE for 12.
	full, ended := serveJournal(t, dialNG(t, startRTPengine(t, g0a.RTPengineImage)), "claim-1", path, 20*journal.MaxRecord)
	free := startGate(t, startRTPengine(t, g0a.RTPengineImage), "claim-2")
	k := startCfg(t, kamailio.G2, uaList,
		fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s'), (2, 'udp:%s');\n", full.LocalAddr(), free.LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch, 2: "1:1:claim-2:" + gateEpoch})
	a, b := loopbackUDP(t), loopbackUDP(t)
	port := func(c *net.UDPConn) string { return strconv.Itoa(c.LocalAddr().(*net.UDPAddr).Port) }
	caller := strings.Replace(offer, "m=audio 40000", "m=audio "+port(a), 1)
	u := newUA(t, "callee", strings.Replace(answerSDP, "m=audio 50000", "m=audio "+port(b), 1))
	// The Call-ID picks the set to try first.
	var held *call
	var toCallee string
	for i := range 20 {
		id := fmt.Sprintf("full-journal-%d", i)
		c := k.dial(id, caller, u)
		sdp := string(u.next(t, "INVITE"))
		set, _, _ := strings.Cut(k.dump("callset")[fmt.Sprintf("%x", md5.Sum([]byte(id)))], ":")
		switch {
		case set == "1" && held == nil:
			held, toCallee = c, sdp
		case set != "2":
			t.Fatalf("call %s is on set %q, want 2", id, set)
		}
	}
	if held == nil {
		t.Fatal("none of 20 calls went to set 1")
	}
	fromA, fromB := relayAt(t, held.answer), relayAt(t, toCallee)
	if _, m := held.send("INVITE", strings.Replace(caller, "a=sendrecv", "a=sendonly", 1)); m.Status != 500 {
		t.Errorf("re-INVITE with no room in the journal: final response %d, want 500", m.Status)
	}
	if !twoWay(a, b, fromA, fromB) {
		t.Error("no media both ways through set 1 while its relay drains")
	}
	select {
	case err := <-ended:
		t.Fatalf("the gate of set 1 ended during its call: %v", err)
	default:
	}
	if _, m := held.send("BYE", ""); m.Status != 200 {
		t.Errorf("BYE: final response %d, want 200", m.Status)
	}
	// RTPengine lists a deleted call for 30 s more.
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("the gate of set 1 ended with %v, want a drain", err)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("the gate of set 1 is not drained 45 s after its call ended")
	}
	if _, err := journal.Sealed(path); err != nil {
		t.Error(err)
	}
	rs, err := journal.Records(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs[:len(rs)-1] {
		if r.CallID != held.id {
			t.Errorf("record %d of set 1's journal is of call %q, want only %q", r.Seq, r.CallID, held.id)
		}
	}
}
