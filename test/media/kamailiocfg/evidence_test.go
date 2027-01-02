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
	"bytes"
	"cmp"
	"crypto/md5"
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// record returns the items of the termination evidence record of call.
func (k *g2) record(call string) map[string]string {
	k.t.Helper()
	h := fmt.Sprintf("%x:", md5.Sum([]byte(call)))
	got := map[string]string{}
	for _, e := range rpcStructs(k.kamcmd("htable.dump", "evd")) {
		if item, ok := strings.CutPrefix(e["name"], h); ok {
			got[item] = e["value"]
		}
	}
	return got
}

// A call's record is written before its INVITE goes out, once the call is
// counted for its set, Claim UID and epoch, and without the items an older
// record of the Call-ID left. Another initial INVITE with the same Call-ID
// gets 400 and no offer.
func TestG2CallRecord(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("htable.sets", "evd", fmt.Sprintf("s:%x:cb", md5.Sum([]byte("record-call"))), "s:1")
	callee, _ := newCallee(t, "", 180)
	k.untilEarly = true
	k.invite("record-call", "callee@"+callee)
	k.untilEarly = false
	recv(t, b.got, "offer")
	got := k.record("record-call")
	// What the callee's 180 proves is recorded apart.
	delete(got, "tt")
	want := map[string]string{"ft": "f-record-call", "cs": "1", "ea": "udp:" + callee}
	if ca := got["ca"]; strings.HasPrefix(ca, "udp:127.0.0.1:") {
		want["ca"] = ca
	}
	// The dialog's hash entry and id.
	if dh := got["dh"]; regexp.MustCompile(`^[0-9]+:[0-9]+$`).MatchString(dh) {
		want["dh"] = dh
	}
	// Set, Claim UID, epoch, a nonce of time and process, and the Call-ID.
	if ep := got["ep"]; regexp.MustCompile(`^1:claim-1:ep-1:[0-9]+\.[0-9]+:record-call$`).MatchString(ep) {
		want["ep"] = ep
	}
	// The INVITE's Via branch without tm's branch number.
	if vb := got["vb"]; regexp.MustCompile(`^z9hG4bK[0-9a-f]+\.[0-9a-f]+$`).MatchString(vb) {
		want["vb"] = vb
	}
	if !maps.Equal(got, want) {
		t.Errorf("record of the call: %v, want %v, the caller's udp:127.0.0.1 address as ca, an ep with a nonce and a vb", got, want)
	}

	_, m := k.request("INVITE again", func(me string) string {
		return strings.Replace(inviteRequest(me, "record-call", "callee@"+callee, offer), "z9hG4bK-record-call", "z9hG4bK-again", 1)
	})
	if m.Status != 400 {
		t.Errorf("second INVITE of the Call-ID: final response %d, want 400", m.Status)
	}
	if len(b.got) != 0 {
		t.Errorf("the second INVITE got an offer:\n%s", <-b.got)
	}
	if n := rpcStructs(k.kamcmd("htable.get", "evo", "s:1:claim-1:ep-1")); len(n) != 1 || n[0]["value"] != "1" {
		t.Errorf("calls counted for set 1, claim-1 and ep-1: %v, want 1", n)
	}
}

// A call that cannot be counted, as its key was never created or is gone,
// gets 500 and no record, and its delete is recorded.
func TestG2NoEvidenceCounter(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("htable.delete", "evo", "s:1:claim-1:ep-1")
	callee, got := newCallee(t, "", 486)
	if _, m := k.invite("no-counter", "callee@"+callee); m.Status != 500 {
		t.Errorf("INVITE without its counter: final response %d, want 500", m.Status)
	}
	if rec := k.record("no-counter"); len(rec) != 0 {
		t.Errorf("record of a call not counted: %v, want none", rec)
	}
	if len(got) != 0 {
		t.Errorf("the callee got\n%s", <-got)
	}
	wantDelete(t, k.deletes(), "no-counter", 1)
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-NO-EVIDENCE-COUNTER set=1 ci=no-counter", 10*time.Second); err != nil {
		t.Error(err)
	}
}

// tuple returns evo's count of the open records of set 1, claim-1 and ep-1,
// and evt's times of its last call settled by a BYE and by a reply.
func (k *g2) tuple() (open, bye, reply string) {
	k.t.Helper()
	get := func(table, key string) string {
		got := rpcStructs(k.kamcmd("htable.get", table, "s:1:claim-1:ep-1"+key))
		if len(got) != 1 {
			k.t.Fatalf("htable.get %s 1:claim-1:ep-1%s: %v", table, key, got)
		}
		return got[0]["value"]
	}
	return get("evo", ""), get("evt", ":b"), get("evt", ":r")
}

// settled waits until call has no record.
func (k *g2) settled(call string) {
	k.t.Helper()
	if !eventually(func() bool { return len(k.record(call)) == 0 }) {
		k.t.Fatalf("the record of %s is still there: %v", call, k.record(call))
	}
}

// holdRecord holds the initial INVITE's route in cfg, which needs usleep,
// once it has written the call's record, until seeRecord or 2 s.
func holdRecord(cfg []byte) []byte {
	return bytes.Replace(cfg, []byte("\t# For the failure route, which sees no $var.\n"),
		[]byte("\t$var(w) = 0;\n\twhile ($shv(seen) != 1 && $var(w) < 2000) {\n\t\tusleep(\"1000\");\n\t\t$var(w) = $var(w) + 1;\n\t}\n\t# For the failure route, which sees no $var.\n"), 1)
}

// seeRecord waits for the record of call and lets the route of holdRecord
// go on.
func (k *g2) seeRecord(call string) {
	k.t.Helper()
	if !eventually(func() bool { return len(k.record(call)) != 0 }) {
		k.t.Fatalf("no record of %s", call)
	}
	k.kamcmd("pv.shvSet", "seen", "int", "1")
}

// The callee's address is where the INVITE went: through a Route header to
// another address than the R-URI's, its replies count.
func TestG2CalleeAddress(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 180)
	k.untilEarly = true
	k.request("INVITE via Route", func(me string) string {
		return strings.Replace(inviteRequest(me, "callee-address", "callee@192.0.2.1:5060", offer), "Max-Forwards: 70\r\n",
			fmt.Sprintf("Route: <sip:%s;lr>, <sip:%s;lr>\r\nMax-Forwards: 70\r\n", k.sip, callee), 1)
	})
	recv(t, got, "INVITE at the Route's address")
	if rec := k.recordWith("callee-address", "tt"); rec["ea"] != "udp:"+callee || rec["tt"] != "callee" {
		t.Errorf("record of a call routed to %s: %v, want ea udp:%s and tt callee", callee, rec, callee)
	}
}

// listLine is the UA address list's line for addr, an IPv4 address and port.
func listLine(addr string) string {
	ip, port, _ := strings.Cut(addr, ":")
	return "1 " + ip + " 32 " + port + "\n"
}

