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
	"crypto/md5"
	"fmt"
	"maps"
	"strings"
	"testing"
)

// record returns the items of the termination evidence record of call.
func (k *g2) record(call string) map[string]string {
	k.t.Helper()
	h := fmt.Sprintf("%x:", md5.Sum([]byte(call)))
	got := map[string]string{}
	for _, e := range rpcStructs(k.kamcmd("htable.dump", "evd")) {
		if item, ok := strings.CutPrefix(e["name"], h); ok {
			got[item] = e["value"]
		}
	}
	return got
}

// A call's record is written before its INVITE goes out, once the call is
// counted for its Claim UID and epoch. Another initial INVITE with the
// same Call-ID gets 400 and no offer.
func TestG2CallRecord(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	k.invite("record-call", "callee@"+callee)
	recv(t, b.got, "offer")
	got := k.record("record-call")
	want := map[string]string{"ep": "1:claim-1:ep-1:record-call", "ft": "f-record-call", "cs": "1", "ea": callee}
	if ca := got["ca"]; strings.HasPrefix(ca, "127.0.0.1:") {
		want["ca"] = ca
	}
	if !maps.Equal(got, want) {
		t.Errorf("record of the call: %v, want %v and the caller's 127.0.0.1 address as ca", got, want)
	}

	_, m := k.request("INVITE again", func(me string) string {
		return strings.Replace(inviteRequest(me, "record-call", "callee@"+callee, offer), "z9hG4bK-record-call", "z9hG4bK-again", 1)
	})
	if m.Status != 400 {
		t.Errorf("second INVITE of the Call-ID: final response %d, want 400", m.Status)
	}
	if len(b.got) != 0 {
		t.Errorf("the second INVITE got an offer:\n%s", <-b.got)
	}
	if n := rpcStructs(k.kamcmd("htable.get", "evn", "s:claim-1:ep-1")); len(n) != 1 || n[0]["value"] != "1" {
		t.Errorf("calls counted for claim-1 and ep-1: %v, want 1", n)
	}
}
