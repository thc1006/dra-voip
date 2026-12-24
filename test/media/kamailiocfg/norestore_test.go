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
	"crypto/md5"
	"fmt"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A delete recorded while a re-INVITE is out ends the call in a dialog
// still confirmed: the callee's rejection gets no restore.
func TestG2NoRestoreDeleteRecorded(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("delete-during-reinvite", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.re.Store(0)
	k.sent = func() {
		var reply func(int)
		select {
		case reply = <-u.later:
		case <-time.After(5 * time.Second):
			t.Fatal("the re-INVITE did not reach the callee")
		}
		k.kamcmd("htable.seti", "dels", fmt.Sprintf("s:%x:1:ep-1", md5.Sum([]byte(c.id))), "1")
		reply(488)
	}
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Errorf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	k.sent = nil
	recv(t, b.got, "offer of the re-INVITE")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-NO-RESTORE call-ends ci="+c.id, 10*time.Second); err != nil {
		t.Error(err)
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
}
