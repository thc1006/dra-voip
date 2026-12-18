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
	"strings"
	"time"
)

// A serverTxn is the callee's side of an INVITE (RFC 3261 sections 17.2.1
// and 13.3.1.4): each copy of the INVITE gets the last response again,
// and a final response goes again by Timer G until its ACK comes or Timer
// H ends it.
type serverTxn struct {
	req   Msg
	t1    time.Duration
	last  Msg           // the last response sent
	at    time.Time     // the next copy of the final response
	wait  time.Duration // the interval after that copy
	end   time.Time     // Timer H
	acked bool
	held  Msg // the answer a step keeps until it releases it
}

// respond records resp as sent at now.
func (s *serverTxn) respond(resp Msg, now time.Time) {
	s.last = resp
	if !strings.HasPrefix(resp.Start, "SIP/2.0 1") {
		s.at, s.wait, s.end = now.Add(s.t1), min(2*s.t1, T2), now.Add(64*s.t1)
	}
}

// tick reports whether the final response goes again at now, and whether
// Timer H fired without an ACK.
func (s *serverTxn) tick(now time.Time) (resend, timedOut bool) {
	switch {
	case s.acked || s.at.IsZero():
		return false, false
	case !now.Before(s.end):
		s.at = time.Time{}
		return false, true
	case now.Before(s.at):
		return false, false
	}
	s.at, s.wait = s.at.Add(s.wait), min(2*s.wait, T2)
	return true, false
}

// take reports whether in belongs to s: a copy of its INVITE, which gets
// the last response again (resend), or the ACK of its final response. A
// 2xx's ACK is a transaction of its own, so an ACK matches by Call-ID and
// CSeq number.
func (s *serverTxn) take(in Msg) (ok, resend bool) {
	if strings.HasPrefix(in.Start, "ACK ") {
		ok = !s.end.IsZero() && in.Get("call-id") == s.req.Get("call-id") && cseqNum(in) == cseqNum(s.req)
		s.acked = s.acked || ok
		return ok, false
	}
	if branch(in) != branch(s.req) || cseqMethod(in) != "INVITE" {
		return false, false
	}
	return true, s.last.Start != ""
}

func cseqNum(m Msg) string {
	n, _, _ := strings.Cut(m.Get("cseq"), " ")
	return n
}
