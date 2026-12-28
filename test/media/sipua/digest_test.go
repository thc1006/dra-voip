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
	"slices"
	"testing"
)

func TestAuthorize(t *testing.T) {
	// The example of RFC 2617 section 3.5, answered without its qop.
	req := Msg{Start: "GET /dir/index.html HTTP/1.1", Hdrs: [][2]string{{"via", "SIP/2.0/UDP a;rport;branch=z1"}, {"cseq", "1 GET"}}}
	login := Login{Realm: "testrealm@host.com", Password: "Circle Of Life"}
	const nonce = `nonce="dcd98b7102dd2f0e8b11d0f600bfb0c093"`
	for _, tc := range []struct{ ask, want string }{
		{`Digest realm="testrealm@host.com", ` + nonce, `, algorithm=MD5`},
		{`Digest algorithm=MD5,` + nonce + `, opaque="5ccc", realm="testrealm@host.com"`, `, algorithm=MD5, opaque="5ccc"`},
		{`Digest realm="testrealm@host.com", qop="auth,auth-int", ` + nonce, ""},
		{`Digest realm="testrealm@host.com", algorithm=SHA-256, ` + nonce, ""},
		{`Digest realm="other", ` + nonce, ""},
		{`Digest realm="testrealm@host.com"`, ""},
		{`Basic realm="testrealm@host.com"`, ""},
	} {
		for status, headers := range map[string][2]string{"401 Unauthorized": {"www-authenticate", "authorization"},
			"407 Proxy Authentication Required": {"proxy-authenticate", "proxy-authorization"}} {
			resp := Msg{Start: "SIP/2.0 " + status, Hdrs: [][2]string{{headers[0], tc.ask}}}
			got, err := login.authorize(req, resp, "Mufasa", "z2")
			if tc.want == "" {
				if err == nil {
					t.Errorf("authorize for %s = %+v, want an error", tc.ask, got)
				}
				continue
			}
			want := [][2]string{{"via", "SIP/2.0/UDP a;rport;branch=z2"}, {"cseq", "2 GET"}, {headers[1], `Digest username="Mufasa", realm="testrealm@host.com", ` +
				nonce + `, uri="/dir/index.html", response="670fd8c2df070c60b045671b8b24ff02"` + tc.want}}
			if err != nil || got.Start != req.Start || !slices.Equal(got.Hdrs, want) {
				t.Errorf("authorize for %s = %+v, %v; want headers %q", tc.ask, got, err, want)
			}
		}
	}
	if req.Get("cseq") != "1 GET" {
		t.Errorf("authorize changed its request to %+v", req)
	}
}
