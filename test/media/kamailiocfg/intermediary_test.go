//go:build g0a && linux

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
	"maps"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// phoneVia puts under a request's Via another one, which a proxy in front
// of the phone that sent it would leave.
func phoneVia(req string) string {
	return strings.Replace(req, "Max-Forwards: ", "Via: SIP/2.0/UDP 192.0.2.7:5060;branch=z9hG4bK-phone\r\nMax-Forwards: ", 1)
}

// proxyRoute is the Record-Route of a proxy in front of the callee.
const proxyRoute = "\r\nRecord-Route: <sip:192.0.2.8;lr>"

// wantIntermediary fails unless Kamailio logged one line for side of call.
func (k *g2) wantIntermediary(side, call string) {
	k.t.Helper()
	const kind = "G4-UNDECLARED-INTERMEDIARY"
	if err := g0a.WaitLog(k.t.Context(), k.rt, k.name, kind+" side="+side, 10*time.Second); err != nil {
		k.t.Error(err)
	}
	if n := strings.Count(k.settledLog(kind), "ci="+call+"\n"); n != 1 {
		k.t.Errorf("%d %s lines for %s, want one", n, kind, call)
	}
}

// wantItems fails unless rec has the items of with and none of without.
func wantItems(t *testing.T, rec map[string]string, with, without []string) {
	t.Helper()
	for _, item := range with {
		if rec[item] == "" {
			t.Errorf("record %v has no %s", rec, item)
		}
	}
	for _, item := range without {
		if rec[item] != "" {
			t.Errorf("record %v has %s", rec, item)
		}
	}
}

// Neither a BYE nor a reply to one counts from a caller whose INVITE came
// through a proxy, or whose BYE alone shows one; the callee's still do.
func TestG2CallerIntermediary(t *testing.T) {
	const id = "caller-proxy"
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u, caller := newUA(t, "callee", answerSDP), newUA(t, "", "")
	caller.send(k, phoneVia(inviteRequest(caller.addr, id, "callee@"+u.addr, offer)))
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: id, u: u, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	u.next(t, "ACK")
	k.recordWith(id, "ak", "cm")
	u.send(k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
	caller.next(t, "BYE")
	u.next(t, "SIP/2.0 200")
	c.cseq++
	c.post(c.in("BYE", caller.addr, ""))
	u.next(t, "BYE")
	caller.next(t, "SIP/2.0 200")
	wantItems(t, k.recordWith(id, "eb", "er"), []string{"cm", "eb", "er"}, []string{"cb", "cr", "em"})
	k.wantIntermediary("c", id)

	c = k.dialFrom(caller, "caller-bye-proxy", u)
	c.ack()
	u.next(t, "ACK")
	wantItems(t, k.recordWith(c.id, "ak"), []string{"ak"}, []string{"cm"})
	c.cseq++
	c.post(phoneVia(c.in("BYE", caller.addr, "")))
	caller.next(t, "SIP/2.0 200")
	calleeBye(t, c, caller, "200")
	wantItems(t, k.recordWith(c.id, "eb", "er"), []string{"cm", "eb", "er"}, []string{"cb", "cr", "em"})
	k.wantIntermediary("c", c.id)
}

// The same for a callee whose 200 has another proxy's Record-Route, and for
// one that only its BYE's second Via shows.
func TestG2CalleeIntermediary(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	dial := func(id, status string) (*call, *ua, *rawUA) {
		t.Helper()
		caller, callee := newUA(t, "", ""), newRawUA(t)
		caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
		callee.reply(callee.next(t, "INVITE "), status, answerSDP)
		resp := caller.next(t, "SIP/2.0 200")
		routes := recordRoute.FindAllSubmatch(resp, -1)
		c := &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c,
			route: string(routes[len(routes)-1][1]), cseq: 1}
		c.ack()
		callee.next(t, "ACK ")
		return c, caller, callee
	}
	calleeBye := func(c *call, caller *ua) string {
		return strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1)
	}

	c, caller, callee := dial("callee-proxy", "200 OK"+proxyRoute)
	c.cseq++
	c.post(c.in("BYE", caller.addr, ""))
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	caller.next(t, "SIP/2.0 200")
	c.u.send(k, calleeBye(c, caller))
	callee.next(t, "SIP/2.0 200")
	wantItems(t, k.recordWith(c.id, "cb", "cr"), []string{"em", "cb", "cr"}, []string{"eb", "er", "cm"})
	k.wantIntermediary("e", c.id)

	c, caller, callee = dial("callee-bye-proxy", "200 OK")
	c.u.send(k, phoneVia(calleeBye(c, caller)))
	callee.next(t, "SIP/2.0 200")
	wantItems(t, k.recordWith(c.id, "em", "cr"), []string{"em", "cr"}, []string{"eb"})
	k.wantIntermediary("e", c.id)
}

