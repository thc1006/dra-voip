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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// A call ends CALL_LIMIT after its ACK, however long it rang and although a
// re-INVITE came in between: Kamailio sends each side a BYE, and their 200s
// settle the call.
func TestG2CallLimit(t *testing.T) {
	const limit = 12 * time.Second
	m := newNGModel(t)
	k := startCfg(t, append([]byte("#!define CALL_LIMIT 12\n"), kamailio.G2...), uaList, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	inv := ringing(t, k, "limit", caller, callee)
	time.Sleep(limit / 3) //nolint:forbidigo // the callee rings
	callee.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: "limit", u: &ua{addr: callee.addr, tag: "callee"}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	start := time.Now()
	callee.next(t, "ACK ")
	time.Sleep(limit / 2) //nolint:forbidigo // the call is up
	c.cseq++
	c.post(c.in("INVITE", caller.addr, hold))
	callee.reply(callee.next(t, "INVITE "), "200 OK", held)
	caller.next(t, "SIP/2.0 200")
	c.ack()
	callee.next(t, "ACK ")

	if !eventuallyWithin(limit, func() bool { return len(callee.got) > 0 }) {
		t.Fatalf("no BYE at the callee %v after the ACK, want one after %v", time.Since(start), limit)
	}
	// Kamailio's timer counts whole seconds.
	if d := time.Since(start); d < limit-2*time.Second || d > limit+4*time.Second {
		t.Errorf("the callee's BYE came %v after the ACK, want about %v", d, limit)
	}
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	caller.next(t, "BYE")
	k.settled("limit")
	if open, bye, reply := k.tuple(); open != "0" || bye != "0" || reply == "0" {
		t.Errorf("after both sides answered Kamailio's BYE: evo %s, evt b %s, r %s; want 0, 0 and a time", open, bye, reply)
	}
	m.noSession(t, "limit", 5*time.Second)
}