// A UA off the address list gets 403 for an INVITE, before any set is
// tried, and Kamailio logs one G2-FORBIDDEN line for it, which a run
// counts, and keeps no transaction. A test's list replaces startG2's, which would hold the caller.
func TestG2CallerAllowList(t *testing.T) {
	b := newNGBackend(t, false)
	callee, got := newCallee(t, "", 200)
	caller := newUA(t, "", "")
	k := startCfg(t, kamailio.G2, listLine(callee), b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller.send(k, inviteRequest(caller.addr, "unlisted-caller", "callee@"+callee, offer))
	caller.next(t, "SIP/2.0 403")
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
	if len(got) != 0 {
		t.Errorf("the callee got\n%s", <-got)
	}
	if s := rpcStructs(k.kamcmd("tm.stats")); len(s) != 1 || s[0]["total"] != "0" {
		t.Errorf("tm.stats after the 403: %v, want no transaction", s)
	}
	if rec := k.record("unlisted-caller"); len(rec) != 0 {
		t.Errorf("record of a call from an unlisted UA: %v, want none", rec)
	}
	want := "G2-FORBIDDEN src=udp:" + caller.addr + " ci=unlisted-caller"
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, want, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := k.settledLog("G2-FORBIDDEN"); strings.Count(got, "\n") != 1 {
		t.Errorf("G2-FORBIDDEN lines for one 403:\n%s\nwant one", got)
	}
}

// A line of the UA list with port 0 lists every port of its address.
func TestG2UAListAnyPort(t *testing.T) {
	b := newNGBackend(t, false)
	callee, got := newCallee(t, "", 180)
	caller := newUA(t, "", "")
	ip, _, _ := strings.Cut(caller.addr, ":")
	k := startCfg(t, kamailio.G2, listLine(ip+":0"), b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller.send(k, inviteRequest(caller.addr, "any-port", "callee@"+callee, offer))
	caller.next(t, "SIP/2.0 180")
	if len(got) == 0 {
		t.Error("the callee got no INVITE")
	}
}

// An initial INVITE goes out only to a listed UA other than the caller.
// Any other gets 477 from tm, and the call's record settles with its
// delete recorded.
func TestG2CalleeNotSent(t *testing.T) {
	b := newNGBackend(t, false)
	unlisted, got := newCallee(t, "", 180)
	caller := newUA(t, "", "")
	k := startCfg(t, kamailio.G2, listLine(caller.addr), b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	wantNotSent(t, k, caller, "unlisted-callee", unlisted, "G2-UNLISTED-DESTINATION")
	wantNotSent(t, k, caller, "shared-address", caller.addr, "G2-SHARED-ADDRESS")
	if len(got) != 0 {
		t.Errorf("the unlisted callee got\n%s", <-got)
	}
}

// tm sends its 477 for an INVITE it could not send only after the route,
// and the route records the call's delete before it settles the record:
// held 500 ms after it settles, the delete is there once the record is gone.
func TestG2NotSentDeleteFirst(t *testing.T) {
	cfg := bytes.Replace(holdRecord(g2WithUsleep()), []byte("\t\troute(SETTLE);\n\t\txlog(\"L_WARN\", \"G2-NOT-RELAYED"),
		[]byte("\t\troute(SETTLE);\n\t\tusleep(\"500000\");\n\t\txlog(\"L_WARN\", \"G2-NOT-RELAYED"), 1)
	b := newNGBackend(t, false)
	unlisted, _ := newCallee(t, "", 180)
	caller := newUA(t, "", "")
	k := startCfg(t, cfg, listLine(caller.addr), b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller.send(k, inviteRequest(caller.addr, "delete-first", "callee@"+unlisted, offer))
	k.seeRecord("delete-first")
	k.settled("delete-first")
	wantDelete(t, k.deletes(), "delete-first", 1)
	caller.next(t, "SIP/2.0 477")
}

// wantNotSent sends call from caller to the UA at to and checks that tm
// answers 477, that the record settles with the delete recorded, and that
// Kamailio logs why, in log.
func wantNotSent(t *testing.T, k *g2, caller *ua, call, to, log string) {
	t.Helper()
	caller.send(k, inviteRequest(caller.addr, call, "callee@"+to, offer))
	for {
		m := recv(t, caller.got, "477 for "+call)
		if bytes.HasPrefix(m, []byte("INVITE ")) {
			t.Errorf("%s: the caller got its own INVITE", call)
		}
		if bytes.HasPrefix(m, []byte("SIP/2.0 477")) && bytes.Contains(m, []byte("Call-ID: "+call+"\r")) {
			break
		}
	}
	k.settled(call)
	wantDelete(t, k.deletes(), call, 1)
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, log+" ea=udp:"+to+" ci="+call, 10*time.Second); err != nil {
		t.Error(err)
	}
}

// A side on an IP of the list's group 2 is known by its IP alone, so a
// reply from another port of that IP counts: the caller's 200 to the
// callee's BYE from its Contact, which is not where it sent its INVITE,
// and the callee's 200 to the caller's BYE from another socket than its
// 2xx's.
func TestG2PortZeroIp(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, uaList+"2 127.0.0.2 32 0\n", b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	ip2 := net.IPv4(127, 0, 0, 2)

	u := newUA(t, "callee", answerSDP)
	caller, contact := newUAOn(t, ip2, "", ""), newUAOn(t, ip2, "", "")
	c := k.dialFrom(caller, "port-zero-caller", u)
	c.ack()
	u.next(t, "ACK")
	if rec := k.record("port-zero-caller"); rec["ca"] != "udp:127.0.0.2" || rec["ea"] != "udp:"+u.addr {
		t.Errorf("record of a call from 127.0.0.2: %v, want ca udp:127.0.0.2 and ea udp:%s", rec, u.addr)
	}
	u.send(k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", "sip:caller@"+contact.addr, 1))
	contact.next(t, "BYE")
	k.settled("port-zero-caller")

	callee, other := newUAOn(t, ip2, "callee", answerSDP), newUAOn(t, ip2, "callee", answerSDP)
	c = k.dial("port-zero-callee", offer, callee)
	callee.next(t, "ACK")
	if rec := k.record("port-zero-callee"); rec["ea"] != "udp:127.0.0.2" || !strings.HasPrefix(rec["ca"], "udp:127.0.0.1:") {
		t.Errorf("record of a call to 127.0.0.2: %v, want ea udp:127.0.0.2 and ca udp:127.0.0.1:<port>", rec)
	}
	c.u = other
	if _, m := c.send("BYE", ""); m.Status != 200 {
		t.Errorf("caller's BYE to the callee's other socket: final response %d, want 200", m.Status)
	}
	k.settled("port-zero-callee")
}

// A side's own BYE from another port of its IP counts when the side is
// known by its IP alone, and is only a diagnostic when it is known by its
// port.
func TestG2PortZeroOwnBye(t *testing.T) {
	t.Parallel()
	ip2 := net.IPv4(127, 0, 0, 2)
	for name, list := range map[string]string{"ip-only": uaList + "2 127.0.0.2 32 0\n", "by-port": uaList} {
		t.Run(name, func(t *testing.T) {
			ipOnly := list != uaList
			b := newNGBackend(t, false)
			u := newUA(t, "callee", answerSDP)
			k := startCfg(t, kamailio.G2, list, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			caller, contact := newUAOn(t, ip2, "", ""), newUAOn(t, ip2, "", "")
			c := k.dialFrom(caller, "own-bye-caller", u)
			c.ack()
			u.next(t, "ACK")
			c.cseq++
			contact.send(k, c.in("BYE", "127.0.0.1:9", ""))
			if ipOnly {
				k.settled("own-bye-caller")
			} else if rec := k.recordWith("own-bye-caller", "er"); rec["cb"] != "" || rec["cw"] != "udp:"+contact.addr {
				t.Errorf("record after the caller's BYE from another port: %v, want er, no cb and cw udp:%s", rec, contact.addr)
			}

			callee, other := newUAOn(t, ip2, "callee", answerSDP), newUAOn(t, ip2, "callee", "")
			c = k.dial("own-bye-callee", offer, callee)
			callee.next(t, "ACK")
			other.send(k, c.byeFromCallee())
			if ipOnly {
				if rec := k.recordWith("own-bye-callee", "eb"); rec["ew"] != "" {
					t.Errorf("record after the callee's BYE from another port of its IP: %v, want eb and no ew", rec)
				}
			} else if rec := k.recordWith("own-bye-callee", "ew"); rec["eb"] != "" || rec["ew"] != "udp:"+other.addr {
				t.Errorf("record after the callee's BYE from another port: %v, want no eb and ew udp:%s", rec, other.addr)
			}
		})
	}
}

// A callee known by its IP alone may answer from another port of it once
// its call was ended: the 2xx confirms the call, and its BYE settles it. One
// from another IP does not count, though it has the INVITE's Via.
func TestG2PortZeroLateAnswer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, uaList+"2 127.0.0.2 32 0\n", b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	id, ip2 := "port-zero-late", net.IPv4(127, 0, 0, 2)
	caller, callee, other := newUA(t, "", ""), newRawUAOn(t, ip2), newRawUAOn(t, ip2)
	inv := ringing(t, k, id, caller, callee)
	k.kamcmd("tm.cancel", "s:"+id, "s:1")
	callee.next(t, "CANCEL ")
	k.endDialog(id)
	caller.next(t, "SIP/2.0 480")
	newRawUA(t).reply(inv, "200 OK", answerSDP)
	k.dropped(id)
	if rec := k.record(id); rec["cf"] != "" {
		t.Errorf("record after a 200 from another IP: %v, want no cf", rec)
	}
	other.reply(inv, "200 OK", answerSDP)
	k.recordWith(id, "cf")
	k.calleeEnds(other.c, inv.b, id)
}

// Two sides on one IP are one when it is on the list's group 2: the INVITE
// is never sent.
func TestG2PortZeroShared(t *testing.T) {
	b := newNGBackend(t, false)
	caller, u := newUA(t, "", ""), newUA(t, "callee", answerSDP)
	k := startCfg(t, kamailio.G2, uaList+"2 127.0.0.1 32 0\n", b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	wantNotSent(t, k, caller, "port-zero-shared", u.addr, "G2-SHARED-ADDRESS")
	if len(u.got) != 0 {
		t.Errorf("the callee on the caller's IP got\n%s", <-u.got)
	}
}

// Under the tests' default list, whose group 1 line has port 0, two
// sockets on one IP are two sides, each known by its port.
func TestG2PortZeroDefaultList(t *testing.T) {
	b := newNGBackend(t, false)
	caller, u := newUA(t, "", ""), newUA(t, "callee", answerSDP)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.dialFrom(caller, "default-list", u)
	if rec := k.record("default-list"); rec["ca"] != "udp:"+caller.addr || rec["ea"] != "udp:"+u.addr {
		t.Errorf("record under the default list: %v, want ca udp:%s and ea udp:%s", rec, caller.addr, u.addr)
	}
}

// The callee's final failure under its first To tag is evidence that an
// early call ended, which settles its record once, also when the failure
// comes twice; one from any other address is not. A 2xx confirms the call
// even when it is dropped.
func TestG2EarlyEvidence(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486, "callee", "callee")
	k.invite("early-evidence", "callee@"+callee)
	k.settled("early-evidence")
	if open, bye, reply := k.tuple(); open != "0" || bye != "0" || reply == "0" {
		t.Errorf("after the callee's 486: evo %s, evt b %s, r %s; want 0, 0 and a time", open, bye, reply)
	}

	// The INVITE goes to one address and the 486 comes from another.
	to, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = to.Close() }()
	other, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	go func() {
		buf := make([]byte, 65535)
		n, from, err := to.ReadFromUDP(buf)
		if err != nil {
			return
		}
		head, _, _ := strings.Cut(string(buf[:n]), "\r\n\r\n")
		resp := "SIP/2.0 486 Busy Here\r\n"
		for _, l := range strings.Split(head, "\r\n")[1:] {
			name, _, _ := strings.Cut(l, ":")
			switch strings.ToLower(name) {
			case "via", "from", "call-id", "cseq":
				resp += l + "\r\n"
			case "to":
				resp += l + ";tag=other\r\n"
			}
		}
		_, _ = other.WriteToUDP([]byte(resp+"Content-Length: 0\r\n\r\n"), from)
	}()
	if _, m := k.invite("early-other", "callee@"+to.LocalAddr().String()); m.Status != 486 {
		t.Errorf("INVITE answered from another address: final response %d, want 486", m.Status)
	}
	if got := k.record("early-other"); got["tt"] != "" || got["ee"] != "" {
		t.Errorf("record after a 486 from another address: %v, want no tt and no ee", got)
	}

	b.failAnswer.Store(true)
	callee, _ = newCallee(t, "", 200)
	if raw, m := k.invite("early-confirmed", "callee@"+callee); m.Status != 500 {
		t.Errorf("INVITE whose answer fails: got\n%s\nwant 500", raw)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-first-answer-failed tt=callee ci=early-confirmed", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := k.record("early-confirmed"); got["cf"] != "1" || got["tt"] != "callee" || got["ee"] != "" {
		t.Errorf("record after a dropped 2xx: %v, want cf 1, tt callee and no ee", got)
	}
}

// recordWith returns the record of call once one dump holds all items. A
// dump walks the slots one by one, so it may miss an item written before
// one it shows.
func (k *g2) recordWith(call string, items ...string) map[string]string {
	k.t.Helper()
	var got map[string]string
	if !eventually(func() bool {
		got = k.record(call)
		return !slices.ContainsFunc(items, func(item string) bool { return got[item] == "" })
	}) {
		k.t.Fatalf("the record of %s is %v, want all of %v", call, got, items)
	}
	return got
}

// byeFromCallee returns a BYE of the callee in the dialog.
func (c *call) byeFromCallee() string {
	return strings.NewReplacer("INVITE sip:", "BYE sip:", "1 INVITE", "1 BYE").Replace(c.fromCallee(""))
}

// A side that sends a BYE has its time recorded, and each BYE the CSeq it
// goes to the other side with; a BYE to the caller also whether the
// caller's ACK came first.
func TestG2ByeEvidence(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("bye-caller", offer, u)
	u.next(t, "ACK")
	if _, m := c.send("BYE", ""); m.Status != 200 {
		t.Errorf("caller's BYE: final response %d, want the callee's 200", m.Status)
	}
	// The caller's BYE and the callee's 200 to it settle the record; a copy
	// of the BYE, which tm would absorb, finds none in the request route.
	k.settled("bye-caller")
	k.request("BYE copy", func(me string) string {
		return strings.Replace(c.in("BYE", me, ""), "z9hG4bK-", "z9hG4bK-copy-", 1)
	})
	if open, bye, reply := k.tuple(); open != "0" || bye == "0" || reply == "0" {
		t.Errorf("after the caller's BYE and a copy: evo %s, evt b %s, r %s; want 0 and two times", open, bye, reply)
	}

	c = k.dial("bye-callee", offer, u)
	u.next(t, "ACK")
	u.send(k, c.byeFromCallee())
	got := k.recordWith("bye-callee", "eb", "qc")
	if got["qc"] != ":1=1:" || got["eb"] == "" || got["cb"] != "" {
		t.Errorf("record after the callee's BYE: %v, want qc :1=1:, eb and no cb", got)
	}

	c = k.dialFrom(newUA(t, "", ""), "bye-no-ack", u)
	// An ACK under another To tag, say of a failure after wt_timer, is not
	// the caller's ACK of its 2xx.
	c.post(strings.Replace(c.in("ACK", "127.0.0.1:9", ""), "tag=callee", "tag=other", 1))
	u.next(t, "ACK")
	u.send(k, c.byeFromCallee())
	got = k.recordWith("bye-no-ack", "eb", "qc")
	if got["qc"] != ":1=0:" || got["eb"] == "" || got["ak"] != "" {
		t.Errorf("record after the callee's BYE before the caller's ACK: %v, want qc :1=0:, eb and no ak", got)
	}
	// A copy of that BYE after the ACK keeps its entry; the next BYE adds
	// its own.
	c.ack()
	u.next(t, "ACK")
	u.send(k, c.byeFromCallee())
	u.send(k, strings.NewReplacer("CSeq: 1 BYE", "CSeq: 2 BYE", "-callee\r\n", "-callee-2\r\n").Replace(c.byeFromCallee()))
	if !eventually(func() bool { return k.record("bye-no-ack")["qc"] == ":1=0:2=1:" }) {
		t.Fatalf("record after two more BYEs of the callee: %v, want qc :1=0:2=1:", k.record("bye-no-ack"))
	}

	// A BYE through this proxy for a Call-ID with no record, whose tags read
	// like a missing item, records nothing.
	orphan := strings.NewReplacer("Call-ID: bye-no-ack", "Call-ID: orphan-0", "tag=f-bye-no-ack", "tag=0", "tag=callee", "tag=0",
		"branch=z9hG4bK-bye-no-ack", "branch=z9hG4bK-orphan-0")
	if _, m := k.request("orphan BYE", func(me string) string { return orphan.Replace(c.in("BYE", me, "")) }); m.Status != 200 {
		t.Errorf("orphan BYE: final response %d, want the callee's 200", m.Status)
	}
	if got := k.record("orphan-0"); len(got) != 0 {
		t.Errorf("record of a Call-ID that had none, after a BYE: %v, want none", got)
	}
}

// dialFrom makes a call from caller to u, and returns it without sending
// the ACK.
func (k *g2) dialFrom(caller *ua, id string, u *ua) *call {
	k.t.Helper()
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+u.addr, offer))
	resp := caller.next(k.t, "SIP/2.0 200")
	return &call{k: k, id: id, u: u, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
}

// A BYE under the call's tags from another address than its side's goes on
// and keeps its CSeq for the reply, but it is no evidence. The first other
// address of each side is kept, with one log line; the side's own BYE then
// counts.
func TestG2ByeSource(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("bye-source-caller", offer, u)
	u.next(t, "ACK")
	c.cseq++
	var first string
	for i := range 2 {
		k.request("BYE elsewhere", func(me string) string {
			if i == 0 {
				first = me
			}
			return strings.Replace(c.in("BYE", me, ""), "z9hG4bK-", fmt.Sprintf("z9hG4bK-%d-", i), 1)
		})
	}
	if rec := k.recordWith("bye-source-caller", "er"); rec["cb"] != "" || rec["cw"] != "udp:"+first {
		t.Errorf("record after two BYEs of the caller from elsewhere: %v, want er, no cb and cw udp:%s", rec, first)
	}
	c.send("BYE", "")
	k.settled("bye-source-caller")
	want := "G2-EVIDENCE-SOURCE item=cb src=udp:" + first + " want=udp:" + c.from.LocalAddr().String() + " ci=bye-source-caller"
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, want+"\n", 10*time.Second); err != nil {
		t.Error(err)
	}
	if n := strings.Count(k.settledLog("G2-EVIDENCE-SOURCE"), "ci=bye-source-caller\n"); n != 1 {
		t.Errorf("%d G2-EVIDENCE-SOURCE lines for the caller's BYEs, want one: %s", n, want)
	}

	caller, other := newUA(t, "", ""), newUA(t, "callee", "")
	c = k.dialFrom(caller, "callee-bye-source", u)
	c.ack()
	u.next(t, "ACK")
	bye := strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1)
	other.send(k, bye)
	caller.next(t, "BYE")
	if rec := k.recordWith("callee-bye-source", "cr"); rec["eb"] != "" || rec["ew"] != "udp:"+other.addr {
		t.Errorf("record after the callee's BYE from elsewhere: %v, want cr, no eb and ew udp:%s", rec, other.addr)
	}
	u.send(k, strings.NewReplacer("CSeq: 1 BYE", "CSeq: 2 BYE", "-callee\r\n", "-callee-2\r\n").Replace(bye))
	k.settled("callee-bye-source")
}