// A final failure is no evidence either once a 180 showed the proxy, and
// the call's delete is recorded all the same.
func TestG2FailureBehindIntermediary(t *testing.T) {
	const id = "failure-proxy"
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "180 Ringing"+proxyRoute, "")
	caller.next(t, "SIP/2.0 180")
	callee.reply(inv, "486 Busy Here", "")
	caller.next(t, "SIP/2.0 486")
	wantItems(t, k.recordWith(id, "em"), []string{"em", "tt"}, []string{"ee"})
	wantDelete(t, k.deletes(), id, 1)
	k.wantIntermediary("e", id)
}

// A callee has one To tag, so another one in any of its replies shows a
// proxy, and a final failure after it is no evidence, whatever its tag. A
// tag repeated, a reply without one, or a 100, whenever it comes, shows
// nothing.
func TestG2FailureAfterOtherTag(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	open := 0
	for _, c := range []struct {
		id, tag string
		rings   []string
		open    int
	}{
		{id: "tag-same", tag: "a", rings: []string{"", "a", "a"}},
		{id: "tag-first", tag: "a", rings: []string{"a", "b"}, open: 1},
		{id: "tag-second", tag: "b", rings: []string{"a", "b"}, open: 1},
		{id: "tag-failure", tag: "b", rings: []string{"a"}, open: 1},
	} {
		caller, callee := newUA(t, "", ""), newRawUA(t)
		caller.send(k, inviteRequest(caller.addr, c.id, "callee@"+callee.addr, offer))
		inv := callee.next(t, "INVITE ")
		callee.replyAs(inv, "trying", "100 Trying", "")
		for _, tag := range c.rings {
			callee.replyAs(inv, tag, "180 Ringing", "")
			caller.next(t, "SIP/2.0 180")
		}
		callee.replyAs(inv, c.tag, "486 Busy Here", "")
		caller.next(t, "SIP/2.0 486")
		if c.open == 0 {
			k.settled(c.id)
			if !eventually(func() bool {
				callee.replyAs(inv, "trying", "100 Trying", "")
				return k.logLines("G2-DROP reply-no-transaction rs=100 src=udp:"+callee.addr) != ""
			}) {
				t.Fatal("Kamailio did not drop a late 100")
			}
		} else {
			wantItems(t, k.recordWith(c.id, "em"), []string{"em", "tt"}, []string{"ee"})
			k.wantIntermediary("e", c.id)
		}
		open += c.open
		k.wantOpen(open)
	}
}

// wantOpen fails unless evo counts n calls within 10 s.
func (k *g2) wantOpen(n int) {
	k.t.Helper()
	var open string
	if !eventually(func() bool { open, _, _ = k.tuple(); return open == strconv.Itoa(n) }) {
		k.t.Errorf("evo is %s, want %d", open, n)
	}
}

// ringLate sends 180s to inv, whose call has failed, with the header lines
// of head and under tag until Kamailio has dropped n of them from u. An
// earlier call's 180s from u do not count.
func (k *g2) ringLate(u *rawUA, inv rawMsg, tag, head string, n int) {
	k.t.Helper()
	line := "G2-DROP reply-no-transaction rs=180 src=udp:" + u.addr + "\n"
	before := strings.Count(k.settledLog(line), line)
	if !eventually(func() bool {
		u.replyAs(inv, tag, "180 Ringing"+head, "")
		return strings.Count(k.logLines(line), line) >= before+n
	}) {
		k.t.Fatalf("Kamailio did not drop %d late 180s of %s", n, u.addr)
	}
}

