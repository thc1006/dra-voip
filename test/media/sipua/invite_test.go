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

package sipua

import (
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestInviteLikePjsua(t *testing.T) {
	b, err := os.ReadFile("testdata/pjsua-invite.txt")
	if err != nil {
		t.Fatal(err)
	}
	want, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	inv := firstInvite{user: "ua-a", addr: netip.MustParseAddrPort("10.77.0.21:5060"), to: "sip:ua-b@10.77.0.22", proxy: netip.MustParseAddrPort("10.77.0.10:5060"),
		callID: "LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ", tag: "qcomynDy4VIVhBBRHUZunPjgcxO21G0K",
		branch: "z9hG4bKPjG3Egt7Lp7B1Pi0vrC1ZKQMp26IObsKtm", cseq: 1812, sdp: want.Body}
	got, err := Parse(inv.msg().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	// Only the User-Agent may differ: the scripted UA does not claim to be pjsua.
	drop := func(h [2]string) bool { return h[0] == "user-agent" }
	if got.Start != want.Start || got.Body != want.Body || !slices.Equal(slices.DeleteFunc(got.Hdrs, drop), slices.DeleteFunc(want.Hdrs, drop)) {
		t.Errorf("INVITE =\n%q\n%+v, want pjsua's\n%q\n%+v", got.Start, got.Hdrs, want.Start, want.Hdrs)
	}
	inv.addr, inv.proxy = netip.MustParseAddrPort("10.77.0.21:5062"), netip.MustParseAddrPort("10.77.0.10:5070")
	m := inv.msg()
	if !strings.HasPrefix(m.Get("via"), "SIP/2.0/UDP 10.77.0.21:5062;") || m.Get("contact") != "<sip:ua-a@10.77.0.21:5062;ob>" ||
		!strings.HasPrefix(m.Get("from"), "sip:ua-a@10.77.0.21;") || m.Get("route") != "<sip:10.77.0.10:5070;lr>" {
		t.Errorf("INVITE from port 5062 through port 5070: Via %q, Contact %q, From %q, Route %q; want the ports in Via, Contact and Route",
			m.Get("via"), m.Get("contact"), m.Get("from"), m.Get("route"))
	}
}