// The caller's ACK of its 2xx from another address is no proof that the
// caller set up the dialog, so its 200 to a later BYE is no evidence.
func TestG2AckSource(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	caller, other := newUA(t, "", ""), newUA(t, "", "")
	c := k.dialFrom(caller, "ack-source", u)
	other.send(k, c.in("ACK", "127.0.0.1:9", ""))
	u.next(t, "ACK")
	u.send(k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
	caller.next(t, "BYE")
	if rec := k.recordWith("ack-source", "cx"); rec["ak"] != "" || rec["cr"] != "" || rec["cw"] != "udp:"+other.addr {
		t.Errorf("record after an ACK from elsewhere and the caller's 200 to a BYE: %v, want cx, no ak or cr, cw udp:%s", rec, other.addr)
	}
}

// A side's 2xx to a BYE sent to it is its evidence, which settles the
// record with the other side's BYE; the caller's only when its ACK came
// before the BYE, and otherwise a diagnostic.
func TestG2ByeReplyEvidence(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("bye-reply-callee", offer, u)
	u.next(t, "ACK")
	c.send("BYE", "")
	k.settled("bye-reply-callee")

	for _, ack := range []bool{true, false} {
		id := fmt.Sprintf("bye-reply-ack-%t", ack)
		caller := newUA(t, "", "")
		c := k.dialFrom(caller, id, u)
		if ack {
			c.ack()
			u.next(t, "ACK")
		}
		u.send(k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
		if ack {
			k.settled(id)
		} else if got := k.recordWith(id, "cx"); got["cr"] != "" {
			t.Errorf("record after the caller's 200 to a BYE before its ACK: %v, want cx and no cr", got)
		}
	}
}

// A BYE that Kamailio sends itself is known by its CSeq too, so each
// side's 200 to it is that side's evidence, and both settle the record.
func TestG2LocalByeEvidence(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	k.dialFrom(newUA(t, "", ""), "local-bye", u).ack()
	u.next(t, "ACK")
	k.kamcmd("dlg.terminate_dlg", "s:local-bye", "s:f-local-bye", "s:callee")
	k.settled("local-bye")
	if open, bye, reply := k.tuple(); open != "0" || bye != "0" || reply == "0" {
		t.Errorf("after both sides answered Kamailio's BYE: evo %s, evt b %s, r %s; want 0, 0 and a time", open, bye, reply)
	}
}

// A call ended by a BYE of either side, or by Kamailio, gets a delete
// recorded on its set, under the caller's From tag and the INVITE's CSeq.
func TestG2ByeDelete(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	for _, end := range []string{"caller", "callee", "rpc"} {
		id := "bye-delete-" + end
		c := k.dial(id, offer, u)
		u.next(t, "ACK")
		switch end {
		case "caller":
			c.send("BYE", "")
		case "callee":
			u.send(k, c.byeFromCallee())
		case "rpc":
			k.kamcmd("dlg.terminate_dlg", "s:"+id, "s:f-"+id, "s:callee")
		}
		key := fmt.Sprintf("%x:1:ep-1", md5.Sum([]byte(id)))
		if !eventually(func() bool { return k.deletes()[key] != "" }) {
			t.Fatalf("%s: no delete recorded; Kamailio logged:\n%s", end, k.logLines("G2-", "ERROR"))
		}
		wantDelete(t, k.deletes(), id, 1)
	}
}

// state returns the state of the recorded delete of call on set 1 and the
// number of times it was sent, once its state is want or after 10 s.
func (k *g2) state(call string, want int) (state, sends int) {
	k.t.Helper()
	key := fmt.Sprintf("s:%x:1:ep-1", md5.Sum([]byte(call)))
	eventually(func() bool {
		got := rpcStructs(k.kamcmd("htable.get", "dels", key))
		if len(got) != 1 {
			k.t.Fatalf("htable.get dels %s: %v", key, got)
		}
		v, err := strconv.Atoi(got[0]["value"])
		if err != nil {
			k.t.Fatal(err)
		}
		state, sends = v%8, v/8
		return state == want
	})
	return state, sends
}

// round is the number of delete rounds begun.
func (k *g2) round() int {
	k.t.Helper()
	got := rpcStructs(k.kamcmd("pv.shvGet", "delround"))
	if len(got) != 1 {
		k.t.Fatalf("pv.shvGet delround: %v, want one value", got)
	}
	n, err := strconv.Atoi(got[0]["value"])
	if err != nil {
		k.t.Fatal(err)
	}
	return n
}

// rounds waits until n more delete rounds have begun, for up to 10 s a
// round.
func (k *g2) rounds(n int) {
	k.t.Helper()
	for last := k.round(); n > 0; n-- {
		if !eventually(func() bool { r := k.round(); moved := r != last; last = r; return moved }) {
			k.t.Fatalf("no delete round began in 10 s after round %d", last)
		}
	}
}

// A BYE that comes once its call's dialog is gone records no delete: its
// dialog variables are gone too, and a delete without them has no set.
func TestG2ByeNoDialog(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("bye-no-dialog", offer, u)
	u.next(t, "ACK")
	c.send("BYE", "")
	// tm keeps the BYE's transaction, and with it the dialog, for wt_timer
	// (32 s) after the 200.
	for deadline := time.Now().Add(40 * time.Second); strings.Contains(string(k.kamcmd("dlg.list")), "bye-no-dialog"); {
		if time.Now().After(deadline) {
			t.Fatal("the dialog of bye-no-dialog is still in dlg.list after 40 s")
		}
		time.Sleep(time.Second) //nolint:forbidigo // poll interval
	}
	c.send("BYE", "")
	k.rounds(2)
	key := fmt.Sprintf("%x:1:ep-1", md5.Sum([]byte("bye-no-dialog")))
	if got := k.deletes(); len(got) != 1 || got[key] == "" {
		t.Errorf("deletes recorded: %v, want only %s", got, key)
	}
	if state, _ := k.state("bye-no-dialog", 3); state != 3 {
		t.Errorf("the call's delete is in state %d, want 3", state)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-NO-DELETE no-dialog-variables ci=bye-no-dialog", 10*time.Second); err != nil {
		t.Error(err)
	}
	if l := k.settledLog("could not locate engine set"); l != "" {
		t.Errorf("Kamailio logged:\n%s", l)
	}
}

// A pending delete whose parameters are gone is abandoned with an alert,
// not sent: without them it has no set. The rtimer route is held on
// another call's delete while the test removes them.
func TestG2DeleteNoParameters(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	held := k.dial("no-params-held", offer, u)
	u.next(t, "ACK")
	c := k.dial("no-params", offer, u)
	u.next(t, "ACK")
	for len(m.got) > 0 {
		<-m.got
	}
	// Below the module's 5 s of resends, so the delete gets its reply.
	m.hold("14:no-params-held", 4500*time.Millisecond)
	held.send("BYE", "")
	m.next(t, "delete", "14:no-params-held")
	start := time.Now()
	c.send("BYE", "")
	key := fmt.Sprintf("%x:1:ep-1", md5.Sum([]byte("no-params")))
	k.kamcmd("htable.delete", "delp", "s:"+key)
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("the parameters went %v after the held delete, which may be back: no result", d)
	}
	if p, ok := k.deletes()[key]; !ok || p != "" {
		t.Fatalf("delete of no-params: %q, recorded %v; want it recorded without parameters", p, ok)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DELETE-ABANDONED no-parameters key="+key, 10*time.Second); err != nil {
		t.Error(err)
	}
	for len(m.got) > 0 {
		if r := <-m.got; bytes.Contains(r, []byte("9:no-params")) {
			t.Errorf("the relay got\n%s", r)
		}
	}
	if l := k.settledLog("could not locate engine set"); l != "" {
		t.Errorf("Kamailio logged:\n%s", l)
	}
}

// Every pending delete is sent, also with more keys than one walk of dels
// reached: 150 deletes that a disabled relay kept pending all reach it
// within a few rounds of 64 once it is back.
func TestG2DeletesQueued(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	var calls []*call
	for i := range 150 {
		calls = append(calls, k.dial(fmt.Sprintf("queued-%d", i), offer, u))
		u.next(t, "ACK")
	}
	k.kamcmd("rtpengine.enable", "udp:"+m.addr, "0")
	for _, c := range calls {
		c.send("BYE", "")
	}
	k.rounds(2)
	// A round may be sending one when it is read: 2, not 1.
	pending := 0
	eventually(func() bool {
		pending = 0
		for _, e := range rpcStructs(k.kamcmd("htable.dump", "dels")) {
			if v, err := strconv.Atoi(e["value"]); err == nil && v%8 == 1 {
				pending++
			}
		}
		return pending == 150
	})
	if pending != 150 {
		t.Fatalf("%d deletes pending with the relay disabled, want 150", pending)
	}
	k.kamcmd("rtpengine.enable", "udp:"+m.addr, "1")
	// Three rounds of 64, and one more.
	deadline := time.Now().Add(8 * time.Second)
	for _, c := range calls {
		for m.session(c.id) {
			if time.Now().After(deadline) {
				t.Fatalf("the relay still has a session of %s 8 s after it was enabled", c.id)
			}
			time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval
		}
	}
	if l := k.settledLog("runaway while"); l != "" {
		t.Errorf("Kamailio logged:\n%s", l)
	}
}

// dump returns the keys and values of htable table.
func (k *g2) dump(table string) map[string]string {
	k.t.Helper()
	return entries(k.kamcmd("htable.dump", table))
}

// entries returns the keys and values of an htable.dump reply.
func entries(reply []byte) map[string]string {
	got := map[string]string{}
	for _, e := range rpcStructs(reply) {
		// The dump's slot headers have no name.
		if e["name"] != "" {
			got[e["name"]] = e["value"]
		}
	}
	return got
}

// A delete that ended is removed, with its parameters, delmax after it
// was recorded: after 1,000 calls with delmax at 2 s, nothing of them is
// left in the tables or queues.
func TestG2DeletesReclaimed(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("pv.shvSet", "delmax", "int", "2000")
	u := newUA(t, "callee", answerSDP)
	var ids []string
	for i := range 1000 {
		c := k.dial(fmt.Sprintf("reclaimed-%d", i), offer, u)
		u.next(t, "ACK")
		c.send("BYE", "")
		ids = append(ids, c.id)
	}
	// 16 rounds of 64 send them.
	deadline := time.Now().Add(30 * time.Second)
	for _, id := range ids {
		for m.session(id) {
			if time.Now().After(deadline) {
				t.Fatalf("the relay still has a session of %s", id)
			}
			time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval
		}
	}
	// delmax and three rounds.
	k.rounds(5)
	for _, table := range []string{"dels", "delp", "delr"} {
		if n := len(k.dump(table)); n != 0 {
			t.Errorf("%s holds %d keys, want none", table, n)
		}
	}
	for _, q := range []string{"delnew", "delretry", "delgc"} {
		if got := rpcStructs(k.kamcmd("mqueue.get_size", q)); len(got) != 1 || got[0]["size"] != "0" {
			t.Errorf("mqueue %s: %v, want size 0", q, got)
		}
	}
}

// The keys, call hash entries, transactions and dialogs of 1,000 answered
// calls, every tenth with a re-INVITE the callee rejects, go once delmax,
// here 2 s, and rst's expiry have passed, with no table's expiry
// shortened, and shared memory comes back within 1 MiB of where it was.
func TestG2CallStateReleased(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("pv.shvSet", "delmax", "int", "2000")
	field := func(cmd, name string) (string, error) {
		out, err := k.call(cmd)
		if err != nil {
			return "", err
		}
		got := rpcStructs(out)
		if len(got) != 1 || got[0][name] == "" {
			return "", fmt.Errorf("%s: %s, want %s", cmd, out, name)
		}
		return got[0][name], nil
	}
	tables := []string{"evd", "callset", "ans", "rst", "pof", "dels", "delp", "delr"}
	// What the calls leave: keys, the module's call hash, open transactions
	// and dialogs. Kamailio's one ctl process serves the RPCs, and dlg.list
	// waits for each hash entry's lock, which a write of a dialog's row
	// holds for up to the database timeout. Under load an RPC may take longer
	// than the client's 10 s: its error goes in the map and the poll asks
	// again.
	left := func() (map[string]string, error) {
		got := map[string]string{}
		var errs []error
		put := func(key, v string, err error) {
			if err != nil {
				v = err.Error()
				errs = append(errs, err)
			}
			got[key] = v
		}
		hash, err := k.call("rtpengine.get_hash_total")
		put("hash", strings.TrimSpace(string(hash)), err)
		current, err := field("tm.stats", "current")
		put("transactions", current, err)
		dialogs, err := k.call("dlg.list")
		put("dialogs", strconv.Itoa(strings.Count(string(dialogs), "h_entry")), err)
		for _, table := range tables {
			reply, err := k.call("htable.dump", table)
			put(table, strconv.Itoa(len(entries(reply))), err)
		}
		return got, errors.Join(errs...)
	}
	used := func() int {
		v, err := field("core.shmmem", "real_used")
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			t.Fatalf("core.shmmem real_used: %v", err)
		}
		return n
	}
	left0, err := left()
	if err != nil {
		t.Fatalf("before the calls: %v", err)
	}
	used0 := used()
	u := newUA(t, "callee", answerSDP)
	u.re.Store(486)
	for i := range 1000 {
		c := k.dial(fmt.Sprintf("released-%d", i), offer, u)
		u.next(t, "ACK")
		if i%10 == 0 {
			if _, m := c.send("INVITE", hold); m.Status != 486 {
				t.Fatalf("re-INVITE of call %d: final response %d, want the callee's 486", i, m.Status)
			}
		}
		c.send("BYE", "")
	}
	// tm keeps a transaction for wt_timer after its final reply, and rst a
	// restore's mark for its autoexpire.
	for deadline := time.Now().Add(120 * time.Second); ; time.Sleep(time.Second) { //nolint:forbidigo // poll interval
		now, err := left()
		if maps.Equal(now, left0) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("120 s after 1,000 calls: %v left (%v), want %v as before them", now, err, left0)
		}
	}
	used1 := used()
	t.Logf("shared memory in use: %d bytes before the calls, %d after", used0, used1)
	if used1 > used0+(1<<20) {
		t.Errorf("shared memory in use after 1,000 calls: %d bytes, before them %d; want at most 1 MiB more", used1, used0)
	}
}