// A 180 that comes after the final failure takes its evidence back, once,
// when the callee sent it and it shows a proxy or has another To tag.
func TestG2RingingAfterFailure(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	open := 0
	for _, c := range []struct {
		id, tag, head string
		elsewhere     bool
		back          int
	}{
		{id: "late-plain", tag: "callee"},
		{id: "late-no-tag"},
		{id: "late-elsewhere", tag: "other", head: proxyRoute, elsewhere: true},
		{id: "late-route", tag: "callee", head: proxyRoute, back: 1},
		{id: "late-tag", tag: "other", back: 1},
	} {
		caller, callee := newUA(t, "", ""), newRawUA(t)
		caller.send(k, inviteRequest(caller.addr, c.id, "callee@"+callee.addr, offer))
		inv := callee.next(t, "INVITE ")
		callee.reply(inv, "486 Busy Here", "")
		caller.next(t, "SIP/2.0 486")
		k.settled(c.id)
		k.wantOpen(open)
		from := callee
		if c.elsewhere {
			from = newRawUA(t)
		}
		k.ringLate(from, inv, c.tag, c.head, 2)
		open += c.back
		if got, _, _ := k.tuple(); got != strconv.Itoa(open) {
			t.Errorf("%s: evo is %s after the late 180s, want %d", c.id, got, open)
		}
		if n := strings.Count(k.settledLog("G4-UNDECLARED-INTERMEDIARY side=e"), "ci="+c.id+"\n"); n != c.back {
			t.Errorf("%s: %d log lines, want %d", c.id, n, c.back)
		}
	}
}

// A callee known by its IP alone may send the late 180 from another port.
func TestG2RingingAfterFailureIPOnly(t *testing.T) {
	const id = "late-ip"
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, uaList+"2 127.0.0.2 32 0\n", b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	ip2 := net.IPv4(127, 0, 0, 2)
	caller, callee, other := newUA(t, "", ""), newRawUAOn(t, ip2), newRawUAOn(t, ip2)
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "486 Busy Here", "")
	caller.next(t, "SIP/2.0 486")
	k.settled(id)
	k.ringLate(other, inv, "callee", proxyRoute, 1)
	k.wantOpen(1)
}

// The late 180 of a failed INVITE counts for that INVITE's set, also once
// the Call-ID's next one, which goes to another set, has failed too.
func TestG2RingingAfterRetry(t *testing.T) {
	const id = "late-retry"
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1)+b.sock(2))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	req := inviteRequest(caller.addr, id, "callee@"+callee.addr, offer)
	caller.send(k, req)
	inv := callee.next(t, "INVITE ")
	want := map[string]string{"1:claim-1:ep-1": "0", "2:claim-2:ep-2": "0"}
	for tuple, n := range k.dump("evo") {
		if n == "1" {
			want[tuple] = "1"
		}
	}
	callee.reply(inv, "407 Proxy Authentication Required", "")
	caller.next(t, "SIP/2.0 407")
	k.settled(id)
	caller.send(k, strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-again-", "tag=f-", "tag=g-", "CSeq: 1 ", "CSeq: 2 ").Replace(req))
	callee.reply(callee.next(t, "INVITE "), "486 Busy Here", "")
	caller.next(t, "SIP/2.0 486")
	k.settled(id)
	k.ringLate(callee, inv, "callee", proxyRoute, 1)
	if got := k.dump("evo"); !maps.Equal(got, want) {
		t.Errorf("evo is %v, want %v", got, want)
	}
}

