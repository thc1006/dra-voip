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
	"fmt"
	"testing"
	"time"
)

// A round reclaims as many deletes as a round can end, 128: 350 ended
// deletes that come due at once are gone after three whole rounds and two
// partial ones, which at 64 a round would reclaim 320 at most.
func TestG2ReclaimKeepsUp(t *testing.T) {
	const n = 350
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	var ids []string
	for i := range n {
		c := k.dial(fmt.Sprintf("keeps-up-%d", i), offer, u)
		u.next(t, "ACK")
		c.send("BYE", "")
		ids = append(ids, c.id)
	}
	deadline := time.Now().Add(30 * time.Second)
	for _, id := range ids {
		for m.session(id) {
			if time.Now().After(deadline) {
				t.Fatalf("the relay still has a session of %s", id)
			}
			time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval
		}
	}
	size := func() string {
		got := rpcStructs(k.kamcmd("mqueue.get_size", "delgc"))
		if len(got) != 1 {
			t.Fatalf("mqueue.get_size delgc: %v", got)
		}
		return got[0]["size"]
	}
	// The round holds back the first entry, not yet due.
	if !eventually(func() bool { return size() == fmt.Sprint(n-1) }) {
		t.Fatalf("delgc holds %s, want %d", size(), n-1)
	}
	k.kamcmd("pv.shvSet", "delmax", "int", "1")
	k.rounds(4)
	if got := size(); got != "0" {
		t.Errorf("delgc holds %s after four rounds began, want 0", got)
	}
}
