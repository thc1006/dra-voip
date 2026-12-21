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
	"time"
)

// reasons holds the reason phrase of each refusal a script may send.
var reasons = map[int]string{486: "Busy Here", 487: "Request Terminated", 488: "Not Acceptable Here", 491: "Request Pending", 500: "Server Internal Error"}

// refusal is the response that refuses req with code, with To tag tag
// unless req's To has one.
func refusal(req Msg, code int, tag string) (Msg, error) {
	r, ok := reasons[code]
	if !ok {
		return Msg{}, fmt.Errorf("no refusal %d", code)
	}
	return Reply(req, fmt.Sprintf("%d %s", code, r), tag, "", ""), nil
}

// cancel answers the CANCEL c when it cancels s's INVITE (RFC 3261
// section 9.2): a 200 to c, and when s has sent no final response yet, a
// 487 to the INVITE, which s then sends again until its ACK. s ends 64*T1
// after its final response, as Timer L of RFC 6026 ends a 2xx's.
func (s *serverTxn) cancel(c Msg, tag string, now time.Time) (ok bool, toCancel, toInvite Msg) {
	if branch(c) != branch(s.req) || cseqMethod(c) != "CANCEL" || !s.end.IsZero() && !now.Before(s.end) {
		return false, Msg{}, Msg{}
	}
	if s.end.IsZero() {
		toInvite, _ = refusal(s.req, 487, tag)
		s.respond(toInvite, now)
	}
	return true, Reply(c, "200 OK", tag, "", ""), toInvite
}

// release sends the held answer at now, unless a final response, such as
// the 487 to a CANCEL, went first.
func (s *serverTxn) release(now time.Time) Msg {
	resp := s.held
	s.held = Msg{}
	if resp.Start == "" || !s.end.IsZero() {
		return Msg{}
	}
	s.respond(resp, now)
	return resp
}