// In a forked call a late 180 of either callee takes the evidence back when
// it shows a proxy or has another To tag than that callee's failure.
func TestG2ForkRingingAfterFailure(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "first-plain")
	open := 0
	for i, c := range []struct {
		id, tag, head string
		late          *rawUA
		back          int
	}{
		{id: "first-plain", late: first, tag: "first"},
		{id: "first-route", late: first, tag: "first", head: proxyRoute, back: 1},
		{id: "first-tag", late: first, tag: "second", back: 1},
		{id: "second-plain", late: second, tag: "second"},
		{id: "second-route", late: second, tag: "second", head: proxyRoute, back: 1},
		{id: "second-tag", late: second, tag: "first", back: 1},
	} {
		if i > 0 {
			caller = newUA(t, "", "")
			caller.send(k, inviteRequest(caller.addr, c.id, "callee@"+first.addr, offer))
		}
		x, y := first.next(t, "INVITE "), second.next(t, "INVITE ")
		first.reply(x, "408 Request Timeout", "")
		first.next(t, "ACK ")
		second.reply(y, "486 Busy Here", "")
		finalFailure(t, caller)
		k.settled(c.id)
		k.wantOpen(open)
		k.ringLate(c.late, map[*rawUA]rawMsg{first: x, second: y}[c.late], c.tag, c.head, 2)
		open += c.back
		if got, _, _ := k.tuple(); got != strconv.Itoa(open) {
			t.Errorf("%s: evo is %s after the late 180s, want %d", c.id, got, open)
		}
	}
}

// A callee that failed first and then rings under another To tag, while the
// other callee is still to answer, shows a proxy. A copy of its failure does
// not.
func TestG2ForkRingingBetweenFailures(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "fork-copy")
	fail := func(ring func(inv rawMsg)) {
		t.Helper()
		x, y := first.next(t, "INVITE "), second.next(t, "INVITE ")
		for range 2 {
			first.reply(x, "408 Request Timeout", "")
			first.next(t, "ACK ")
		}
		ring(x)
		second.reply(y, "486 Busy Here", "")
		finalFailure(t, caller)
	}
	fail(func(rawMsg) {})
	k.settled("fork-copy")
	k.wantOpen(0)

	caller = newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "fork-ring", "callee@"+first.addr, offer))
	fail(func(inv rawMsg) {
		first.replyAs(inv, "other", "180 Ringing", "")
		k.wantIntermediary("e", "fork-ring")
	})
	wantItems(t, k.recordWith("fork-ring", "tt"), []string{"em", "tt"}, []string{"ee"})
	k.wantOpen(1)
}

// So does a callee that changes its To tag before its failure, whichever
// callee it is and whichever fails last.
func TestG2ForkTagBeforeFailure(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "fork-one-tag")
	open := 0
	for _, c := range []struct {
		id             string
		ring           *rawUA
		firstFailsLast bool
	}{
		{id: "fork-one-tag"},
		{id: "fork-first-tag", ring: first},
		{id: "fork-second-tag", ring: second},
		{id: "fork-first-last", ring: first, firstFailsLast: true},
		{id: "fork-second-first", ring: second, firstFailsLast: true},
	} {
		if c.id != "fork-one-tag" {
			caller = newUA(t, "", "")
			caller.send(k, inviteRequest(caller.addr, c.id, "callee@"+first.addr, offer))
		}
		inv := map[*rawUA]rawMsg{first: first.next(t, "INVITE "), second: second.next(t, "INVITE ")}
		for u, m := range inv {
			u.replyAs(m, "trying", "100 Trying", "")
			tag := u.tag
			if u == c.ring {
				tag = "other"
			}
			u.replyAs(m, tag, "180 Ringing", "")
			caller.next(t, "SIP/2.0 180")
		}
		x, y := first, second
		if c.firstFailsLast {
			x, y = second, first
		}
		x.reply(inv[x], "408 Request Timeout", "")
		x.next(t, "ACK ")
		y.reply(inv[y], "486 Busy Here", "")
		finalFailure(t, caller)
		if c.ring == nil {
			k.settled(c.id)
		} else {
			wantItems(t, k.recordWith(c.id, "tt"), []string{"em", "tt"}, []string{"ee"})
			k.wantIntermediary("e", c.id)
			open++
		}
		k.wantOpen(open)
	}
}