// A delete recorded again once the first one of its key was removed is
// recorded anew and sent: that of a second call with the same Call-ID, which
// fails as the first one did.
func TestG2DeleteRecordedAgain(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	failed := func(branch string) string {
		t.Helper()
		inv := inviteRequest(caller.addr, "again", "callee@"+callee.addr, offer)
		caller.send(k, strings.Replace(inv, "branch=z9hG4bK-", "branch=z9hG4bK-"+branch, 1))
		callee.reply(callee.next(t, "INVITE "), "486 Busy Here", "")
		m.next(t, "delete", "5:again")
		d := k.deletes()
		wantDelete(t, d, "again", 1)
		return d[fmt.Sprintf("%x:1:ep-1", md5.Sum([]byte("again")))]
	}
	first := failed("first-")
	k.settled("again")
	// delmax and three rounds; then delmax is long again, so that the
	// second delete stays to be read.
	k.kamcmd("pv.shvSet", "delmax", "int", "1000")
	k.rounds(5)
	if got := k.deletes(); len(got) != 0 {
		t.Fatalf("deletes after delmax: %v, want none", got)
	}
	k.kamcmd("pv.shvSet", "delmax", "int", "600000")
	if again := failed("second-"); again == first {
		t.Errorf("the second delete has the first one's parameters %q", again)
	}
}

