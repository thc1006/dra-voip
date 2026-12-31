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
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

var contactURI = regexp.MustCompile(`(?m)^Contact: <([^>]+)>\r$`)

// natCaller makes call id from caller to u as a UA behind a NAT: its Via and
// Contact name 192.0.2.10:5060, with more after the Contact's port. It
// acknowledges the 2xx and returns the call and the Contact u got.
func natCaller(t *testing.T, k *g2, id string, caller, u *ua, more string) (*call, string) {
	t.Helper()
	caller.send(k, strings.NewReplacer("Via: SIP/2.0/UDP "+caller.addr+";", "Via: SIP/2.0/UDP 192.0.2.10:5060;rport;",
		"Contact: <sip:caller@"+caller.addr+">", "Contact: <sip:caller@192.0.2.10:5060"+more+">").Replace(
		inviteRequest(caller.addr, id, "callee@"+u.addr, offer)))
	inv := u.next(t, "INVITE")
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: id, u: u, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	u.next(t, "ACK")
	return c, string(contactURI.FindSubmatch(inv)[1])
}

// natCallee makes call id from caller to callee, which answers from behind
// a NAT: the Contact of its 2xx is 10.255.255.1:5060. It acknowledges the
// 2xx and returns the call, at the CSeq of its BYE, and the Contact the
// caller got.
func natCallee(t *testing.T, k *g2, id string, caller *ua, callee *rawUA) (*call, string) {
	t.Helper()
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	nat := *callee
	nat.addr = "10.255.255.1:5060"
	nat.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	callee.next(t, "ACK ")
	c.cseq++
	return c, string(contactURI.FindSubmatch(resp)[1])
}

// With WITH_NAT_ALIAS, a side behind a NAT gets Kamailio's alias of where
// it sent from, the last one, so BYEs to it go there; a 481 from there is
// no evidence, since another device may have that port once the binding
// expired.
func TestG2NatAlias(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_NAT_ALIAS\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u, s, p := newUA(t, "callee", answerSDP), newUA(t, "", ""), newUA(t, "", "")
	toCaller := func(c *call, uri string) string {
		return strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", uri, 1)
	}

	c, uri := natCaller(t, k, "nat-caller", s, u, "")
	if alias := ";alias=" + strings.Replace(s.addr, ":", "~", 1) + "~1"; !strings.HasSuffix(uri, alias) || k.record("nat-caller")["caal"] != "1" {
		t.Errorf("Contact at the callee %q, record %v; want the alias %s and caal 1", uri, k.record("nat-caller"), alias)
	}
	u.send(k, toCaller(c, uri))
	s.next(t, "BYE")
	k.settled("nat-caller")

	natCaller(t, k, "nat-rpc", s, u, "")
	k.endDialog("nat-rpc")
	s.next(t, "BYE")
	k.settled("nat-rpc")

	c, uri = natCaller(t, k, "nat-own-alias", s, u, ";alias="+strings.Replace(p.addr, ":", "~", 1)+"~1")
	u.send(k, toCaller(c, uri))
	s.next(t, "BYE")
	k.settled("nat-own-alias")
	if len(p.got) != 0 {
		t.Errorf("the address of the caller's own alias got\n%s", <-p.got)
	}

	// A device that took over the port answers 481 from the same address.
	stale := newUA(t, "", "")
	c, uri = natCaller(t, k, "nat-stale-caller", stale, u, "")
	stale.bye.Store(481)
	u.send(k, toCaller(c, uri))
	stale.next(t, "BYE")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-ALIAS-481 side=c ci=nat-stale-caller", 10*time.Second); err != nil {
		t.Error(err)
	}
	if rec := k.record("nat-stale-caller"); rec["cr"] != "" || rec["eb"] == "" {
		t.Errorf("record after a 481 from the caller's stale alias: %v, want eb and no cr", rec)
	}

	callee := newRawUA(t)
	c, uri = natCallee(t, k, "nat-callee", newUA(t, "", ""), callee)
	if rec := k.record("nat-callee"); !strings.Contains(uri, ";alias=") || rec["eaal"] != "1" {
		t.Errorf("Contact at the caller %q, record %v; want an alias and eaal 1", uri, rec)
	}
	c.post(strings.Replace(c.in("BYE", "127.0.0.1:9", ""), "BYE sip:callee@"+callee.addr, "BYE "+uri, 1))
	callee.reply(callee.next(t, "BYE "), "200 OK", "")
	k.settled("nat-callee")

	callee = newRawUA(t)
	c, uri = natCallee(t, k, "nat-stale-callee", newUA(t, "", ""), callee)
	c.post(strings.Replace(c.in("BYE", "127.0.0.1:9", ""), "BYE sip:callee@"+callee.addr, "BYE "+uri, 1))
	callee.reply(callee.next(t, "BYE "), "481 Call/Transaction Does Not Exist", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-ALIAS-481 side=e ci=nat-stale-callee", 10*time.Second); err != nil {
		t.Error(err)
	}
	if rec := k.record("nat-stale-callee"); rec["er"] != "" || rec["cb"] == "" {
		t.Errorf("record after a 481 from the callee's stale alias: %v, want cb and no er", rec)
	}
}

