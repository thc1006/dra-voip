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
	"fmt"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// With one SIP worker, the CANCEL comes to the worker whose onreply_route
// dropped the callee's 2xx. The caller still gets the callee's 487, also
// when it sends its CANCEL again.
func TestG2CancelAfterDropped2xx(t *testing.T) {
	for _, tc := range []struct {
		call  string
		again bool
	}{
		{"dropped-once", false},
		{"dropped-again", true},
	} {
		t.Run(tc.call, func(t *testing.T) {
			m := newNGModel(t)
			k := startCfg(t, kamailio.G2, uaList, m.sock(1)+"children=1\n")
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			callee, caller := newRawUA(t), newUA(t, "", "")
			inv := ringing(t, k, tc.call, caller, callee)
			m.failOn.Store(new("7:command6:answer"))
			callee.reply(inv, "200 OK", answerSDP)
			m.next(t, "delete", fmt.Sprintf("%d:%s", len(tc.call), tc.call))

			// Every message the caller gets from here on, in order.
			next := func(want string) []byte {
				t.Helper()
				msg := recv(t, caller.got, want+" at the caller")
				if !bytes.HasPrefix(msg, []byte(want)) {
					t.Fatalf("the caller got %.300q, want %s", msg, want)
				}
				return msg
			}
			cancel := cancelRequest(caller.addr, tc.call, "callee@"+callee.addr)
			caller.send(k, cancel)
			callee.reply(callee.next(t, "CANCEL "), "200 OK", "")
			next("SIP/2.0 200 ")
			if tc.again {
				caller.send(k, cancel)
				next("SIP/2.0 200 ")
			}
			callee.reply(inv, "487 Request Terminated", "")
			if msg := next("SIP/2.0 487 "); !bytes.Contains(msg, []byte(";tag=callee")) {
				t.Errorf("the caller's 487 is not the callee's:\n%s", msg)
			}
		})
	}
}