// The delete route sends a recorded delete with the call's dra-* fields,
// under the caller's From tag, and marks it deleted. One the gate refuses
// is sent again until delmax has passed, then abandoned with an alert.
func TestG2DeleteSent(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("delete-sent", offer, u)
	u.next(t, "ACK")
	u.send(k, c.byeFromCallee())
	req := recv(t, b.deleted, "delete")
	h := fmt.Sprintf("%x", md5.Sum([]byte("delete-sent")))
	for _, f := range []string{"7:call-id11:delete-sent", "8:from-tag13:f-delete-sent", "9:dra-proto1:2",
		"13:dra-claim-uid7:claim-1", "15:dra-relay-epoch4:ep-1", "14:dra-request-id" + strconv.Itoa(len(h)+6) + ":" + h + "-1-1-d"} {
		if !bytes.Contains(req, []byte(f)) {
			t.Errorf("the delete has no %s:\n%s", f, req)
		}
	}
	if state, sends := k.state("delete-sent", 3); state != 3 || sends != 1 {
		t.Errorf("delete after the gate's ok: state %d after %d sends, want 3 after 1", state, sends)
	}

	b.failOn.Store(new("7:command6:delete"))
	// The delete is recorded just after a round, when the first delete
	// came, so its second send comes 2 s later plus the rounds' run time.
	k.kamcmd("pv.shvSet", "delmax", "int", "3000")
	c = k.dial("delete-refused", offer, u)
	u.next(t, "ACK")
	c.send("BYE", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DELETE-ABANDONED key="+fmt.Sprintf("%x", md5.Sum([]byte("delete-refused"))), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	// The abandoned key goes delmax later, so count the sends at the relay.
	sends := 0
	for len(b.deleted) > 0 {
		if bytes.Contains(<-b.deleted, []byte("7:call-id14:delete-refused")) {
			sends++
		}
	}
	if sends < 2 {
		t.Errorf("delete the gate refuses: abandoned after %d sends, want 2 or more", sends)
	}
}

// A counter the executor removed during a call is not created again when
// the call is settled, and the loss is logged.
func TestG2EvidenceCounterGone(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("counter-gone", offer, u)
	u.next(t, "ACK")
	k.kamcmd("htable.delete", "evo", "s:1:claim-1:ep-1")
	c.send("BYE", "")
	k.settled("counter-gone")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-EVIDENCE-COUNT-LOST tuple=1:claim-1:ep-1", 10*time.Second); err != nil {
		t.Error(err)
	}
	if dump := rpcStructs(k.kamcmd("htable.dump", "evo")); slices.ContainsFunc(dump, func(e map[string]string) bool { return e["name"] != "" }) {
		t.Errorf("evo after the call: %v, want no key", dump)
	}
}

