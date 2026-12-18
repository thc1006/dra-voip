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
	"os"
	"slices"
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
	got, err := Parse(firstInvite{user: "ua-a", ip: "10.77.0.21", to: "sip:ua-b@10.77.0.22", proxy: "10.77.0.10",
		callID: "LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ", tag: "qcomynDy4VIVhBBRHUZunPjgcxO21G0K",
		branch: "z9hG4bKPjG3Egt7Lp7B1Pi0vrC1ZKQMp26IObsKtm", cseq: 1812, sdp: want.Body}.msg().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	// Only the User-Agent may differ: the scripted UA does not claim to be pjsua.
	drop := func(h [2]string) bool { return h[0] == "user-agent" }
	if got.Start != want.Start || got.Body != want.Body || !slices.Equal(slices.DeleteFunc(got.Hdrs, drop), slices.DeleteFunc(want.Hdrs, drop)) {
		t.Errorf("INVITE =\n%q\n%+v, want pjsua's\n%q\n%+v", got.Start, got.Hdrs, want.Start, want.Hdrs)
	}
}
