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
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Registered is the empty file that a UA with a Login makes in its output
// directory once it has registered, from when on calls reach it.
const Registered = "registered"

// challenged reports whether resp asks for the credentials that req lacks.
func challenged(req, resp Msg) bool {
	return (strings.HasPrefix(resp.Start, "SIP/2.0 401 ") || strings.HasPrefix(resp.Start, "SIP/2.0 407 ")) &&
		!slices.ContainsFunc(req.Hdrs, func(h [2]string) bool { return slices.Contains(credentials, h[0]) })
}

// register registers r's user at its SIP address for an hour, longer than
// any call.
func (r *runner) register(ctx context.Context) error {
	aor := "sip:" + r.User + "@" + r.Login.Realm
	req := Msg{Start: "REGISTER sip:" + r.Login.Realm + " SIP/2.0", Hdrs: [][2]string{
		{"via", "SIP/2.0/UDP " + r.self.String() + ";rport;branch=" + newBranch()}, {"max-forwards", "70"},
		{"from", "<" + aor + ">;tag=" + rand.Text()}, {"to", "<" + aor + ">"}, {"call-id", rand.Text()}, {"cseq", "1 REGISTER"},
		{"contact", r.contact()}, {"expires", "3600"}, {"user-agent", userAgent},
	}}
	resp, err := r.exchange(ctx, req)
	if err == nil && challenged(req, resp) {
		if req, err = r.Login.authorize(req, resp, r.User, newBranch()); err == nil {
			resp, err = r.exchange(ctx, req)
		}
	}
	if err == nil && !strings.HasPrefix(resp.Start, "SIP/2.0 2") {
		err = fmt.Errorf("answered %q", resp.Start)
	}
	if err != nil {
		return fmt.Errorf("REGISTER: %w", err)
	}
	return nil
}

// exchange sends req to the proxy and returns its final response.
func (r *runner) exchange(ctx context.Context, req Msg) (Msg, error) {
	c := newClientTxn(req, r.t1, time.Now())
	for resend := true; ctx.Err() == nil; {
		if resend {
			_ = r.ua.Send(req, r.proxy)
		}
		if m, _, err := r.ua.Recv(10*time.Millisecond, func(Msg) bool { return true }); err == nil {
			c.take(m)
		}
		resend, _ = c.tick(time.Now())
		if c.final.Start != "" {
			return c.final, nil
		}
	}
	return Msg{}, ctx.Err()
}