// evt now, monotonic ns and wall-clock s, moves on each second, apart from
// the delete rounds.
func TestG2EvidenceNow(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	form := regexp.MustCompile(`^([0-9]+):[0-9]+$`)
	// now is evt now in ns, or 0 before the first write.
	now := func() int {
		got := rpcStructs(k.kamcmd("htable.dump", "evt"))
		i := slices.IndexFunc(got, func(e map[string]string) bool { return e["name"] == "now" })
		if i < 0 {
			return 0
		}
		f := form.FindStringSubmatch(got[i]["value"])
		if f == nil {
			t.Fatalf("evt now is %q, want <ns>:<s>", got[i]["value"])
		}
		ns, err := strconv.Atoi(f[1])
		if err != nil {
			t.Fatal(err)
		}
		return ns
	}
	if !eventually(func() bool { return now() > 0 }) {
		t.Fatal("no evt now in 10 s")
	}

	u := newUA(t, "callee", answerSDP)
	var calls []*call
	for i := range 3 {
		calls = append(calls, k.dial(fmt.Sprintf("now-held-%d", i), offer, u))
		u.next(t, "ACK")
	}
	for len(m.got) > 0 {
		<-m.got
	}
	// Makes one delete round last 13.5 s.
	m.hold("now-held-", 4500*time.Millisecond)
	for _, c := range calls {
		c.send("BYE", "")
	}
	m.next(t, "delete", "now-held-")
	round, first := k.round(), now()
	if !eventually(func() bool { return now()-first > int(1500*time.Millisecond) }) {
		t.Errorf("evt now went from %d to %d in 10 s of one delete round, want over 1.5 s more", first, now())
	}
	if r := k.round(); r != round {
		t.Errorf("delete round %d began, not only round %d: no result", r, round)
	}
}

// Without the route lock two copies of the reply that settles a record may
// both find the rule met. Only the process that turns ep into the tombstone
// counts the call out, also when the other one, held by a test header,
// takes the lock after the record is gone. Flags order the two copies: the
// late one reads the record once the held one has, and the held one goes
// on once the late one has settled the call, each within 2 s. G2-STALLED
// says the held one saw the late one done.
func TestG2SettleOnce(t *testing.T) {
	wait := "\t\t$var(w) = 0;\n\t\twhile ($shv(%s) != 1 && $var(w) < 2000) {\n\t\t\tusleep(\"1000\");\n\t\t\t$var(w) = $var(w) + 1;\n\t\t}\n"
	cfg := bytes.Replace(g2WithUsleep(), []byte("\t$var(st_won) = 0;\n"),
		fmt.Appendf(nil, "\tif (is_present_hf(\"X-Stall\")) {\n\t\t$shv(stheld) = 1;\n"+wait+"\t\tif ($shv(stdone) == 1) {\n\t\t\txlog(\"L_NOTICE\", \"G2-STALLED\\n\");\n\t\t}\n\t}\n\t$var(st_won) = 0;\n", "stdone"), 1)
	cfg = bytes.Replace(cfg, []byte("\t$var(st_h) = $(ci{s.md5});\n"),
		fmt.Appendf(nil, "\tif (is_present_hf(\"X-Late\")) {\n"+wait+"\t}\n\t$var(st_h) = $(ci{s.md5});\n", "stheld"), 1)
	cfg = bytes.Replace(cfg, []byte("\troute(CLEAR_RECORD);\n\t$sht(evd=>$var(st_h):ep) = $null;\n"),
		[]byte("\troute(CLEAR_RECORD);\n\t$sht(evd=>$var(st_h):ep) = $null;\n\tif (is_present_hf(\"X-Late\")) {\n\t\t$shv(stdone) = 1;\n\t}\n"), 1)
	b := newNGBackend(t, false)
	k := startCfg(t, cfg, uaList, b.sock(1)+"route_locks_size=0\n")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee := newRawUA(t)
	c := k.dialRaw("settle-once", callee)
	c.ack()
	c.cseq++
	c.post(c.in("BYE", "127.0.0.1:9", ""))
	// The held copy first.
	bye := callee.next(t, "BYE ")
	callee.reply(bye, "200 OK\r\nX-Stall: 1", "")
	callee.reply(bye, "200 OK\r\nX-Late: 1", "")
	k.settled("settle-once")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-STALLED", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	// The held copy goes on after its log line: evo must stay 0.
	var open string
	if eventually(func() bool { open, _, _ = k.tuple(); return open != "0" }) {
		t.Fatalf("evo after both copies: %s, want 0", open)
	}
}

// rawUA is a callee on a socket of its own that leaves each reply to the
// test.
type rawUA struct {
	c    *net.UDPConn
	addr string
	tag  string // its To tag, callee unless a test sets another
	got  chan rawMsg
	// contact is the Contact URI of its replies; sip:callee@addr if empty.
	contact string
	// noContact leaves the Contact out of its replies.
	noContact bool
}

type rawMsg struct {
	b    []byte
	from *net.UDPAddr
}

func newRawUA(t *testing.T) *rawUA {
	t.Helper()
	return newRawUAOn(t, net.IPv4(127, 0, 0, 1))
}

func newRawUAOn(t *testing.T, ip net.IP) *rawUA {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	u := &rawUA{c: c, addr: c.LocalAddr().String(), tag: "callee", got: make(chan rawMsg, 32)}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			select {
			case u.got <- rawMsg{bytes.Clone(buf[:n]), from}:
			default:
			}
		}
	}()
	return u
}

