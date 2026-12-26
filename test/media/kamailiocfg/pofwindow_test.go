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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// In glare the callee's offer may be at the relay, not yet answered, when
// its 491 to the caller's re-INVITE comes back. The Call-ID's route lock
// keeps the 491's rollback or restore out until the callee's route has
// written its pending offer, so the offer goes again after the undo.
func TestG2PendingOfferWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		cfg   []byte
		undo  []string
		again string
	}{
		{"rollback", rollbackCfg, []string{"rb"}, "rb-po"},
		{"restore", kamailio.G2, []string{"v1-xo", "v1-xa"}, "v1-po"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newNGModel(t)
			k := startCfg(t, tc.cfg, uaList, m.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			id := "pof-" + tc.name
			u := newUA(t, "callee", answerSDP)
			c := k.dial(id, offer, u)
			m.next(t, "answer", "")
			caller := newUA(t, "f-"+id, offer)
			caller.re.Store(0)
			u.re.Store(0)
			h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
			// Kamailio sends the held offer again each rtpengine_tout_ms.
			held := h + "-1-e-ro"
			var ids []string
			var reqs [][]byte
			next := func(want string) {
				t.Helper()
				for {
					req := recv(t, m.got, want)
					if id := ngField(req, "dra-request-id"); id != held || !slices.Contains(ids, held) {
						ids, reqs = append(ids, id), append(reqs, req)
						return
					}
				}
			}
			sendonly := strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1)
			release := m.hold(held, 0)
			k.sent = func() {
				var reject func(int)
				select {
				case reject = <-u.later:
				case <-time.After(5 * time.Second):
					t.Fatal("the re-INVITE did not reach the callee")
				}
				next(h + "-2-c-ro")
				k.post(strings.Replace(c.fromCallee(sendonly), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
				next(held)
				// The relay has the callee's offer and holds its reply.
				reject(491)
				window := time.After(700 * time.Millisecond)
				for waiting := true; waiting; {
					select {
					case req := <-m.got:
						if id := ngField(req, "dra-request-id"); id != held {
							t.Errorf("the relay got %s before the callee's offer was answered", id)
						}
					case <-window:
						waiting = false
					}
				}
				release()
			}
			if _, r := c.send("INVITE", hold); r.Status != 491 {
				t.Errorf("re-INVITE: final response %d, want the callee's 491", r.Status)
			}
			k.sent = nil
			want := []string{h + "-2-c-ro", h + "-1-e-ro"}
			for _, step := range tc.undo {
				next("the " + step)
				want = append(want, h+"-2-c-"+step)
			}
			next("the callee's offer again")
			want = append(want, h+"-2-c-"+tc.again)
			select {
			case accept := <-caller.later:
				accept(200)
			case <-time.After(5 * time.Second):
				t.Fatal("the callee's re-INVITE did not reach the caller")
			}
			next("the answer to the callee's offer")
			want = append(want, h+"-1-f-"+id+"-a")
			if !slices.Equal(ids, want) {
				t.Fatalf("the relay got %v, want %v", ids, want)
			}
			po := reqs[len(reqs)-2]
			if ngField(po, "from-tag") != "callee" || ngField(po, "sdp") != ngField(reqs[1], "sdp") {
				t.Errorf("offer sent again\n%s\nwant the callee's\n%s", po, reqs[1])
			}
		})
	}
}