// Without WITH_NAT_ALIAS, a caller behind a NAT gets no alias.
func TestG2NatAliasOff(t *testing.T) {
	b := newNGBackend(t, false)
	u, s := newUA(t, "callee", answerSDP), newUA(t, "", "")
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	if _, uri := natCaller(t, k, "nat-off", s, u, ""); strings.Contains(uri, "alias") || k.record("nat-off")["caal"] != "" {
		t.Errorf("without WITH_NAT_ALIAS: Contact at the callee %q, record %v; want neither alias nor caal", uri, k.record("nat-off"))
	}
}

// Kamailio restarted without WITH_NAT_ALIAS no longer reads the alias in
// the Contact the callee got: the callee's BYE goes to the Contact's own
// address, which behind a NAT is the caller's private one.
func TestG2NatAliasRestartOff(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_NAT_ALIAS\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	// p stands for the caller's private address.
	u, s, p := newUA(t, "callee", answerSDP), newUA(t, "", ""), newUA(t, "", "")
	c, uri := natCaller(t, k, "nat-restart", s, u, "")
	k.restartWithout("WITH_NAT_ALIAS")
	u.send(k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", strings.Replace(uri, "192.0.2.10:5060", p.addr, 1), 1))
	p.next(t, "BYE")
	if len(s.got) != 0 {
		t.Errorf("the caller's alias got\n%s", <-s.got)
	}
}

// A caller behind a NAT whose re-INVITE moves its Contact gets its alias
// there too, before the dialog module keeps the new Contact, so a BYE of
// the callee or of the dialog module still reaches it. A callee whose
// re-INVITE comes from behind a NAT gets the callee's mark, so a 481 from
// its stale port is no evidence. A caller whose 2xx to the callee's
// re-INVITE comes from behind a NAT gets the caller's mark and its alias.
func TestG2NatAliasReinvite(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_NAT_ALIAS\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u, s := newUA(t, "callee", answerSDP), newUA(t, "", "")
	u.re.Store(200)
	for _, id := range []string{"nat-reinvite-bye", "nat-reinvite-rpc"} {
		c, _ := natCaller(t, k, id, s, u, "")
		c.cseq++
		s.send(k, strings.Replace(c.in("INVITE", "192.0.2.11:5070", hold), "192.0.2.11:5070;branch", "192.0.2.11:5070;rport;branch", 1))
		uri := string(contactURI.FindSubmatch(u.next(t, "INVITE"))[1])
		s.next(t, "SIP/2.0 200")
		c.ack()
		u.next(t, "ACK")
		if id == "nat-reinvite-bye" {
			u.send(k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", uri, 1))
		} else {
			k.endDialog(id)
		}
		s.next(t, "BYE")
		k.settled(id)
	}

	caller, callee, id := newUA(t, "", offer), newRawUA(t), "nat-reinvite-callee"
	caller.re.Store(200)
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	callee.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
	resp := caller.next(t, "SIP/2.0 200")
	c := &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c,
		route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
	c.ack()
	callee.next(t, "ACK ")
	moved := strings.NewReplacer("sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr,
		"Contact: <sip:callee@"+callee.addr, "Contact: <sip:callee@10.255.255.1:5060")
	c.u.send(k, moved.Replace(c.fromCallee(held)))
	uri := string(contactURI.FindSubmatch(caller.next(t, "INVITE"))[1])
	callee.next(t, "SIP/2.0 200")
	c.u.send(k, strings.NewReplacer("INVITE sip:", "ACK sip:", "1 INVITE", "1 ACK", ";branch=z9hG4bK-", ";branch=z9hG4bK-ack-").Replace(moved.Replace(c.fromCallee(""))))
	caller.next(t, "ACK")
	if rec := k.record(id); rec["eaal"] != "1" || rec["caal"] != "" {
		t.Errorf("record after the callee's re-INVITE from behind a NAT: %v, want eaal 1 and no caal", rec)
	}
	// A device that took over the callee's port answers 481 from there.
	c.cseq++
	c.post(strings.Replace(c.in("BYE", "127.0.0.1:9", ""), "BYE sip:callee@"+callee.addr, "BYE "+uri, 1))
	callee.reply(callee.next(t, "BYE "), "481 Call/Transaction Does Not Exist", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-ALIAS-481 side=e ci="+id, 10*time.Second); err != nil {
		t.Error(err)
	}

	nc, ne := newRawUA(t), newRawUA(t)
	c = &call{k: k, id: "nat-reinvite-reply", u: &ua{c: ne.c, addr: ne.addr, tag: "callee"}, from: nc.c, cseq: 1}
	c.post(inviteRequest(nc.addr, c.id, "callee@"+ne.addr, offer))
	ne.reply(ne.next(t, "INVITE "), "200 OK", answerSDP)
	c.route = string(recordRoute.FindSubmatch(nc.next(t, "SIP/2.0 200").b)[1])
	c.ack()
	ne.next(t, "ACK ")
	c.u.send(k, strings.Replace(c.fromCallee(held), "sip:caller@127.0.0.1:9", "sip:caller@"+nc.addr, 1))
	// The caller answers from behind a NAT, under the To tag it gave.
	head, _, _ := strings.Cut(string(nc.next(t, "INVITE ").b), "\r\n\r\n")
	msg := "SIP/2.0 200 OK\r\n"
	for l := range strings.SplitSeq(head, "\r\n") {
		switch name, _, _ := strings.Cut(l, ":"); strings.ToLower(name) {
		case "via", "record-route", "from", "to", "call-id", "cseq":
			msg += l + "\r\n"
		}
	}
	c.post(msg + "Contact: <sip:caller@10.255.255.2:5060>\r\nContent-Type: application/sdp\r\n" +
		"Content-Length: " + strconv.Itoa(len(offer)) + "\r\n\r\n" + offer)
	uri = string(contactURI.FindSubmatch(ne.next(t, "SIP/2.0 200").b)[1])
	if rec := k.record(c.id); !strings.Contains(uri, ";alias=") || rec["caal"] != "1" || rec["eaal"] != "" {
		t.Errorf("caller's 200 to the callee's re-INVITE from behind a NAT: Contact at the callee %q, record %v; want an alias, caal 1 and no eaal", uri, rec)
	}
}

// With WITH_NAT_ALIAS, the Contact of a caller or callee behind a NAT has an
// alias in the dialog row: one of 225 characters, the limit, is answered with
// its row; one of 240, which the alias would take past 255, gets 500.
func TestG2NatAliasLongContact(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_NAT_ALIAS\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	const host = "@192.0.2.10:5060"
	for _, n := range []int{225, 240} {
		id := fmt.Sprintf("nat-long-%d", n)
		caller := newUA(t, "", "")
		caller.send(k, strings.NewReplacer("Via: SIP/2.0/UDP "+caller.addr+";", "Via: SIP/2.0/UDP 192.0.2.10:5060;rport;",
			"Contact: <sip:caller@"+caller.addr+">", "Contact: <sip:"+strings.Repeat("c", n-len("sip:"+host))+host+">").Replace(
			inviteRequest(caller.addr, id, "callee@"+u.addr, offer)))
		if n > 225 {
			caller.next(t, "SIP/2.0 500")
			continue
		}
		caller.next(t, "SIP/2.0 200")
		if rows := k.psql("kamailio", "SELECT count(*) FROM dialog WHERE callid = '"+id+"'"); rows != "1" {
			t.Errorf("a Contact of %d: %s rows, want 1", n, rows)
		}
	}
	const inner = "@10.0.0.9:5060"
	for _, n := range []int{225, 240} {
		id := fmt.Sprintf("nat-long-callee-%d", n)
		callee, caller := newRawUA(t), newUA(t, "", "")
		callee.contact = "sip:" + strings.Repeat("c", n-len("sip:"+inner)) + inner
		caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
		callee.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
		if n > 225 {
			caller.next(t, "SIP/2.0 500")
			continue
		}
		caller.next(t, "SIP/2.0 200")
		if got := k.psql("kamailio", "SELECT callee_contact FROM dialog WHERE callid = '"+id+"'"); !strings.HasPrefix(got, callee.contact+";alias=") {
			t.Errorf("a callee's Contact of %d: the row has %q, want it with an alias", n, got)
		}
	}
}
