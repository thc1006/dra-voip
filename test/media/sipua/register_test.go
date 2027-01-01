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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// challenge answers req with status, which asks for credentials.
func (p *fakePeer) challenge(t *testing.T, req Msg, status, header string) {
	t.Helper()
	resp := Reply(req, status, "b", "", "")
	resp.Hdrs = append(resp.Hdrs, [2]string{header, fmt.Sprintf(`Digest realm="voip.test", nonce="n%s"`, cseqNum(req))})
	if err := p.Send(resp, p.caller); err != nil {
		t.Fatal(err)
	}
}

// A UA with a login registers, and calls with the credentials that each
// challenge asks for.
func TestLogin(t *testing.T) {
	p := startUA(t, Call{User: "1001", Login: Login{"voip.test", "zq-secret"}, Steps: []Step{{ID: "call", Action: "invite", To: "sip:1002@voip.test"}}})
	reg := p.next(t, "REGISTER sip:voip.test ", "1 REGISTER")
	if want := "<sip:1001@" + p.caller.String() + ">"; reg.Get("contact") != want || reg.Get("to") != "<sip:1001@voip.test>" {
		t.Errorf("REGISTER %+v, want sip:1001@voip.test at %s", reg, want)
	}
	p.challenge(t, reg, "401 Unauthorized", "www-authenticate")
	reg = p.next(t, "REGISTER ", "2 REGISTER")
	if !strings.Contains(reg.Get("authorization"), `nonce="n1", uri="sip:voip.test"`) {
		t.Errorf("REGISTER again %+v, want the answer to the challenge", reg)
	}
	p.answer(t, reg, "200 OK")

	inv := p.next(t, "INVITE ", "1 INVITE")
	if _, err := os.Stat(filepath.Join(p.out, Registered)); err != nil {
		t.Errorf("the INVITE came before the UA said that it had registered: %v", err)
	}
	if !strings.HasPrefix(inv.Get("from"), "sip:1001@voip.test;tag=") {
		t.Errorf("INVITE from %q, want sip:1001@voip.test", inv.Get("from"))
	}
	p.challenge(t, inv, "407 Proxy Authentication Required", "proxy-authenticate")
	p.next(t, "ACK ", "1 ACK")
	again := p.next(t, "INVITE ", "2 INVITE")
	auth := again.Get("proxy-authorization")
	if !strings.Contains(auth, `nonce="n1", uri="sip:1002@voip.test"`) || again.Get("call-id") != inv.Get("call-id") || Branch(again) == Branch(inv) {
		t.Errorf("INVITE again %+v, want the answer to the challenge in the same call", again)
	}
	p.answer(t, again, "200 OK")
	if ack := p.next(t, "ACK ", "2 ACK"); ack.Get("proxy-authorization") != auth {
		t.Errorf("ACK %+v, want the credentials of its INVITE", ack)
	}
	p.stop()
	p.answer(t, p.next(t, "BYE ", "3 BYE"), "200 OK")
	if err := p.wait(t); err != nil {
		t.Errorf("run = %v, want nil", err)
	}
}

// A UA that cannot register runs no step. One whose INVITE is challenged
// again takes that as the call's result.
func TestLoginRefused(t *testing.T) {
	call := Call{User: "1001", Login: Login{"voip.test", "zq-secret"}, t1: 5 * time.Millisecond, Steps: []Step{{ID: "call", Action: "invite", To: "sip:1002@voip.test"}}}
	for _, tc := range []struct {
		name string
		peer func(p *fakePeer)
		want string
		step string // the call's result
	}{
		{"register twice", func(p *fakePeer) {
			p.challenge(t, p.next(t, "REGISTER ", "1 REGISTER"), "401 Unauthorized", "www-authenticate")
			p.challenge(t, p.next(t, "REGISTER ", "2 REGISTER"), "401 Unauthorized", "www-authenticate")
		}, `REGISTER: answered "SIP/2.0 401 Unauthorized"`, ""},
		{"no answer", func(*fakePeer) {}, `REGISTER: answered "no final response"`, ""},
		{"stopped", func(p *fakePeer) { p.next(t, "REGISTER ", "1 REGISTER"); p.stop() }, "REGISTER: context canceled", ""},
		{"invite twice", func(p *fakePeer) {
			p.answer(t, p.next(t, "REGISTER ", "1 REGISTER"), "200 OK")
			p.challenge(t, p.next(t, "INVITE ", "1 INVITE"), "407 Proxy Authentication Required", "proxy-authenticate")
			p.challenge(t, p.next(t, "INVITE ", "2 INVITE"), "407 Proxy Authentication Required", "proxy-authenticate")
			p.next(t, "ACK ", "2 ACK")
		}, "0 of 1 steps met", "SIP/2.0 407 Proxy Authentication Required"},
	} {
		p := startUA(t, call)
		tc.peer(p)
		err := p.wait(t)
		result := ""
		if s := steps(t, p.out); len(s) == 1 {
			result = s[0].Result
		}
		if _, err := os.Stat(filepath.Join(p.out, Registered)); (err == nil) != (tc.step != "") {
			t.Errorf("%s: file %s: %v", tc.name, Registered, err)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || result != tc.step {
			t.Errorf("%s: run = %v, the call's result %q; want %q and %q", tc.name, err, result, tc.want, tc.step)
		}
	}
}

// A challenge of an INVITE that is canceled, or of a UA that was stopped,
// ends the call.
func TestLoginEnding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel string
		end    func(p *fakePeer, inv Msg)
		result string
	}{
		{"canceled", "ringing", func(p *fakePeer, inv Msg) {
			p.answer(t, inv, "180 Ringing")
			p.answer(t, p.next(t, "CANCEL ", "1 CANCEL"), "200 OK")
		}, "SIP/2.0 407 Proxy Authentication Required"},
		{"stopped", "", func(p *fakePeer, _ Msg) {
			p.stop()
			waitFor(t, "the step's end", func() bool { return len(steps(t, p.out)) == 1 })
		}, "stopped"},
	} {
		step := Step{ID: "call", Action: "invite", To: "sip:1002@voip.test", Cancel: tc.cancel}
		p := startUA(t, Call{User: "1001", Login: Login{"voip.test", "zq-secret"}, Steps: []Step{step}})
		p.answer(t, p.next(t, "REGISTER ", "1 REGISTER"), "200 OK")
		inv := p.next(t, "INVITE ", "1 INVITE")
		tc.end(p, inv)
		p.challenge(t, inv, "407 Proxy Authentication Required", "proxy-authenticate")
		p.next(t, "ACK ", "1 ACK")
		if again, _, err := p.Recv(100*time.Millisecond, func(m Msg) bool { return m.Get("cseq") == "2 INVITE" }); err == nil {
			t.Errorf("%s: the UA sent %+v", tc.name, again)
			p.answer(t, again, "486 Busy Here")
		}
		if err := p.wait(t); err == nil {
			t.Errorf("%s: run = nil, want the step not met", tc.name)
		}
		if s := steps(t, p.out); len(s) != 1 || s[0].Result != tc.result {
			t.Errorf("%s: steps %+v, want the result %q", tc.name, s, tc.result)
		}
	}
}
