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
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// leg is the record Kamailio keeps of one side of an exchange.
func leg(v int, kind, who, from, to, sdp string) string {
	return fmt.Sprintf("%d:%s:%s:%s:%s:1:replace-origin:%x:%s", v, kind, who, from, to,
		sha256.Sum256([]byte(sdp)), base64.StdEncoding.EncodeToString([]byte(sdp)))
}

// dlgVars returns the variables of the dialog of call, from what kamcmd
// prints of dlg.list, with the parts of each record joined as xo and xa.
func (k *g2) dlgVars(call string) map[string]string {
	k.t.Helper()
	vars := map[string]string{}
	var in bool
	for l := range strings.Lines(string(k.kamcmd("dlg.list"))) {
		name, v, _ := strings.Cut(strings.TrimSpace(l), ": ")
		switch {
		case name == "call-id":
			in = v == call
		case in && name == "dra":
			vars[name] = v
		case in && len(name) == 3 && (name[:2] == "xo" || name[:2] == "xa"):
			if len(v) > 512 {
				k.t.Errorf("%s of %s has %d characters, more than 512", name, call, len(v))
			}
			vars[name] = v
		}
	}
	for _, r := range []string{"xo", "xa"} {
		for i := range 4 {
			vars[r] += vars[fmt.Sprintf("%s%d", r, i)]
		}
	}
	return vars
}

// Each side of a call's first exchange is recorded as it went to the relay,
// for a restore after a rejected re-INVITE, in as many dialog variables of
// 512 characters as it takes.
func TestG2ExchangeRecord(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 200)
	// The route, not the module, puts the relay's SDP in each message.
	if _, m := k.invite("record", "callee@"+callee); m.Status != 200 || string(m.Body) != relaySDP {
		t.Fatalf("INVITE: final response %d with %q, want 200 with the relay's SDP", m.Status, m.Body)
	}
	if m, err := sipmsg.Parse(recv(t, got, "INVITE at the callee")); err != nil || string(m.Body) != relaySDP {
		t.Errorf("the callee got an INVITE with %q (%v), want the relay's SDP", m.Body, err)
	}
	vars := k.dlgVars("record")
	for name, want := range map[string]string{
		"xo": leg(1, "o", "c", "f-record", "", offer),
		"xa": leg(1, "a", "c", "f-record", "callee", offer),
	} {
		if vars[name] != want {
			t.Errorf("%s is %q, want %q", name, vars[name], want)
		}
	}

	long := offer + strings.Repeat("a=x-pad:0123456789\r\n", 25)
	if _, m := k.inviteSDP("record-long", "callee@"+callee, long); m.Status != 200 {
		t.Fatalf("INVITE with a long SDP: final response %d, want 200", m.Status)
	}
	vars = k.dlgVars("record-long")
	if want := leg(1, "o", "c", "f-record-long", "", long); vars["xo"] != want || vars["xo1"] == "" || vars["xo2"] != "" {
		t.Errorf("the long offer side is %q in %v, want %q in two parts", vars["xo"], vars, want)
	}
}