// The callee that failed first may be known by its IP alone too.
func TestG2ForkRingingAfterFailureIPOnly(t *testing.T) {
	const id = "fork-late-ip"
	b := newNGBackend(t, false)
	k := startCfg(t, forkCfg, uaList+"2 127.0.0.2 32 0\n", b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	ip2 := net.IPv4(127, 0, 0, 2)
	caller, first, other, second := newUA(t, "", ""), newRawUAOn(t, ip2), newRawUAOn(t, ip2), newRawUA(t)
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+first.addr, offer))
	x, y := first.next(t, "INVITE "), second.next(t, "INVITE ")
	first.reply(x, "408 Request Timeout", "")
	first.next(t, "ACK ")
	second.reply(y, "486 Busy Here", "")
	finalFailure(t, caller)
	k.settled(id)
	k.ringLate(other, x, "callee", proxyRoute, 1)
	k.wantOpen(1)
}

// When both callees of a forked call fail, that is evidence only if
// neither showed a proxy.
func TestG2ForkFailureBehindIntermediary(t *testing.T) {
	k, _, caller, first, second := forkCall(t, "fork-plain")
	fail := func(firstRing, secondRing string) {
		t.Helper()
		a, b := first.next(t, "INVITE "), second.next(t, "INVITE ")
		first.reply(a, "180 Ringing"+firstRing, "")
		second.reply(b, "180 Ringing"+secondRing, "")
		first.reply(a, "408 Request Timeout", "")
		first.next(t, "ACK ")
		second.reply(b, "486 Busy Here", "")
		finalFailure(t, caller)
	}
	fail("", "")
	k.settled("fork-plain")
	open := 0
	for id, ring := range map[string][2]string{"fork-both": {proxyRoute, proxyRoute}, "fork-first": {proxyRoute, ""}, "fork-second": {"", proxyRoute}} {
		caller = newUA(t, "", "")
		caller.send(k, inviteRequest(caller.addr, id, "callee@"+first.addr, offer))
		fail(ring[0], ring[1])
		k.wantIntermediary("e", id)
		open++
		k.wantOpen(open)
	}
}

// proxyList makes 127.0.0.2 a declared proxy.
const proxyList = uaList + "1 127.0.0.2 32 0 proxy\n"

// startProxy starts g2.cfg with WITH_INTERMEDIARIES and proxyList.
func startProxy(t *testing.T) *g2 {
	t.Helper()
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_INTERMEDIARIES\n"), kamailio.G2...), proxyList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	return k
}

// dialBehind makes call id from a caller behind the proxy at 127.0.0.2,
// which answers a BYE with status bye, to a callee.
func dialBehind(t *testing.T, k *g2, id string, bye int32) (*call, *ua) {
	t.Helper()
	u, caller := newUA(t, "callee", answerSDP), newUAOn(t, net.IPv4(127, 0, 0, 2), "", "")
	caller.bye.Store(bye)
	caller.send(k, phoneVia(inviteRequest(caller.addr, id, "callee@"+u.addr, offer)))
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: id, u: u, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	u.next(t, "ACK")
	k.recordWith(id, "ak")
	return c, caller
}

