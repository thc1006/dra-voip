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
	"cmp"
	"crypto/md5"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A Login is a SIP user's realm and password at the server it registers
// with.
type Login struct{ Realm, Password string }

// credentials are the headers that carry a Login's answer.
var credentials = []string{"authorization", "proxy-authorization"}

var digestParam = regexp.MustCompile(`(\w+)\s*=\s*(?:"([^"]*)"|([^\s,"]+))`)

// authorize is req again as a new transaction with branch br and the next
// CSeq number, with user's answer to the 401 or 407 resp (RFC 3261 section
// 22). It knows MD5 without a qop, which is what a server that asks for no
// qop takes.
func (l Login) authorize(req, resp Msg, user, br string) (Msg, error) {
	ask, answer := "www-authenticate", credentials[0]
	if strings.HasPrefix(resp.Start, "SIP/2.0 407 ") {
		ask, answer = "proxy-authenticate", credentials[1]
	}
	scheme, params, _ := strings.Cut(resp.Get(ask), " ")
	p := map[string]string{}
	for _, m := range digestParam.FindAllStringSubmatch(params, -1) {
		p[strings.ToLower(m[1])] = m[2] + m[3]
	}
	if !strings.EqualFold(scheme, "Digest") || p["realm"] != l.Realm || p["nonce"] == "" || p["qop"] != "" ||
		!strings.EqualFold(cmp.Or(p["algorithm"], "MD5"), "MD5") {
		return Msg{}, fmt.Errorf("%s asks for %q", resp.Start, resp.Get(ask))
	}
	method, uri := cseqMethod(req), strings.Fields(req.Start)[1]
	sum := func(s string) string { return fmt.Sprintf("%x", md5.Sum([]byte(s))) }
	response := sum(sum(user+":"+l.Realm+":"+l.Password) + ":" + p["nonce"] + ":" + sum(method+":"+uri))
	value := fmt.Sprintf(`Digest username="%s", realm="%s", nonce="%s", uri="%s", response="%s", algorithm=MD5`, user, l.Realm, p["nonce"], uri, response)
	if p["opaque"] != "" {
		value += `, opaque="` + p["opaque"] + `"`
	}
	n, _ := strconv.Atoi(cseqNum(req))
	req.Hdrs = slices.Clone(req.Hdrs)
	for i, h := range req.Hdrs {
		switch h[0] {
		case "via":
			req.Hdrs[i][1] = strings.Replace(h[1], branch(req), br, 1)
		case "cseq":
			req.Hdrs[i][1] = strconv.Itoa(n+1) + " " + method
		}
	}
	req.Hdrs = append(req.Hdrs, [2]string{answer, value})
	return req, nil
}