// next returns the next message u got that starts with prefix, within 5 s
// each.
func (u *rawUA) next(t *testing.T, prefix string) rawMsg {
	t.Helper()
	for {
		select {
		case m := <-u.got:
			if bytes.HasPrefix(m.b, []byte(prefix)) {
				return m
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %q at the callee", prefix)
		}
	}
}

// reply sends a response to req with status, which may end in header
// lines, under u's To tag, and with sdp, if any, as its body.
func (u *rawUA) reply(req rawMsg, status, sdp string) {
	u.replyAs(req, u.tag, status, sdp)
}

// replyAs is reply under To tag tag, or with none if it is empty.
func (u *rawUA) replyAs(req rawMsg, tag, status, sdp string) {
	head, _, _ := strings.Cut(string(req.b), "\r\n\r\n")
	resp := "SIP/2.0 " + status + "\r\n"
	for _, l := range strings.Split(head, "\r\n")[1:] {
		name, _, _ := strings.Cut(l, ":")
		switch strings.ToLower(name) {
		case "via", "record-route", "from", "call-id", "cseq":
			resp += l + "\r\n"
		case "to":
			if tag != "" {
				l = strings.TrimSuffix(l, ";tag="+tag) + ";tag=" + tag
			}
			resp += l + "\r\n"
		}
	}
	if sdp != "" {
		if !u.noContact {
			resp += fmt.Sprintf("Contact: <%s>\r\n", cmp.Or(u.contact, "sip:callee@"+u.addr))
		}
		resp += "Content-Type: application/sdp\r\n"
	}
	resp += fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(sdp), sdp)
	_, _ = u.c.WriteToUDP([]byte(resp), req.from)
}

// dialRaw makes call id to callee, which answers 200, and returns it
// without the ACK.
func (k *g2) dialRaw(id string, callee *rawUA) *call {
	k.t.Helper()
	caller := newUA(k.t, "", "")
	caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
	callee.reply(callee.next(k.t, "INVITE "), "200 OK", answerSDP)
	resp := caller.next(k.t, "SIP/2.0 200")
	return &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
}

// A call's callset and ans keys stay after it ends, for a copy of its 2xx,
// and go by name with its delete, delmax after the delete ended: here
// 2 s. ks names each answer the call got, a re-INVITE's too.
func TestG2ReclaimReleasesAnswers(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	k.kamcmd("pv.shvSet", "delmax", "int", "2000")
	const id = "reclaim-ans"
	h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	c := k.dial(id, offer, u)
	u.next(t, "ACK")
	if _, m := c.send("INVITE", hold); m.Status != 200 {
		t.Fatalf("re-INVITE: final response %d, want 200", m.Status)
	}
	c.ack()
	c.send("BYE", "")
	keys := func() []string {
		var got []string
		for key := range k.dump("ans") {
			if strings.HasPrefix(key, h+":") {
				got = append(got, key)
			}
		}
		if _, ok := k.dump("callset")[h]; ok {
			got = append(got, "callset")
		}
		slices.Sort(got)
		return got
	}
	want := []string{h + ":1:callee", h + ":1:ep-1:t1", h + ":2:callee", h + ":ks", h + ":tc", "callset"}
	if got := keys(); !slices.Equal(got, want) {
		t.Errorf("keys %q after the BYE, want %q", got, want)
	}
	if ks := k.dump("ans")[h+":ks"]; ks != "1:callee;2:callee;" {
		t.Errorf("ks %q, want 1:callee;2:callee;", ks)
	}
	if !eventually(func() bool { return len(keys()) == 0 }) {
		t.Errorf("keys %q once the delete was reclaimed, want none", keys())
	}
}

// A call whose first set refused its offer goes on at the next set, and
// the reclaim of the first set's delete leaves its keys: a re-INVITE after
// it still gets the callee's 200.
func TestG2ReclaimKeepsMovedCall(t *testing.T) {
	// Set 1 refuses offers and takes deletes.
	bad, good := newNGBackend(t, false), newNGBackend(t, false)
	bad.failOn.Store(new("7:command5:offer"))
	k := startG2(t, bad.sock(1)+good.sock(2))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	k.kamcmd("pv.shvSet", "delmax", "int", "2000")
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	// The Call-ID picks the first set to try; find one that picks set 1.
	for i := range 20 {
		for len(bad.got)+len(good.got) > 0 {
			select {
			case <-bad.got:
			case <-good.got:
			}
		}
		id := fmt.Sprintf("reclaim-moved-%d", i)
		c := k.dial(id, offer, u)
		u.next(t, "ACK")
		if len(bad.got) == 0 {
			c.send("BYE", "")
			continue
		}
		h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
		if !eventually(func() bool { _, ok := k.dump("dels")[h+":1:ep-1"]; return !ok }) {
			t.Fatalf("the delete of set 1 for %s was not reclaimed", id)
		}
		wantAnswerState(t, k, id)
		if _, m := c.send("INVITE", hold); m.Status != 200 {
			t.Errorf("re-INVITE after the reclaim: final response %d, want 200", m.Status)
		}
		return
	}
	t.Fatal("no Call-ID started at set 1")
}

// wantAnswerState fails unless the answered call id still has its callset
// and its ans keys tc 1 and t1, the latter by its set and epoch: a missing tc
// reads to end-calls as a caller told.
func wantAnswerState(t *testing.T, k *g2, id string) {
	t.Helper()
	h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
	ans := k.dump("ans")
	cs, ok := k.dump("callset")[h]
	f := strings.Split(cs, ":")
	t1 := ""
	if len(f) > 2 {
		t1 = ans[h+":"+f[0]+":"+f[2]+":t1"]
	}
	if !ok || ans[h+":tc"] != "1" || t1 == "" {
		t.Errorf("%s: callset %q kept %t, tc %q, t1 %q; want callset, tc 1 and t1", id, cs, ok, ans[h+":tc"], t1)
	}
}

// A Call-ID used again on the same set in a new epoch keeps its keys when
// the delete of the earlier call, of the old epoch, is reclaimed.
func TestG2ReclaimKeepsReusedCallID(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	const id = "reclaim-reused"
	h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
	u := newUA(t, "callee", answerSDP)
	c := k.dial(id, offer, u)
	u.next(t, "ACK")
	c.send("BYE", "")
	k.settled(id)
	k.open(map[int]string{1: "1:1:claim-2:ep-2"})
	// Another caller's INVITE, with its own branch and From tag.
	if _, m := k.request("INVITE again", func(me string) string {
		return strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-again-", "tag=f-", "tag=g-").Replace(inviteRequest(me, id, "callee@"+u.addr, offer))
	}); m.Status != 200 {
		t.Fatalf("INVITE of the reused Call-ID: final response %d, want 200", m.Status)
	}
	// The new call must come before the reclaim, or the guard is not tried:
	// the default delmax keeps the delete until now, then a short one ends it.
	if _, ok := k.dump("dels")[h+":1:ep-1"]; !ok {
		t.Fatalf("the delete of ep-1 for %s was reclaimed before the new call's 200", id)
	}
	k.kamcmd("pv.shvSet", "delmax", "int", "1")
	if !eventually(func() bool { _, ok := k.dump("dels")[h+":1:ep-1"]; return !ok }) {
		t.Fatalf("the delete of ep-1 for %s was not reclaimed", id)
	}
	wantAnswerState(t, k, id)
}

// A new call of a Call-ID whose earlier call's delete is not yet reclaimed
// goes to another set, and its 2xx under another To tag reaches the caller.
func TestG2CallIDReuseOtherSet(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1)+b.sock(2))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	const id = "reuse-other-set"
	h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
	u := newUA(t, "callee", answerSDP)
	c := k.dial(id, offer, u)
	first, _, _ := strings.Cut(k.dump("callset")[h], ":")
	u.next(t, "ACK")
	c.send("BYE", "")
	k.settled(id)
	other := newUA(t, "other", answerSDP)
	if _, m := k.request("INVITE again", func(me string) string {
		return strings.NewReplacer("branch=z9hG4bK-", "branch=z9hG4bK-again-", "tag=f-", "tag=g-").Replace(inviteRequest(me, id, "callee@"+other.addr, offer))
	}); m.Status != 200 {
		t.Fatalf("INVITE of the reused Call-ID answered under another To tag: final response %d, want 200", m.Status)
	}
	if set, _, _ := strings.Cut(k.dump("callset")[h], ":"); set == first {
		t.Errorf("the new call is on set %s, the earlier call's", set)
	}
}

// g2WithUsleep returns g2.cfg with cfgutils loaded, for a test's usleep.
func g2WithUsleep() []byte {
	return bytes.Replace(kamailio.G2, []byte(`loadmodule "cfg_rpc.so"`), []byte("loadmodule \"cfg_rpc.so\"\nloadmodule \"cfgutils.so\""), 1)
}