// calleeBye sends the callee's BYE and waits for its reply, which caller's
// side gave.
func calleeBye(t *testing.T, c *call, caller *ua, status string) {
	t.Helper()
	c.u.send(c.k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
	c.u.next(t, "SIP/2.0 "+status)
}

// A declared proxy's 200 to a BYE and a BYE it relays are the caller's
// evidence. Its 481 is not, and a BYE whose last Via is its own marks the
// side.
func TestG2ProxyCaller(t *testing.T) {
	k := startProxy(t)
	c, caller := dialBehind(t, k, "proxy-200", 200)
	calleeBye(t, c, caller, "200")
	k.settled(c.id)

	c, caller = dialBehind(t, k, "proxy-481", 481)
	calleeBye(t, c, caller, "481")
	wantItems(t, k.recordWith(c.id, "eb"), []string{"eb"}, []string{"cr", "cx", "cm"})
	c.cseq++
	c.post(phoneVia(c.in("BYE", caller.addr, "")))
	caller.next(t, "SIP/2.0 200")
	k.settled(c.id)

	for id, vias := range map[string]func(string) string{
		"proxy-own-bye":  func(bye string) string { return bye },
		"proxy-last-via": func(bye string) string { return strings.Replace(phoneVia(bye), "192.0.2.7", "127.0.0.2", 1) },
	} {
		c, caller = dialBehind(t, k, id, 200)
		c.cseq++
		c.post(vias(c.in("BYE", caller.addr, "")))
		caller.next(t, "SIP/2.0 200")
		wantItems(t, k.recordWith(id, "cm", "er"), []string{"cm", "er"}, []string{"cb"})
		k.wantIntermediary("c", id)
	}
}

// A declared proxy in front of the callee may add its Record-Route: its 200
// to a BYE counts, and a final failure, maybe its own, does not.
func TestG2ProxyCallee(t *testing.T) {
	k := startProxy(t)
	caller, callee := newUA(t, "", ""), newRawUAOn(t, net.IPv4(127, 0, 0, 2))
	invite := func(id, status, sdp string) []byte {
		t.Helper()
		caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
		callee.reply(callee.next(t, "INVITE "), status+proxyRoute, sdp)
		return caller.next(t, "SIP/2.0 "+status[:3])
	}
	invite("proxy-busy", "486 Busy Here", "")
	wantItems(t, k.recordWith("proxy-busy", "tt"), []string{"em", "tt"}, []string{"ee"})

	const id = "proxy-callee"
	routes := recordRoute.FindAllSubmatch(invite(id, "200 OK", answerSDP), -1)
	c := &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c,
		route: string(routes[len(routes)-1][1]), cseq: 1}
	c.ack()
	callee.next(t, "ACK ")
	c.cseq++
	c.post(c.in("BYE", caller.addr, ""))
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	caller.next(t, "SIP/2.0 200")
	k.settled(id)
}

// A declared proxy sends a call to one user agent, so another To tag from it
// takes its side's evidence away too.
func TestG2ProxyCalleeTags(t *testing.T) {
	const id = "proxy-tags"
	k := startProxy(t)
	caller, callee := newUA(t, "", ""), newRawUAOn(t, net.IPv4(127, 0, 0, 2))
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	for _, tag := range []string{"callee", "other"} {
		callee.replyAs(inv, tag, "180 Ringing", "")
		caller.next(t, "SIP/2.0 180")
	}
	callee.reply(inv, "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	callee.next(t, "ACK ")
	c.cseq++
	c.post(c.in("BYE", caller.addr, ""))
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	caller.next(t, "SIP/2.0 200")
	wantItems(t, k.recordWith(id, "em", "cb"), []string{"em", "cb"}, []string{"er"})
	k.wantIntermediary("e", id)
}

// In a forked call the proxy's failure is no evidence either, though the
// other callee's is the last one.
func TestG2ForkProxyFailure(t *testing.T) {
	const id = "fork-proxy"
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_INTERMEDIARIES\n"), forkCfg...), proxyList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	first, second, caller := newRawUAOn(t, net.IPv4(127, 0, 0, 2)), newRawUA(t), newUA(t, "", "")
	k.kamcmd("htable.sets", "fork", "s:sip:callee@"+first.addr, "s:sip:callee@"+second.addr)
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+first.addr, offer))
	first.reply(first.next(t, "INVITE "), "408 Request Timeout", "")
	first.next(t, "ACK ")
	second.reply(second.next(t, "INVITE "), "486 Busy Here", "")
	finalFailure(t, caller)
	wantItems(t, k.recordWith(id, "tt"), []string{"em", "tt"}, []string{"ee"})
}

// Without WITH_INTERMEDIARIES the tag is not read.
func TestG2ProxyTagUnread(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, proxyList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	c, caller := dialBehind(t, k, "proxy-off", 200)
	calleeBye(t, c, caller, "200")
	wantItems(t, k.recordWith(c.id, "cm", "eb"), []string{"cm", "eb"}, []string{"cr"})
	k.wantIntermediary("c", c.id)
}
