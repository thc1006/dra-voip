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

// t1 is the round-trip estimate the UA's timers start from (RFC 3261
// section 17.1.1.1).
const t1 = 500 * time.Millisecond

// T2 is the longest interval between copies of a non-INVITE request or of
// a final response (RFC 3261 section 17.1.2.2).
const T2 = 4 * time.Second

// A clientTxn is a client transaction of RFC 3261 section 17.1 over UDP.
// Its owner calls tick to learn when the request goes out again and take
// with each response.
type clientTxn struct {
	req   Msg
	at    time.Time     // the next copy: Timer A or E
	wait  time.Duration // the interval after that copy
	end   time.Time     // Timer B or F
	final Msg           // the first final response, or a note that none came
}

func newClientTxn(req Msg, t1 time.Duration, now time.Time) *clientTxn {
	return &clientTxn{req: req, at: now.Add(t1), wait: 2 * t1, end: now.Add(64 * t1)}
}

func (c *clientTxn) invite() bool { return cseqMethod(c.req) == "INVITE" }

// tick reports whether the request goes out again at now, and whether the
// transaction ended at now without a final response.
func (c *clientTxn) tick(now time.Time) (resend, timedOut bool) {
	if c.final.Start != "" {
		return false, false
	}
	if !c.end.IsZero() && !now.Before(c.end) {
		c.final = Msg{Start: "no final response"}
		return false, true
	}
	if c.at.IsZero() || now.Before(c.at) {
		return false, false
	}
	c.at = c.at.Add(c.wait)
	c.wait *= 2
	if !c.invite() {
		c.wait = min(c.wait, T2)
	}
	return true, false
}

// take reports whether resp answers c's request: the same top Via branch
// and CSeq method (RFC 3261 section 17.1.3). For each non-2xx final
// response to an INVITE, ack is the ACK to send.
func (c *clientTxn) take(resp Msg) (ok bool, ack Msg) {
	if branch(resp) != branch(c.req) || cseqMethod(resp) != cseqMethod(c.req) {
		return false, Msg{}
	}
	switch {
	case strings.HasPrefix(resp.Start, "SIP/2.0 1"):
		switch {
		case !c.invite():
			c.wait = T2
		case !c.at.IsZero():
			// The first to an INVITE; a later one keeps the end a CANCEL set.
			c.at, c.end = time.Time{}, time.Time{}
		}
		return true, Msg{}
	case c.final.Start == "":
		c.final = resp
	}
	if c.invite() && !strings.HasPrefix(resp.Start, "SIP/2.0 2") {
		ack = sameTxn(c.req, "ACK", resp.Get("to"))
	}
	return true, ack
}

// cancel returns the CANCEL of c's INVITE once a provisional response has
// come, and then ends c 64*T1 later unless a final response does first
// (RFC 3261 section 9.1).
func (c *clientTxn) cancel(t1 time.Duration, now time.Time) (Msg, bool) {
	if !c.invite() || !c.at.IsZero() || c.final.Start != "" {
		return Msg{}, false
	}
	c.end = now.Add(64 * t1)
	return cancel(c.req), true
}

// sameTxn is the request of method that goes with req, the UA's own, on
// its transaction, an ACK or a CANCEL: req's Request-URI, Call-ID, From,
// CSeq number, Via and Route, and To as given (RFC 3261 sections 9.1 and
// 17.1.1.3).
func sameTxn(req Msg, method, to string) Msg {
	uri := strings.Fields(req.Start)[1]
	m := Msg{Start: method + " " + uri + " SIP/2.0"}
	for _, h := range req.Hdrs {
		switch h[0] {
		case "to":
			h[1] = to
		case "cseq":
			h[1] = strings.Fields(h[1])[0] + " " + method
		case "via", "call-id", "from", "route", "max-forwards":
		default:
			continue
		}
		m.Hdrs = append(m.Hdrs, h)
	}
	return m
}

// branch is the branch parameter of m's top Via.
func branch(m Msg) string {
	for p := range strings.SplitSeq(m.Get("via"), ";") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(p), "branch="); ok {
			v, _, _ = strings.Cut(v, ",")
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func cseqMethod(m Msg) string {
	if f := strings.Fields(m.Get("cseq")); len(f) == 2 {
		return f[1]
	}
	return ""
}