// ringing sends an INVITE of call from caller to callee, which answers
// 180, and returns the INVITE as the callee got it.
func ringing(t *testing.T, k *g2, call string, caller *ua, callee *rawUA) rawMsg {
	t.Helper()
	caller.send(k, inviteRequest(caller.addr, call, "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "180 Ringing", "")
	caller.next(t, "SIP/2.0 180")
	return inv
}

// dropped checks that Kamailio logs, within 10 s, that it dropped the
// callee's 2xx of call: as a 2xx of a deleted call, or, once tm sent the
// final reply, of no transaction.
func (k *g2) dropped(call string) {
	k.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) { //nolint:forbidigo // poll interval
		if k.logLines("G2-DROP 2xx-call-deleted tt=callee ci="+call+"\n", "G2-DROP 2xx-no-transaction ci="+call+"\n") != "" {
			return
		}
	}
	k.t.Errorf("%s: the 2xx was not dropped; Kamailio logged:\n%s", call, k.logLines("G2-"))
}

// A ringing callee's 2xx that comes after its final failure is dropped,
// also while tm still runs the failure route, held 1 s by a test variant:
// the failure's reply route records the delete before it settles the
// record, so a call is never confirmed with its record gone.
func TestG2FailureThen2xx(t *testing.T) {
	cfg := bytes.Replace(g2WithUsleep(), []byte("failure_route[INVITE_FAILED] {\n"),
		[]byte("failure_route[INVITE_FAILED] {\n\txlog(\"L_NOTICE\", \"G2-STALLED ci=$ci\\n\");\n\tusleep(\"1000000\");\n"), 1)
	b := newNGBackend(t, false)
	k := startCfg(t, cfg, uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee := newRawUA(t)
	for i := range 5 {
		call := fmt.Sprintf("failure-2xx-%d", i)
		caller := newUA(t, "", "")
		inv := ringing(t, k, call, caller, callee)
		callee.reply(inv, "487 Request Terminated", "")
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-STALLED ci="+call+"\n", 10*time.Second); err != nil {
			t.Fatal(err)
		}
		callee.reply(inv, "200 OK", answerSDP)
		caller.next(t, "SIP/2.0 487")
		k.dropped(call)
		for len(caller.got) > 0 {
			if r := <-caller.got; bytes.HasPrefix(r, []byte("SIP/2.0 200")) {
				t.Errorf("%s: the caller got the 2xx after the 487:\n%s", call, r)
			}
		}
		for len(b.got) > 0 {
			if r := <-b.got; bytes.Contains(r, []byte("7:command6:answer")) {
				t.Errorf("%s: the 2xx got an answer:\n%s", call, r)
			}
		}
	}
	if open, _, _ := k.tuple(); open != "0" {
		t.Errorf("evo after the calls: %s, want 0", open)
	}
}

// A callee's final failure after its 2xx was answered and relayed does not
// reach the caller and records no delete: the call keeps its media.
func TestG2AnsweredThenFailure(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee := newRawUA(t)
	caller := newUA(t, "", "")
	inv := ringing(t, k, "answered-failure", caller, callee)
	callee.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	callee.reply(inv, "487 Request Terminated", "")
	// A copy of the 2xx sent after the 487 reaches the caller; the 487 does not.
	callee.reply(inv, "200 OK", answerSDP)
	for {
		m := recv(t, caller.got, "the 2xx copy at the caller")
		if bytes.HasPrefix(m, []byte("SIP/2.0 487")) {
			t.Errorf("the caller got\n%s", m)
		}
		if bytes.HasPrefix(m, []byte("SIP/2.0 200")) {
			break
		}
	}
	if d := k.deletes(); len(d) != 0 {
		t.Errorf("deletes after the 487: %v, want none", d)
	}
}

// The callee's 487 and 200 with the lab's spacing, 0 and 0.5 ms, on the
// g2.cfg itself: two workers may take them in either order, so a call
// either drops the 2xx or is confirmed by it with its record open, never
// confirmed with its record settled.
func TestG2FailureThen2xxSpaced(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee := newRawUA(t)
	for i := range 10 {
		call := fmt.Sprintf("spaced-%d", i)
		caller := newUA(t, "", "")
		inv := ringing(t, k, call, caller, callee)
		callee.reply(inv, "487 Request Terminated", "")
		if i%2 == 1 {
			time.Sleep(500 * time.Microsecond) //nolint:forbidigo // half the calls space the 2xx from the 487
		}
		callee.reply(inv, "200 OK", answerSDP)
		first := caller.next(t, "SIP/2.0")
		for bytes.HasPrefix(first, []byte("SIP/2.0 1")) {
			first = caller.next(t, "SIP/2.0")
		}
		confirmed := bytes.HasPrefix(first, []byte("SIP/2.0 200"))
		// After a 487, the 2xx is dropped, or relayed right behind it.
		for deadline := time.Now().Add(5 * time.Second); !confirmed && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) { //nolint:forbidigo // poll interval
			if k.logLines("G2-DROP 2xx-call-deleted tt=callee ci="+call+"\n", "G2-DROP 2xx-no-transaction ci="+call+"\n") != "" {
				break
			}
			confirmed = got2xx(caller.got, deadline)
		}
		if confirmed && len(k.record(call)) == 0 {
			t.Errorf("%s: the caller got the 2xx after %q, and the call's record is settled", call, bytes.SplitN(first, []byte("\r\n"), 2)[0])
		}
	}
}

// got2xx reads what c holds until it is empty or deadline passes, and
// reports whether a 200 was among it.
func got2xx(c chan []byte, deadline time.Time) bool {
	ok := false
	for len(c) > 0 && time.Now().Before(deadline) {
		if bytes.HasPrefix(<-c, []byte("SIP/2.0 200")) {
			ok = true
		}
	}
	return ok
}

// A 487 that tm resends behind a relayed 2xx is read too (#3484).
func TestGot2xx(t *testing.T) {
	c := make(chan []byte, 2)
	c <- []byte("SIP/2.0 200 OK\r\n\r\n")
	c <- []byte("SIP/2.0 487 Request Terminated\r\n\r\n")
	done := make(chan bool)
	go func() { done <- got2xx(c, time.Now().Add(5*time.Second)) }()
	select {
	case ok := <-done:
		if !ok || len(c) != 0 {
			t.Errorf("got2xx = %v with %d messages left, want true with none", ok, len(c))
		}
	case <-time.After(time.Second):
		t.Fatal("got2xx still reading after 1 s")
	}
}

// calleeEnds has the callee on conn, which answered INVITE inv of call id
// with a 2xx under To tag callee that the caller never got, end its leg
// with a BYE (RFC 3261 13.3.1.4), and checks that the call's record
// settles and the tuple counts one call less.
func (k *g2) calleeEnds(conn *net.UDPConn, inv []byte, id string) {
	k.t.Helper()
	before, _, _ := k.tuple()
	c := &call{k: k, id: id, u: &ua{addr: conn.LocalAddr().String(), tag: "callee"}, route: string(recordRoute.FindSubmatch(inv)[1]), cseq: 1}
	if _, err := conn.WriteToUDP([]byte(c.byeFromCallee()), net.UDPAddrFromAddrPort(k.sip)); err != nil {
		k.t.Fatal(err)
	}
	k.settled(id)
	if n, _ := strconv.Atoi(before); n < 1 {
		k.t.Errorf("evo before the callee's BYE: %s, want at least 1", before)
	} else if open, _, _ := k.tuple(); open != strconv.Itoa(n-1) {
		k.t.Errorf("evo after the callee's BYE: %s, want %d", open, n-1)
	}
}

// A call whose database refused its 2xx settles once its callee ends its
// leg: the caller got 500 and holds no session.
func TestG2RefusedCallSettles(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	k.allowDB(false)
	if raw, m := k.invite("refused-settles", "callee@"+u.addr); m.Status != 500 {
		t.Fatalf("INVITE: got\n%s\nwant 500", raw)
	}
	k.allowDB(true)
	k.calleeEnds(u.c, u.next(t, "INVITE"), "refused-settles")
}

// So does a call whose first answer failed, whose caller got no 2xx.
func TestG2FailedAnswerSettles(t *testing.T) {
	b := newNGBackend(t, false)
	b.failAnswer.Store(true)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	caller := newUA(t, "", "")
	caller.send(k, inviteRequest(caller.addr, "failed-answer-settles", "callee@"+u.addr, offer))
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-first-answer-failed tt=callee ci=failed-answer-settles", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	k.calleeEnds(u.c, u.next(t, "INVITE"), "failed-answer-settles")
}
