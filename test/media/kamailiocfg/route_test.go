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
	"crypto/md5"
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// offer is an SDP offer of the v0.1 profile.
const offer = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" +
	"m=audio 40000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=sendrecv\r\n"

// invite sends an initial INVITE for callee with offer, from a socket of
// its own, and returns the first final response, raw and parsed.
func (k *g2) invite(callID, callee string) ([]byte, sipmsg.Message) {
	k.t.Helper()
	return k.inviteSDP(callID, callee, offer)
}

// inviteSDP is invite with the SDP sdp.
func (k *g2) inviteSDP(callID, callee, sdp string) ([]byte, sipmsg.Message) {
	k.t.Helper()
	return k.request("INVITE "+callID, func(me string) string { return inviteRequest(me, callID, callee, sdp) })
}

// inviteRequest is the initial INVITE of callID for callee with sdp, sent
// from me.
func inviteRequest(me, callID, callee, sdp string) string {
	return fmt.Sprintf("INVITE sip:%s SIP/2.0\r\n"+
		"Via: SIP/2.0/UDP %s;branch=z9hG4bK-%s\r\n"+
		"Max-Forwards: 70\r\n"+
		"From: <sip:caller@%s>;tag=f-%s\r\n"+
		"To: <sip:%s>\r\n"+
		"Call-ID: %s\r\n"+
		"CSeq: 1 INVITE\r\n"+
		"Contact: <sip:caller@%s>\r\n"+
		"Content-Type: application/sdp\r\n"+
		"Content-Length: %d\r\n\r\n%s", callee, me, callID, me, callID, callee, callID, me, len(sdp), sdp)
}

// request sends what build makes of the address of a socket of its own,
// and returns the first final response, raw and parsed.
func (k *g2) request(what string, build func(me string) string) ([]byte, sipmsg.Message) {
	k.t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		k.t.Fatal(err)
	}
	k.requests = append(k.requests, c)
	return k.requestFrom(c, what, build)
}

// requestFrom is request from the socket c. It skips responses to another
// request, such as a 2xx of the INVITE sent again, or to another call.
func (k *g2) requestFrom(c *net.UDPConn, what string, build func(me string) string) ([]byte, sipmsg.Message) {
	k.t.Helper()
	k.early = nil
	req := build(c.LocalAddr().String())
	r, err := sipmsg.Parse([]byte(req))
	if err != nil {
		k.t.Fatalf("%s: %v", what, err)
	}
	if _, err := c.WriteToUDP([]byte(req), net.UDPAddrFromAddrPort(k.sip)); err != nil {
		k.t.Fatal(err)
	}
	if k.sent != nil {
		k.sent()
	}
	wait := 10 * time.Second
	if k.untilEarly {
		wait = 3 * time.Second
	}
	if err := c.SetReadDeadline(time.Now().Add(wait)); err != nil {
		k.t.Fatal(err)
	}
	buf := make([]byte, 65535)
	for {
		n, err := c.Read(buf)
		if err != nil && k.untilEarly {
			return nil, sipmsg.Message{}
		}
		if err != nil {
			k.t.Fatalf("%s: no final response: %v", what, err)
		}
		m, err := sipmsg.Parse(buf[:n])
		if err != nil || m.IsRequest || m.CallID != r.CallID || m.CSeqNum != r.CSeqNum || m.CSeqMethod != r.CSeqMethod {
			continue
		}
		if m.Status > 100 && m.Status < 200 {
			k.early = append(k.early, bytes.Clone(buf[:n]))
		}
		if m.Status >= 200 || k.untilEarly && m.Status > 100 {
			return bytes.Clone(buf[:n]), m
		}
	}
}

// A final response to another call that reaches the port, such as a 503
// that Kamailio resends to a socket closed before, is skipped.
func TestRequestFromOtherCall(t *testing.T) {
	k, _ := fakeKamailio(t, "503 Not Ready\r\nCall-ID: other", "486 Busy Here\r\nCall-ID: own")
	if raw, m := k.invite("own", "callee"); m.Status != 486 {
		t.Errorf("the caller got\n%s\nwant 486 of call own", raw)
	}
}

// A UA skips it too.
func TestUAFromOtherCall(t *testing.T) {
	k, _ := fakeKamailio(t, "488 Outside Profile\r\nCall-ID: other", "486 Busy Here\r\nCall-ID: own")
	u := newUA(t, "", "")
	u.send(k, inviteRequest(u.addr, "own", "callee", offer))
	if raw := u.next(t, "SIP/2.0"); !bytes.HasPrefix(raw, []byte("SIP/2.0 486 ")) {
		t.Errorf("the UA got\n%s\nwant 486 of call own", raw)
	}
}

// fakeKamailio is a g2 that answers each INVITE with replies, each a status
// line's end and a Call-ID. The addresses the INVITEs came from go to the
// channel.
func fakeKamailio(t *testing.T, replies ...string) (*g2, chan *net.UDPAddr) {
	t.Helper()
	kam, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kam.Close() })
	callers := make(chan *net.UDPAddr, 1)
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := kam.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if !bytes.HasPrefix(buf[:n], []byte("INVITE ")) {
				continue
			}
			select {
			case callers <- from:
			default:
			}
			for _, r := range replies {
				_, _ = kam.WriteToUDP([]byte("SIP/2.0 "+r+"\r\nRecord-Route: <sip:127.0.0.1;lr>\r\n"+
					"From: <sip:caller@127.0.0.1>;tag=f\r\nTo: <sip:callee>;tag=c\r\nCSeq: 1 INVITE\r\nContent-Length: 0\r\n\r\n"), from)
			}
		}
	}()
	k := &g2{t: t, sip: kam.LocalAddr().(*net.UDPAddr).AddrPort()}
	t.Cleanup(k.closeRequests)
	return k, callers
}

// Kamailio resends a final response that got no ACK, so the port of a
// request or a dial goes to no other socket while Kamailio runs.
func TestRequestHoldsPort(t *testing.T) {
	k, callers := fakeKamailio(t, "200 OK\r\nCall-ID: own")
	u := newUA(t, "", "")
	for name, call := range map[string]func(){
		"request": func() { k.invite("own", "callee") },
		"dial":    func() { k.dial("own", offer, u) },
	} {
		// What is closed at the end of the test that calls is closed here.
		t.Run(name, func(t *testing.T) {
			k.t = t
			call()
		})
		addr := <-callers
		if c, err := net.ListenUDP("udp4", addr); !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("%s: binding %v after it: %v, want EADDRINUSE", name, addr, err)
			if err == nil {
				_ = c.Close()
			}
		}
	}
}

func TestG2InviteBeforeAuthReady(t *testing.T) {
	k := startG2(t, "")
	raw, m := k.invite("not-ready", "callee@127.0.0.1:9")
	if m.Status != 503 || !bytes.Contains(raw, []byte("\r\nRetry-After: 1\r\n")) {
		t.Errorf("INVITE with auth_ready 0: got\n%s\nwant 503 with Retry-After: 1", raw)
	}
	k.kamcmd("pv.shvSet", "auth_ready", "int", "1")
	raw, m = k.invite("ready", "callee@127.0.0.1:9")
	if m.Status != 503 || bytes.Contains(raw, []byte("Retry-After")) {
		t.Errorf("INVITE with auth_ready 1: got\n%s\nwant 503 without Retry-After", raw)
	}
}

// relaySDP is the SDP the fake RTPengine answers an offer with.
const relaySDP = "v=0\r\no=- 1 1 IN IP4 127.0.0.2\r\ns=relay\r\nc=IN IP4 127.0.0.2\r\nt=0 0\r\n" +
	"m=audio 30000 RTP/AVP 0\r\n"

// ngBackend is a fake RTPengine on 127.0.0.1. It answers a ping with
// pong and every other request with relaySDP, or with an error when it
// fails, and passes it on to got, or to deleted when it is a delete.
type ngBackend struct {
	addr    string
	got     chan []byte
	deleted chan []byte
	// failAnswer makes answers fail while offers succeed.
	failAnswer atomic.Bool
	// failOn, when set, makes the requests that hold it fail.
	failOn atomic.Pointer[string]
	// slowOn, when set, delays the reply to the requests that hold it.
	slowOn atomic.Pointer[string]
	// dropOn, when set, leaves the requests that hold it without a reply.
	dropOn atomic.Pointer[string]
}

func newNGBackend(t *testing.T, fail bool) *ngBackend {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	b := &ngBackend{addr: c.LocalAddr().String(), got: make(chan []byte, 8), deleted: make(chan []byte, 8)}
	reply := fmt.Sprintf("d3:sdp%d:%s6:result2:oke", len(relaySDP), relaySDP)
	if fail {
		reply = "d12:error-reason4:test6:result5:errore"
	}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			cookie, req, _ := bytes.Cut(buf[:n], []byte(" "))
			to := b.got
			if bytes.Contains(req, []byte("7:command6:delete")) {
				to = b.deleted
			}
			select {
			case to <- bytes.Clone(req):
			default:
			}
			r := reply
			if bytes.Contains(req, []byte("7:command4:ping")) {
				r = "d6:result4:ponge"
			}
			if b.failAnswer.Load() && bytes.Contains(req, []byte("7:command6:answer")) {
				r = "d12:error-reason4:test6:result5:errore"
			}
			if f := b.failOn.Load(); f != nil && bytes.Contains(req, []byte(*f)) {
				r = "d12:error-reason4:test6:result5:errore"
			}
			if f := b.dropOn.Load(); f != nil && bytes.Contains(req, []byte(*f)) {
				continue
			}
			if f := b.slowOn.Load(); f != nil && bytes.Contains(req, []byte(*f)) {
				time.Sleep(500 * time.Millisecond) //nolint:forbidigo // the fake relay answers late
			}
			_, _ = c.WriteToUDP([]byte(string(cookie)+" "+r), from)
		}
	}()
	return b
}

// sock is the row of the set table that makes b the one member of set.
func (b *ngBackend) sock(set int) string {
	return fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (%d, 'udp:%s');\n", set, b.addr)
}

// open does what the executor does before Kamailio admits a call: it
// creates both counter keys of each set and the evidence keys of each
// candidate's set, Claim UID and epoch, writes the set's key and the list
// of candidates, and sets auth_ready. cands maps a set to its key's value.
func (k *g2) open(cands map[int]string) {
	k.t.Helper()
	var list []string
	for _, s := range slices.Sorted(maps.Keys(cands)) {
		id := "s:" + strconv.Itoa(s)
		k.kamcmd("htable.seti", "admb", id, "0")
		k.kamcmd("htable.seti", "adme", id, "0")
		if f := strings.Split(cands[s], ":"); f[1] == "1" {
			tuple := fmt.Sprintf("s:%d:%s:%s", s, f[2], f[3])
			k.kamcmd("htable.seti", "evt", tuple+":b", "0")
			k.kamcmd("htable.seti", "evt", tuple+":r", "0")
			k.kamcmd("htable.seti", "evo", tuple, "0")
		}
		k.kamcmd("htable.sets", "cand", id, "s:"+cands[s])
		list = append(list, strconv.Itoa(s))
	}
	k.kamcmd("htable.sets", "cand", "s:sets", "s:"+strings.Join(list, ":"))
	k.kamcmd("pv.shvSet", "auth_ready", "int", "1")
}

// value returns what htable.get prints of key in table.
func (k *g2) value(table string, key int) string {
	k.t.Helper()
	got := rpcStructs(k.kamcmd("htable.get", table, "s:"+strconv.Itoa(key)))
	if len(got) != 1 {
		k.t.Fatalf("htable.get %s %d: %v", table, key, got)
	}
	return got[0]["value"]
}

// recv returns what c gets within 5 s.
func recv(t *testing.T, c chan []byte, what string) []byte {
	t.Helper()
	select {
	case b := <-c:
		return b
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s", what)
		return nil
	}
}

// newCallee returns the address of a UA that answers each INVITE with final:
// 486 once per entry of tags, 488 with SDP, 200 with SDP once per To tag in
// tags (tags is callee when empty), 180 and then 487 on a CANCEL, or none (0).
// It passes the INVITE and any CANCEL on to got. With early set, a 183 with
// SDP and the header lines in early comes first.
func newCallee(t *testing.T, early string, final int, tags ...string) (string, chan []byte) {
	if len(tags) == 0 {
		tags = []string{"callee"}
	}
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	got := make(chan []byte, 8)
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			head, _, _ := strings.Cut(string(buf[:n]), "\r\n\r\n")
			cancel := strings.HasPrefix(head, "CANCEL ")
			if !strings.HasPrefix(head, "INVITE ") && !cancel {
				continue
			}
			select {
			case got <- bytes.Clone(buf[:n]):
			default:
			}
			var dialog, to string
			for _, l := range strings.Split(head, "\r\n")[1:] {
				name, _, _ := strings.Cut(l, ":")
				switch strings.ToLower(name) {
				case "via", "from", "call-id", "cseq":
					dialog += l + "\r\n"
				case "to":
					to = l
					dialog += l + ";tag=callee\r\n"
				}
			}
			if cancel {
				_, _ = c.WriteToUDP([]byte("SIP/2.0 200 OK\r\n"+dialog+"Content-Length: 0\r\n\r\n"), from)
				_, _ = c.WriteToUDP([]byte("SIP/2.0 487 Request Terminated\r\n"+strings.Replace(dialog, " CANCEL\r\n", " INVITE\r\n", 1)+
					"Content-Length: 0\r\n\r\n"), from)
				continue
			}
			if early != "" {
				_, _ = c.WriteToUDP([]byte("SIP/2.0 183 Session Progress\r\n"+dialog+early+
					fmt.Sprintf("Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", len(offer), offer)), from)
			}
			switch final {
			case 180:
				_, _ = c.WriteToUDP([]byte("SIP/2.0 180 Ringing\r\n"+dialog+"Content-Length: 0\r\n\r\n"), from)
			case 486:
				for range tags {
					_, _ = c.WriteToUDP([]byte("SIP/2.0 486 Busy Here\r\n"+dialog+"Content-Length: 0\r\n\r\n"), from)
				}
			case 488:
				_, _ = c.WriteToUDP([]byte("SIP/2.0 488 Not Acceptable Here\r\n"+dialog+
					fmt.Sprintf("Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", len(offer), offer)), from)
			case 200:
				for _, tag := range tags {
					d := strings.Replace(dialog, to+";tag=callee", to+";tag="+tag, 1)
					_, _ = c.WriteToUDP([]byte("SIP/2.0 200 OK\r\n"+d+"Contact: <sip:callee@"+c.LocalAddr().String()+">\r\n"+
						fmt.Sprintf("Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", len(offer), offer)), from)
				}
			}
		}
	}()
	return c.LocalAddr().String(), got
}

func TestG2InviteOffer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 486)
	if _, m := k.invite("offer", "callee@"+callee); m.Status != 486 {
		t.Errorf("INVITE to a candidate: final response %d, want the callee's 486", m.Status)
	}
	req := recv(t, b.got, "offer")
	for _, f := range []string{"7:command5:offer", "9:dra-proto1:2", "13:dra-claim-uid7:claim-1", "15:dra-relay-epoch4:ep-1", "14:dra-request-id"} {
		if !bytes.Contains(req, []byte(f)) {
			t.Errorf("the offer has no %s:\n%s", f, req)
		}
	}
	if inv := recv(t, got, "INVITE at the callee"); !bytes.Contains(inv, []byte("s=relay")) {
		t.Errorf("the callee got an INVITE without the relay's SDP:\n%s", inv)
	}
	if nb, ne := k.value("admb", 1), k.value("adme", 1); nb != "1" || ne != "1" {
		t.Errorf("set 1 counted begin %s, end %s; want 1 and 1", nb, ne)
	}
	// The core reply route reads the call's set and dra-* fields here.
	cs := rpcStructs(k.kamcmd("htable.get", "callset", fmt.Sprintf("s:%x", md5.Sum([]byte("offer")))))
	if len(cs) != 1 || !strings.HasPrefix(cs[0]["value"], "1:claim-1:ep-1:") || !strings.HasSuffix(cs[0]["value"], "-1-o") {
		t.Errorf("callset of the call: %v, want 1:claim-1:ep-1:<time>:<request ID>", cs)
	}
}

// A set on the list whose own key says it is no candidate is withdrawn:
// both counts go up, and the call gets neither a dialog nor an offer.
func TestG2InviteWithdraw(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:0:claim-1:ep-1"})
	if _, m := k.invite("withdraw", "callee@127.0.0.1:9"); m.Status != 503 {
		t.Errorf("INVITE to a withdrawn set: final response %d, want 503", m.Status)
	}
	if nb, ne := k.value("admb", 1), k.value("adme", 1); nb != "1" || ne != "1" {
		t.Errorf("set 1 counted begin %s, end %s; want 1 and 1", nb, ne)
	}
	if len(b.got) != 0 {
		t.Errorf("the withdrawn set got an offer:\n%s", <-b.got)
	}
	if dlgs := k.kamcmd("dlg.list"); len(rpcStructs(dlgs)) != 0 {
		t.Errorf("a withdrawn INVITE left a dialog:\n%s", dlgs)
	}
}

// A begin that returns null may or may not have counted, so the call gets
// 503 without an end, and admfault keeps the set from closing.
func TestG2InviteBeginFault(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	// $shtinc returns null on a string.
	k.kamcmd("htable.sets", "admb", "s:1", "s:x")
	if _, m := k.invite("begin-fault", "callee@127.0.0.1:9"); m.Status != 503 {
		t.Errorf("INVITE with a string begin count: final response %d, want 503", m.Status)
	}
	if e := k.value("adme", 1); e != "0" {
		t.Errorf("set 1 counted end %s after a null begin, want 0", e)
	}
	if got := rpcStructs(k.kamcmd("pv.shvGet", "admfault")); len(got) != 1 || got[0]["value"] != "1" {
		t.Errorf("pv.shvGet admfault: %v, want 1", got)
	}
	if len(b.got) != 0 {
		t.Errorf("the set got an offer after a null begin:\n%s", <-b.got)
	}
}

// deletes returns the parameters of the deletes Kamailio recorded, by key,
// whether sent yet or not.
func (k *g2) deletes() map[string]string {
	k.t.Helper()
	// dels first: a key is written to delp before dels, so each key read
	// from dels has its parameters in a later read of delp.
	states := rpcStructs(k.kamcmd("htable.dump", "dels"))
	params := map[string]string{}
	for _, e := range rpcStructs(k.kamcmd("htable.dump", "delp")) {
		params[e["name"]] = e["value"]
	}
	got := map[string]string{}
	for _, e := range states {
		// The dump's slot headers have no name.
		if e["name"] != "" {
			got[e["name"]] = params[e["name"]]
		}
	}
	return got
}

// wantDelete checks the recorded delete of call on set, which carries the
// set's dra-* fields.
func wantDelete(t *testing.T, deletes map[string]string, call string, set int) {
	t.Helper()
	h := fmt.Sprintf("%x", md5.Sum([]byte(call)))
	p := deletes[fmt.Sprintf("%s:%d:ep-%d", h, set, set)]
	if !strings.HasPrefix(p, fmt.Sprintf("%d:claim-%d:ep-%d:%s-1-%d-d:", set, set, set, h, set)) || !strings.HasSuffix(p, ":f-"+call+":"+call) {
		t.Errorf("delete of %s on set %d: %q; recorded: %v", call, set, p, deletes)
	}
}

func TestG2InviteOffersFail(t *testing.T) {
	var extra string
	var backends []*ngBackend
	cands := map[int]string{}
	for s := 1; s <= 4; s++ {
		b := newNGBackend(t, true)
		backends = append(backends, b)
		extra += b.sock(s)
		cands[s] = fmt.Sprintf("1:1:claim-%d:ep-%d", s, s)
	}
	k := startG2(t, extra)
	k.open(cands)
	if _, m := k.invite("offers-fail", "callee@127.0.0.1:9"); m.Status != 503 {
		t.Errorf("INVITE whose offers all fail: final response %d, want 503", m.Status)
	}
	deletes := k.deletes()
	var offered []int
	for i, b := range backends {
		if len(b.got) > 0 {
			offered = append(offered, i+1)
			wantDelete(t, deletes, "offers-fail", i+1)
		}
	}
	if len(offered) != 4 || len(deletes) != 4 {
		t.Errorf("offers to sets %v and %d deletes, want all four of each", offered, len(deletes))
	}
}

// A call connects while any candidate relay has room: with four sets, it
// goes through the free one after three full ones refuse it.
func TestG2InviteFullRelays(t *testing.T) {
	var extra string
	var full []*ngBackend
	cands := map[int]string{}
	for s := 1; s <= 4; s++ {
		b := newNGBackend(t, s < 4)
		if s < 4 {
			full = append(full, b)
		}
		extra += b.sock(s)
		cands[s] = fmt.Sprintf("1:1:claim-%d:ep-%d", s, s)
	}
	k := startG2(t, extra)
	k.open(cands)
	callee, _ := newCallee(t, "", 486)
	// The Call-ID picks the first set to try; find one that tries all three
	// full sets first.
	for i := range 20 {
		call := fmt.Sprintf("full-%d", i)
		if _, m := k.invite(call, "callee@"+callee); m.Status != 486 {
			t.Fatalf("INVITE %s: final response %d, want the callee's 486", call, m.Status)
		}
		refused := 0
		for _, b := range full {
			if len(b.got) > 0 {
				refused++
			}
			for len(b.got) > 0 {
				<-b.got
			}
		}
		if refused == 3 {
			return
		}
	}
	t.Fatal("no Call-ID tried the three full sets first")
}

// shortTries makes each of the module's five tries of a request wait 500 ms
// for a reply, in place of 1 s, for a test that waits them out.
const shortTries = "modparam(\"rtpengine\", \"rtpengine_tout_ms\", 500)\n"

// An offer that gets no reply has kept the caller waiting for the module's
// retries already, so the call gets 503 without trying another set.
func TestG2InviteOfferTimeout(t *testing.T) {
	var extra string
	var backends []*ngBackend
	for s := 1; s <= 2; s++ {
		b := newNGBackend(t, false)
		b.dropOn.Store(new("7:command5:offer"))
		backends = append(backends, b)
		extra += b.sock(s)
	}
	k := startG2(t, extra+shortTries)
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	start := time.Now()
	if _, m := k.invite("offer-timeout", "callee@127.0.0.1:9"); m.Status != 503 {
		t.Errorf("INVITE whose offer gets no reply: final response %d, want 503", m.Status)
	}
	if d := time.Since(start); d > 4500*time.Millisecond {
		t.Errorf("503 after %v, want about 2.5 s", d)
	}
	if a, b := len(backends[0].got) > 0, len(backends[1].got) > 0; a == b {
		t.Errorf("sets that got an offer: set 1 %v, set 2 %v; want exactly one", a, b)
	}
}

func TestG2InviteReselect(t *testing.T) {
	bad, good := newNGBackend(t, true), newNGBackend(t, false)
	k := startG2(t, bad.sock(1)+good.sock(2))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	callee, got := newCallee(t, "", 486)
	// The Call-ID picks the first set to try; find one that picks set 1.
	for i := range 20 {
		call := fmt.Sprintf("reselect-%d", i)
		if _, m := k.invite(call, "callee@"+callee); m.Status != 486 {
			t.Fatalf("INVITE %s: final response %d, want the callee's 486", call, m.Status)
		}
		if inv := recv(t, got, "INVITE at the callee"); !bytes.Contains(inv, []byte("s=relay")) {
			t.Fatalf("INVITE %s reached the callee without the relay's SDP:\n%s", call, inv)
		}
		if offer := recv(t, good.got, "offer to set 2"); !bytes.Contains(offer, []byte("13:dra-claim-uid7:claim-2")) {
			t.Fatalf("the offer to set 2 has not its Claim UID:\n%s", offer)
		}
		if len(bad.got) == 0 {
			continue
		}
		wantDelete(t, k.deletes(), call, 1)
		return
	}
	t.Fatal("no Call-ID started at set 1")
}

func TestG2InviteProfile(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	for name, sdp := range map[string]string{
		"two m-lines": offer + "m=video 40002 RTP/AVP 96\r\n",
		"G.722":       strings.Replace(offer, "RTP/AVP 0", "RTP/AVP 9", 1),
		"IPv6":        strings.Replace(offer, "c=IN IP4 127.0.0.1", "c=IN IP6 ::1", 1),
		"rtcp-mux":    offer + "a=rtcp-mux\r\n",
		"ICE ufrag":   offer + "a=ice-ufrag:abcd\r\n",
		"ICE pwd":     offer + "a=ice-pwd:0123456789abcdef012345\r\n",
		"SDES":        sdes,
		"key on AVP":  strings.Replace(sdes, "RTP/SAVP", "RTP/AVP", 1),
		"bare crypto": offer + "a=crypto\r\n",
		"too large":   offer + strings.Repeat("a=x-pad:0123456789\r\n", 30),
	} {
		if _, m := k.inviteSDP("profile-"+strings.ReplaceAll(name, " ", "-"), "callee@127.0.0.1:9", sdp); m.Status != 488 {
			t.Errorf("%s: final response %d, want 488", name, m.Status)
		}
	}
	if len(b.got) != 0 || k.value("admb", 1) != "0" {
		t.Errorf("a refused offer reached set 1: %d offers, begin count %s", len(b.got), k.value("admb", 1))
	}
}

// The route lets an offer through only while the request Kamailio sends
// the gate fits its 1117 bytes: the SDP, Call-ID and From tag may take 685
// bytes, less what WITH_SRTP's or WITH_DTLS's flags and a forked offer's via-branch add.
// WITH_ROLLBACK's track-state is only in a re-INVITE's offer.
func TestG2InviteOfferSize(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		name string
		cfg  []byte
		lim  int
	}{
		{"plain", strict(kamailio.G2), 685},
		{"srtp", strict(srtpCfg), 637},
		{"dtls", strict(dtlsCfg), 672},
		{"fork", strict(forkCfg), 622},
		{"rollback", strict(rollbackCfg), 685},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, v.cfg, uaList, b.sock(123456789))
			// A Claim UID and an epoch as long as real ones.
			k.open(map[int]string{123456789: "1:1:0f8e2b1c-7d4a-4c5e-9b3f-2a6d1e0c9b8a:ep-e4978ddd56e7fc21ffccff0123"})
			callee, _ := newCallee(t, "", 486)
			if v.name == "fork" {
				other, _ := newCallee(t, "", 486)
				k.kamcmd("htable.sets", "fork", "s:sip:callee@"+callee, "s:sip:callee@"+other)
			}
			// sdp pads offer so that it, call and its From tag take n bytes.
			sdp := func(call string, n int) string {
				return offer + "a=x-pad:" + strings.Repeat("0", n-len(offer)-len(call)-len("f-"+call)-10) + "\r\n"
			}
			if _, m := k.inviteSDP("offer-size-over", "callee@"+callee, sdp("offer-size-over", v.lim+1)); m.Status != 488 {
				t.Errorf("offer of %d bytes: final response %d, want 488", v.lim+1, m.Status)
			}
			call := "offer-size-0123456789"
			k.inviteSDP(call, "callee@"+callee, sdp(call, v.lim))
			req := recv(t, b.got, "offer")
			for len(b.got) > 0 {
				if r := <-b.got; len(r) > len(req) {
					req = r
				}
			}
			// The cookie (23 bytes in the lab) and its space are not in req;
			// the CSeq here has 1 digit of up to 10, the source address 9 of
			// up to 15.
			if n := len(req) + 24 + 9 + 6; n > 1117 {
				t.Errorf("an offer of %d bytes makes a request of up to %d bytes, more than the gate's 1117:\n%s", v.lim, n, req)
			} else {
				t.Logf("an offer of %d bytes makes a request of up to %d bytes", v.lim, n)
			}
		})
	}
}

// A restore sends the recorded flags, WITH_SRTP's too, but no via-branch:
// a 2xx whose offer or answer, with the Call-ID and tags, takes more than
// 684 bytes, less WITH_SRTP's 48 or WITH_DTLS's 13, gets 500, and WITH_FORK takes nothing off.
func TestG2RestoreSize(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		name string
		cfg  []byte
		lim  int
	}{
		{"plain", strict(kamailio.G2), 684},
		{"srtp", strict(srtpCfg), 636},
		{"dtls", strict(dtlsCfg), 671},
		{"fork", strict(forkCfg), 684},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, v.cfg, uaList, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			for _, n := range []int{v.lim, v.lim + 1} {
				call := fmt.Sprintf("restore-size-%d", n)
				// A To tag of 2 bytes, which the first answer's own
				// check takes twice (TestG2AnswerSize).
				pad := n - len(answerSDP) - len(call) - len("f-"+call) - len("tt") - len("a=x-pad:\r\n")
				u := newUA(t, "tt", answerSDP+"a=x-pad:"+strings.Repeat("0", pad)+"\r\n")
				want := 200
				if n > v.lim {
					want = 500
				}
				if raw, m := k.invite(call, "callee@"+u.addr); m.Status != want {
					t.Errorf("answer, Call-ID and tags of %d bytes: got\n%s\nwant %d", n, raw, want)
				}
			}
			// An offer, Call-ID and From tag of 622 bytes, which route[PROFILE]
			// takes with any of the three, and a To tag of the rest.
			for _, n := range []int{v.lim, v.lim + 1} {
				call := fmt.Sprintf("restore-offer-%d", n)
				pad := 622 - len(offer) - len(call) - len("f-"+call) - len("a=x-pad:\r\n")
				u := newUA(t, strings.Repeat("t", n-622), answerSDP)
				want := 200
				if n > v.lim {
					want = 500
				}
				if raw, m := k.inviteSDP(call, "callee@"+u.addr, offer+"a=x-pad:"+strings.Repeat("0", pad)+"\r\n"); m.Status != want {
					t.Errorf("offer, Call-ID and tags of %d bytes: got\n%s\nwant %d", n, raw, want)
				}
			}
		})
	}
}

// The first answer's request names the To tag twice and, in a forked call,
// the branch: a 2xx whose answer, Call-ID, From tag and the To tag twice
// take more than 688 bytes, less WITH_SRTP's 48 or WITH_DTLS's 13 and a forked call's 63,
// gets 500, and one at the limit makes a request that fits the gate.
func TestG2AnswerSize(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		name string
		cfg  []byte
		lim  int
	}{
		{"plain", strict(kamailio.G2), 688},
		{"srtp", strict(srtpCfg), 640},
		{"dtls", strict(dtlsCfg), 675},
		{"fork", strict(forkCfg), 625},
		{"srtp fork", strict(append([]byte("#!define WITH_FORK\n"), srtpCfg...)), 577},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, v.cfg, uaList, b.sock(123456789))
			k.open(map[int]string{123456789: "1:1:0f8e2b1c-7d4a-4c5e-9b3f-2a6d1e0c9b8a:ep-e4978ddd56e7fc21ffccff0123"})
			tag := strings.Repeat("t", 64)
			for _, n := range []int{v.lim + 1, v.lim} {
				call := fmt.Sprintf("answer-size-%d", n)
				pad := n - len(answerSDP) - len(call) - len("f-"+call) - 2*len(tag) - len("a=x-pad:\r\n")
				u := newUA(t, tag, answerSDP+"a=x-pad:"+strings.Repeat("0", pad)+"\r\n")
				if strings.HasSuffix(v.name, "fork") {
					other, _ := newCallee(t, "", 486)
					k.kamcmd("htable.sets", "fork", "s:sip:callee@"+u.addr, "s:sip:callee@"+other)
				}
				want := 200
				if n > v.lim {
					want = 500
				}
				if raw, m := k.invite(call, "callee@"+u.addr); m.Status != want {
					t.Errorf("answer, Call-ID and tags of %d bytes: got\n%s\nwant %d", n, raw, want)
				}
			}
			var req []byte
			for len(b.got) > 0 {
				if r := <-b.got; bytes.Contains(r, []byte("7:command6:answer")) && bytes.Contains(r, []byte(fmt.Sprintf("answer-size-%d", v.lim))) {
					req = r
				}
			}
			// The cookie, CSeq and source address as in TestG2InviteOfferSize.
			if n := len(req) + 24 + 9 + 6; req == nil || n > 1117 {
				t.Errorf("answer at the limit: %d bytes at the gate, want at most 1117:\n%s", n, req)
			} else {
				t.Logf("answer at the limit: %d bytes at the gate", n)
			}
		})
	}
}

// A re-INVITE's answer request is the first answer's without a branch: a
// 2xx whose answer, Call-ID, From tag and the To tag twice take more than
// 688 bytes, less WITH_SRTP's 48, ends the call with 500 to the re-INVITE
// and a BYE to each side, and one at the limit is answered and fits the
// gate. With a short To tag, the record's 684 bytes, less 48, bound the
// answer, Call-ID and tags first.
func TestG2ReinviteAnswerSize(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("t", 64)
	for _, v := range []struct {
		name, tag string
		cfg       []byte
		lim       int // of the answer, Call-ID, From tag and tag, the tag twice if long
	}{
		{"plain", long, strict(kamailio.G2), 688},
		{"srtp", long, strict(srtpCfg), 640},
		{"dtls", long, strict(dtlsCfg), 675},
		{"plain short tag", "tt", strict(kamailio.G2), 684},
		{"srtp short tag", "tt", strict(srtpCfg), 636},
		// A forked call's re-INVITE answer has no via-branch.
		{"fork", long, strict(forkCfg), 688},
	} {
		t.Run(v.name, func(t *testing.T) {
			m := newNGModel(t)
			k := startCfg(t, v.cfg, uaList, m.sock(123456789))
			// A Claim UID and an epoch as long as real ones.
			k.open(map[int]string{123456789: "1:1:0f8e2b1c-7d4a-4c5e-9b3f-2a6d1e0c9b8a:ep-e4978ddd56e7fc21ffccff0123"})
			tags := 2 * len(v.tag)
			if v.tag != long {
				tags = len(v.tag)
			}
			for _, n := range []int{v.lim, v.lim + 1} {
				id := fmt.Sprintf("reinvite-answer-%d", n)
				pad := n - len(held) - len(id) - len("f-"+id) - tags - len("a=x-pad:\r\n")
				caller, callee := newUA(t, "", ""), newUA(t, v.tag, answerSDP)
				callee.re.Store(200)
				callee.reSDP.Store(new(held + "a=x-pad:" + strings.Repeat("0", pad) + "\r\n"))
				if v.name == "fork" {
					other, _ := newCallee(t, "", 486)
					k.kamcmd("htable.sets", "fork", "s:sip:callee@"+callee.addr, "s:sip:callee@"+other)
				}
				c := k.dialFrom(caller, id, callee)
				c.ack()
				callee.next(t, "ACK")
				c.cseq++
				caller.send(k, c.in("INVITE", caller.addr, hold))
				callee.next(t, "INVITE")
				rid := fmt.Sprintf("%x-%d-%s-a", md5.Sum([]byte(id)), c.cseq, v.tag)
				if n == v.lim {
					caller.next(t, "SIP/2.0 200")
					// The cookie, CSeq and source address as in TestG2InviteOfferSize.
					if req := m.next(t, "answer", rid); len(req)+24+9+6 > 1117 {
						t.Errorf("answer at the limit: %d bytes at the gate, want at most 1117:\n%s", len(req)+24+9+6, req)
					} else {
						t.Logf("answer at the limit: %d bytes at the gate", len(req)+24+9+6)
					}
					if !m.session(id) {
						t.Errorf("no session of %s after an answer at the limit", id)
					}
					continue
				}
				caller.next(t, "SIP/2.0 500")
				callee.next(t, "BYE")
				caller.next(t, "BYE")
				size := n + 2*len(v.tag) - tags
				if err := g0a.WaitLog(t.Context(), k.rt, k.name, fmt.Sprintf("G2-DROP reinvite-2xx-too-long rid=%s size=%d", rid, size), 10*time.Second); err != nil {
					t.Error(err)
				}
				m.noSession(t, id, 6*time.Second)
			}
		})
	}
}

// A re-INVITE's 2xx without SDP, or with SRTP outside the profile, ends the
// call as a too large one does: the caller gets 500 and no 200, each side a
// BYE, and the relay's session goes.
func TestG2ReinviteAnswerRefused(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		name, offer, answer, drop string
		cfg                       []byte
	}{
		{"no-sdp", offer, "", "no-sdp", kamailio.G2},
		{"srtp", sdes, strings.Replace(sdes, "_80 ", "_32 ", 1), "answer-keys", srtpCfg},
		{"dtls", dtls, answerSDP, "answer-keys", dtlsCfg},
	} {
		t.Run(v.name, func(t *testing.T) {
			m := newNGModel(t)
			k := startCfg(t, v.cfg, uaList, m.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			id := "reinvite-" + v.name
			caller, callee := newUA(t, "", ""), newUA(t, "callee", strings.NewReplacer("o=- 1 1", "o=- 2 1", "actpass", "active").Replace(v.offer))
			callee.re.Store(200)
			callee.reSDP.Store(new(v.answer))
			caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, v.offer))
			resp := caller.next(t, "SIP/2.0 200")
			c := &call{k: k, id: id, u: callee, from: caller.c, route: string(recordRoute.FindSubmatch(resp)[1]), cseq: 1}
			c.ack()
			callee.next(t, "ACK")
			if !m.session(id) {
				t.Fatalf("no session of %s after its 200", id)
			}
			c.cseq++
			caller.send(k, c.in("INVITE", caller.addr, strings.Replace(v.offer, "a=sendrecv", "a=sendonly", 1)))
			callee.next(t, "INVITE")
			for {
				r := recv(t, caller.got, "500 at the caller")
				if bytes.HasPrefix(r, []byte("SIP/2.0 200")) {
					t.Fatalf("the caller got\n%s", r)
				}
				if bytes.HasPrefix(r, []byte("SIP/2.0 500")) {
					break
				}
			}
			callee.next(t, "BYE")
			caller.next(t, "BYE")
			rid := fmt.Sprintf("%x-%d-callee-a", md5.Sum([]byte(id)), c.cseq)
			if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP reinvite-2xx-"+v.drop+" rid="+rid+"\n", 10*time.Second); err != nil {
				t.Error(err)
			}
			m.noSession(t, id, 6*time.Second)
		})
	}
}

// A re-INVITE's offer also carries the To tag, which the size check counts,
// and with WITH_ROLLBACK the flag track-state: one byte over the limit gets
// 488, and an offer at the limit makes a request that fits the gate, with
// room for its restore's record version.
func TestG2ReinviteOfferSize(t *testing.T) {
	t.Parallel()
	for _, v := range []struct {
		name string
		cfg  []byte
		lim  int
	}{
		{"plain", strict(kamailio.G2), 676},
		{"srtp", strict(srtpCfg), 628},
		{"dtls", strict(dtlsCfg), 663},
		{"rollback", strict(rollbackCfg), 671},
		{"srtp rollback", strict(append([]byte("#!define WITH_ROLLBACK\n"), srtpCfg...)), 623},
		{"dtls rollback", strict(append([]byte("#!define WITH_ROLLBACK\n"), dtlsCfg...)), 663},
	} {
		t.Run(v.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, v.cfg, uaList, b.sock(123456789))
			k.open(map[int]string{123456789: "1:1:0f8e2b1c-7d4a-4c5e-9b3f-2a6d1e0c9b8a:ep-e4978ddd56e7fc21ffccff0123"})
			call, tag := "reinvite-size-0123456789", strings.Repeat("t", 64)
			// sdp pads offer so that it, call and both tags take n bytes.
			sdp := func(n int) string {
				n -= len(call) + len("f-"+call) + len(tag)
				return offer + "a=x-pad:" + strings.Repeat("0", n-len(offer)-len("a=x-pad:\r\n")) + "\r\n"
			}
			u := newUA(t, tag, answerSDP)
			u.re.Store(200)
			c := k.dial(call, offer, u)
			recv(t, b.got, "offer")
			recv(t, b.got, "answer")
			if _, m := c.send("INVITE", sdp(v.lim+1)); m.Status != 488 {
				t.Errorf("re-INVITE of %d bytes: final response %d, want 488", v.lim+1, m.Status)
			}
			if raw, m := c.send("INVITE", sdp(v.lim)); m.Status != 200 {
				t.Fatalf("re-INVITE of %d bytes: got\n%s\nwant 200", v.lim, raw)
			}
			c.ack()
			req := recv(t, b.got, "offer of the re-INVITE")
			recv(t, b.got, "answer of the re-INVITE")
			// The cookie, CSeq and source address as in TestG2InviteOfferSize.
			if n := len(req) + 24 + 9 + 6; n > 1117 {
				t.Errorf("re-INVITE of %d bytes: %d bytes at the gate, want at most 1117:\n%s", v.lim, n, req)
			} else {
				t.Logf("re-INVITE of %d bytes: %d bytes at the gate", v.lim, n)
			}
		})
	}
}

// A restore names the record's version, one more for each exchange: a
// re-INVITE at the limit, recorded as version 12, is restored within the
// gate's 1117 bytes even counted with a version of 10 digits.
func TestG2RestoreVersion(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, strict(kamailio.G2), uaList, b.sock(123456789))
	k.open(map[int]string{123456789: "1:1:0f8e2b1c-7d4a-4c5e-9b3f-2a6d1e0c9b8a:ep-e4978ddd56e7fc21ffccff0123"})
	call, tag := "reinvite-size-0123456789", strings.Repeat("t", 64)
	sdp := func(n int) string {
		n -= len(call) + len("f-"+call) + len(tag)
		return offer + "a=x-pad:" + strings.Repeat("0", n-len(offer)-len("a=x-pad:\r\n")) + "\r\n"
	}
	u := newUA(t, tag, answerSDP)
	u.re.Store(200)
	c := k.dial(call, offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	for i := range 11 {
		s := offer
		if i == 10 {
			if _, m := c.send("INVITE", sdp(677)); m.Status != 488 {
				t.Errorf("re-INVITE of 677 bytes: final response %d, want 488", m.Status)
			}
			s = sdp(676)
		}
		if raw, m := c.send("INVITE", s); m.Status != 200 {
			t.Fatalf("re-INVITE %d: got\n%s\nwant 200", i, raw)
		}
		c.ack()
		recv(t, b.got, "offer of the re-INVITE")
		recv(t, b.got, "answer of the re-INVITE")
	}
	u.re.Store(488)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Fatalf("hold re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	recv(t, b.got, "offer of the hold re-INVITE")
	req := recv(t, b.got, "restore's offer")
	_, v, _ := strings.Cut(ngField(req, "dra-request-id"), "-v")
	v, _, _ = strings.Cut(v, "-")
	// The cookie and source address as in TestG2InviteOfferSize, and the
	// CSeq and the version at 10 digits.
	n := len(req) + 24 + 10 - len(strconv.Itoa(c.cseq)) + 6 + 10 - len(v)
	if v != "12" || n > 1117 {
		t.Errorf("restore's offer of version %s: %d bytes at the gate, want version 12 and at most 1117:\n%s", v, n, req)
	}
	t.Logf("restore's offer of version %s: %d bytes at the gate", v, n)
}

// An unreliable 183 reaches the caller without its SDP; a reliable one does
// not reach it at all.
func TestG2EarlyAnswer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	// Without a final response, the 183 cannot lose a race with it in tm.
	k.untilEarly = true
	callee, _ := newCallee(t, "X-Early: 1\r\n", 0)
	if raw, m := k.invite("early-unreliable", "callee@"+callee); m.Status != 183 || len(m.Body) != 0 || m.ContentType != "" {
		t.Errorf("unreliable 183 reached the caller as\n%s\nwant a 183 without body or Content-Type", raw)
	}
	callee, _ = newCallee(t, "Require: 100rel\r\nRSeq: 1\r\n", 0)
	if raw, _ := k.invite("early-reliable", "callee@"+callee); raw != nil {
		t.Errorf("a reliable 183 reached the caller:\n%s", raw)
	}
	k.untilEarly = false
	// A final failure with SDP reaches the caller without it.
	callee, _ = newCallee(t, "", 488)
	if raw, m := k.invite("failure-sdp", "callee@"+callee); m.Status != 488 || len(m.Body) != 0 || m.ContentType != "" {
		t.Errorf("a 488 with SDP reached the caller as\n%s\nwant a 488 without body or Content-Type", raw)
	}
}

// The callee's 2xx reaches the caller with the relay's answer, sent with
// the set's dra-* fields.
func TestG2Answer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 200)
	raw, m := k.invite("answer", "callee@"+callee)
	if m.Status != 200 || !bytes.Contains(raw, []byte("s=relay")) {
		t.Errorf("the caller got\n%s\nwant a 200 with the relay's SDP", raw)
	}
	recv(t, b.got, "offer")
	req := recv(t, b.got, "answer")
	for _, f := range []string{"7:command6:answer", "9:dra-proto1:2", "13:dra-claim-uid7:claim-1", "15:dra-relay-epoch4:ep-1", "-callee-a"} {
		if !bytes.Contains(req, []byte(f)) {
			t.Errorf("the answer has no %s:\n%s", f, req)
		}
	}
	// The caller got a 2xx, which end-calls checks for.
	if tc := rpcStructs(k.kamcmd("htable.get", "ans", fmt.Sprintf("s:%x:tc", md5.Sum([]byte("answer"))))); len(tc) != 1 || tc[0]["value"] != "1" {
		t.Errorf("ans tc of the call: %v, want 1", tc)
	}
}

// A retransmitted 2xx is answered again with the same request ID, which the
// gate answers from its cache.
func TestG2AnswerRetransmission(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 200, "callee", "callee")
	k.invite("answer-again", "callee@"+callee)
	recv(t, b.got, "offer")
	first := recv(t, b.got, "answer")
	var again []byte
	select {
	case again = <-b.got:
	case <-time.After(5 * time.Second):
		t.Fatalf("no second answer; Kamailio logged:\n%s", k.logLines("G2-", "ERROR"))
	}
	// The same request ID lets the gate answer the copy from its cache,
	// without RTPengine.
	id := regexp.MustCompile(`14:dra-request-id[0-9]+:[^:]*-callee-a`)
	if a, b := id.Find(first), id.Find(again); a == nil || !bytes.Equal(a, b) {
		t.Errorf("request IDs %q and %q, want one ending in -callee-a for both", a, b)
	}
}

// A copy of an answered 2xx is answered again and reaches the caller only
// when it comes from the callee's address with the callee's SDP.
func TestG2AnswerCopies(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, "answer-copies", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	for i, send := range []func(){
		func() { newRawUA(t).reply(inv, "200 OK", answerSDP) },
		func() { callee.reply(inv, "200 OK", strings.ReplaceAll(answerSDP, "127.0.0.1", "127.0.0.9")) },
	} {
		send()
		if !eventually(func() bool { return strings.Count(k.logLines("G2-DROP"), "2xx-copy-differs") == i+1 }) {
			t.Fatalf("copy %d: no G2-DROP 2xx-copy-differs; Kamailio logged:\n%s", i, k.logLines("G2-"))
		}
	}
	callee.reply(inv, "200 OK", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP reply-no-transaction rs=200 ", 10*time.Second); err != nil {
		t.Fatalf("copy without SDP: %v\nKamailio logged:\n%s", err, k.logLines("G2-"))
	}
	if got := relayed(b, 2*time.Second); len(got) != 0 {
		t.Errorf("the relay got\n%s", got)
	}
	for len(caller.got) > 0 {
		if m := <-caller.got; bytes.HasPrefix(m, []byte("SIP/2.0 200")) {
			t.Errorf("the caller got\n%s", m)
		}
	}
	callee.reply(inv, "200 OK", answerSDP)
	recv(t, b.got, "the copy's answer")
	if m := caller.next(t, "SIP/2.0 200"); !bytes.HasSuffix(m, []byte(relaySDP)) {
		t.Errorf("the caller got\n%s\nwant the relay's SDP", m)
	}
	if log := k.settledLog("G2-DROP"); strings.Count(log, "2xx-copy-differs") != 2 || strings.Count(log, "\n") != 3 {
		t.Errorf("want one G2-DROP for each of the three copies; Kamailio logged:\n%s", log)
	}
}

// A 2xx without SDP whose Call-ID, CSeq and To tag have an answer is
// dropped as a copy, also when it matches its transaction; the callee's
// 1xx and failure under that key still reach the caller.
func TestG2AnsweredKeyWithoutSDP(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, "answered-key", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	k.kamcmd("htable.sets", "ans", fmt.Sprintf("s:%x:1:callee", md5.Sum([]byte("answered-key"))), "s:udp:127.0.0.1:9:0")
	callee.reply(inv, "180 Ringing", "")
	caller.next(t, "SIP/2.0 180")
	callee.reply(inv, "200 OK\r\nContact: <sip:callee@"+callee.addr+">", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-copy-differs tt=callee ci=answered-key", 10*time.Second); err != nil {
		t.Fatalf("%v\nKamailio logged:\n%s", err, k.logLines("G2-"))
	}
	callee.reply(inv, "486 Busy Here", "")
	for {
		m := recv(t, caller.got, "486 Busy Here at the caller")
		if bytes.HasPrefix(m, []byte("SIP/2.0 200")) {
			t.Fatalf("the caller got\n%s", m)
		}
		if bytes.HasPrefix(m, []byte("SIP/2.0 486")) {
			break
		}
	}
}

// A first 2xx without SDP fails the call: the caller gets 500, the call's
// delete is recorded, and the call settles once its callee ends its leg.
// The next call is answered.
func TestG2FirstAnswerWithoutSDP(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, "no-sdp-answer", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "200 OK\r\nContact: <sip:callee@"+callee.addr+">", "")
	for {
		m := recv(t, caller.got, "500 at the caller")
		if bytes.HasPrefix(m, []byte("SIP/2.0 200")) {
			t.Fatalf("the caller got\n%s", m)
		}
		if bytes.HasPrefix(m, []byte("SIP/2.0 500")) {
			break
		}
	}
	wantDelete(t, k.deletes(), "no-sdp-answer", 1)
	if v := k.dump("ans")[fmt.Sprintf("%x:tc", md5.Sum([]byte("no-sdp-answer")))]; v != "0" {
		t.Errorf("ans tc %q after the 500, want 0", v)
	}
	k.calleeEnds(callee.c, inv.b, "no-sdp-answer")
	u := newUA(t, "callee", answerSDP)
	if raw, m := k.invite("after-no-sdp", "callee@"+u.addr); m.Status != 200 {
		t.Errorf("the next call: got\n%s\nwant 200", raw)
	}
}

// A 2xx of a known call that matches no transaction, and whose To tag was
// never answered, is dropped with its reason logged and gets no answer.
func TestG2AnswerNoTransaction(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	k.invite("late-2xx", "callee@"+callee)
	recv(t, b.got, "offer")
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	reply := fmt.Sprintf("SIP/2.0 200 OK\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK-none\r\n"+
		"Via: SIP/2.0/UDP 127.0.0.1:9;branch=z9hG4bK-caller\r\nFrom: <sip:caller@127.0.0.1>;tag=f-late\r\n"+
		"To: <sip:callee@127.0.0.1>;tag=late\r\nCall-ID: late-2xx\r\nCSeq: 1 INVITE\r\n"+
		"Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", k.sip, len(offer), offer)
	if _, err := c.WriteToUDP([]byte(reply), net.UDPAddrFromAddrPort(k.sip)); err != nil {
		t.Fatal(err)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-no-transaction ci=late-2xx", 10*time.Second); err != nil {
		t.Error(err)
	}
	if len(b.got) != 0 {
		t.Errorf("a 2xx without a transaction got an answer:\n%s", <-b.got)
	}
}

// A 1xx, a final failure or a 2xx without SDP that matches no INVITE
// transaction is dropped with its reason logged; the callee's own replies
// reach the caller.
func TestG2ReplyNoTransaction(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, "reply-no-trans", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "180 Ringing", "")
	caller.next(t, "SIP/2.0 180")
	m := topVia.FindSubmatch(inv.b)
	if m == nil {
		t.Fatalf("no branch in\n%s", inv.b)
	}
	other := rawMsg{bytes.Replace(inv.b, m[1], []byte("z9hG4bK-none"), 1), inv.from}
	for i, status := range []string{"180 Other", "486 Other", "200 Other"} {
		newRawUA(t).reply(other, status, "")
		if !eventually(func() bool { return strings.Count(k.logLines("G2-DROP"), "reply-no-transaction") == i+1 }) {
			t.Fatalf("%s: no G2-DROP reply-no-transaction; Kamailio logged:\n%s", status, k.logLines("G2-"))
		}
	}
	callee.reply(inv, "486 Busy Here", "")
	for {
		m := recv(t, caller.got, "486 Busy Here at the caller")
		if bytes.Contains(m, []byte(" Other\r\n")) {
			t.Errorf("the caller got\n%s", m)
		}
		if bytes.HasPrefix(m, []byte("SIP/2.0 486 Busy Here")) {
			break
		}
	}
	if log := k.settledLog("G2-DROP"); strings.Count(log, "\n") != 3 {
		t.Errorf("want one G2-DROP for each reply; Kamailio logged:\n%s", log)
	}
}

// A final failure from the callee's own address that matches no INVITE
// transaction records nothing for the call, and its 2xx still reaches the
// caller.
func TestG2NoTransactionFailureRecordsNothing(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, callee := newUA(t, "", ""), newRawUA(t)
	caller.send(k, inviteRequest(caller.addr, "failure-no-trans", "callee@"+callee.addr, offer))
	inv := callee.next(t, "INVITE ")
	callee.reply(inv, "180 Ringing", "")
	caller.next(t, "SIP/2.0 180")
	m := topVia.FindSubmatch(inv.b)
	if m == nil {
		t.Fatalf("no branch in\n%s", inv.b)
	}
	callee.reply(rawMsg{bytes.Replace(inv.b, m[1], []byte("z9hG4bK-none"), 1), inv.from}, "486 Other", "")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP reply-no-transaction rs=486 ", 10*time.Second); err != nil {
		t.Fatalf("%v\nKamailio logged:\n%s", err, k.logLines("G2-"))
	}
	if d := k.deletes(); len(d) != 0 {
		t.Errorf("deletes after the 486: %v, want none", d)
	}
	if rec := k.record("failure-no-trans"); rec["ee"] != "" || rec["ep"] == "s" {
		t.Errorf("record after the 486: %v, want no ee and not settled", rec)
	}
	callee.reply(inv, "200 OK", answerSDP)
	caller.next(t, "SIP/2.0 200")
}

// A dropped 2xx with SDP that matches no INVITE transaction does not
// confirm the call, so the callee's failure then ends it, with either kind of
// line for the callee in the UA list. One of a Call-ID with no call leaves
// nothing in ans.
func TestG2NoTransaction2xxRecordsNothing(t *testing.T) {
	t.Run("port line", func(t *testing.T) { noTransaction2xx(t, uaList, newRawUA(t)) })
	t.Run("IP line", func(t *testing.T) {
		noTransaction2xx(t, uaList+"2 127.0.0.2 32 0\n", newRawUAOn(t, net.IPv4(127, 0, 0, 2)))
	})
}

func noTransaction2xx(t *testing.T, list string, callee *rawUA) {
	b := newNGBackend(t, false)
	k := startCfg(t, kamailio.G2, list, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	caller, stray := newUA(t, "", ""), newRawUAOn(t, callee.c.LocalAddr().(*net.UDPAddr).IP)
	inv := ringing(t, k, "no-trans-2xx", caller, callee)
	m := topVia.FindSubmatch(inv.b)
	if m == nil {
		t.Fatalf("no branch in\n%s", inv.b)
	}
	other := rawMsg{bytes.Replace(inv.b, m[1], []byte("z9hG4bK-none"), 1), inv.from}
	for _, call := range []string{"no-trans-2xx", "no-such-call"} {
		stray.reply(rawMsg{bytes.ReplaceAll(other.b, []byte("no-trans-2xx"), []byte(call)), other.from}, "200 OK", answerSDP)
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-no-transaction ci="+call+"\n", 10*time.Second); err != nil {
			t.Fatalf("%v\nKamailio logged:\n%s", err, k.logLines("G2-"))
		}
	}
	if rec := k.record("no-trans-2xx"); rec["cf"] != "" {
		t.Errorf("record after the 200: %v, want no cf", rec)
	}
	ans := k.dump("ans")
	if v := ans[fmt.Sprintf("%x:tc", md5.Sum([]byte("no-trans-2xx")))]; v != "0" {
		t.Errorf("ans tc %q after the dropped 200, want 0", v)
	}
	if v, ok := ans[fmt.Sprintf("%x:tc", md5.Sum([]byte("no-such-call")))]; ok {
		t.Errorf("ans tc %q for a Call-ID with no call, want none", v)
	}
	callee.reply(inv, "486 Busy Here", "")
	caller.next(t, "SIP/2.0 486")
	k.settled("no-trans-2xx")
}

// When the first answer of a To tag fails, the caller gets 500 and a delete
// is recorded; a 2xx of another To tag is then dropped without an answer.
func TestG2AnswerFails(t *testing.T) {
	b := newNGBackend(t, false)
	b.failAnswer.Store(true)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 200, "tag-a", "tag-b")
	if raw, m := k.invite("answer-fails", "callee@"+callee); m.Status != 500 {
		t.Errorf("INVITE: got\n%s\nwant 500", raw)
	}
	// Two workers may take the two 2xx in either order, and the second one
	// may find the INVITE's transaction or not.
	var log string
	if !eventually(func() bool {
		log = k.settledLog("G2-DROP")
		return strings.Contains(log, "G2-DROP 2xx-call-deleted") || strings.Contains(log, "G2-DROP 2xx-no-transaction")
	}) {
		t.Errorf("no 2xx dropped for the delete:\n%s", log)
	}
	if failed := strings.Count(log, "G2-DROP 2xx-first-answer-failed"); failed != 1 {
		t.Errorf("%d failed first answers, want 1:\n%s", failed, log)
	}
	recv(t, b.got, "offer")
	if answer := recv(t, b.got, "answer"); !bytes.Contains(answer, []byte("6:answer")) || len(b.got) != 0 {
		t.Errorf("want one answer; got\n%s\nand %d more", answer, len(b.got))
	}
	wantDelete(t, k.deletes(), "answer-fails", 1)
}

// settledLog is logLines of the log that settleLog returns.
func (k *g2) settledLog(want ...string) string {
	k.t.Helper()
	return linesWith(k.settleLog(), want)
}

// settleLog returns a log of the container that has all Kamailio wrote
// before the call: it waits for a line that it writes to the same stderr.
func (k *g2) settleLog() []byte {
	k.t.Helper()
	mark := fmt.Sprintf("end of log %d\n", time.Now().UnixNano())
	if err := k.rt.Exec(k.t.Context(), k.name, "sh", "-c", `printf %s "$1" >/proc/1/fd/2`, "sh", mark); err != nil {
		k.t.Fatalf("%v\nKamailio logged:\n%s", err, k.logLines("G2-", "ERROR"))
	}
	log, err := g0a.LogWith(k.t.Context(), k.rt, k.name, mark, time.Minute)
	if err != nil {
		k.t.Fatal(err)
	}
	return log
}

// logLines returns the lines of Kamailio's log that hold any of want.
func (k *g2) logLines(want ...string) string {
	k.t.Helper()
	log, err := k.rt.ReadLog(k.t.Context(), k.name)
	if err != nil {
		k.t.Errorf("read Kamailio's log: %v", err)
		return ""
	}
	return linesWith(log, want)
}

// linesWith returns the lines of log that hold any of want.
func linesWith(log []byte, want []string) string {
	var b strings.Builder
	for l := range strings.Lines(string(log)) {
		if slices.ContainsFunc(want, func(w string) bool { return strings.Contains(l, w) }) {
			b.WriteString(l)
		}
	}
	return b.String()
}

// Each INVITE that the callee answers with 407 or 422 uses up a relay for
// its Call-ID: with two relays the second INVITE reaches the callee, and
// the third gets 503.
func TestG2ChallengeUsesRelays(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1)+b.sock(2))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2"})
	callee, caller := newRawUA(t), newUA(t, "", "")
	status := []string{"407 Proxy Authentication Required", "422 Session Interval Too Small"}
	for i := 1; i <= 3; i++ {
		inv := strings.NewReplacer("CSeq: 1 ", fmt.Sprintf("CSeq: %d ", i), "z9hG4bK-", fmt.Sprintf("z9hG4bK-%d-", i)).Replace(
			inviteRequest(caller.addr, "challenge", "callee@"+callee.addr, offer))
		caller.send(k, inv)
		if i == 3 {
			caller.next(t, "SIP/2.0 503")
			break
		}
		callee.reply(callee.next(t, "INVITE "), status[i-1], "")
		caller.next(t, "SIP/2.0 "+status[i-1][:3])
		caller.send(k, strings.NewReplacer("INVITE sip:", "ACK sip:", " INVITE\r\n", " ACK\r\n").Replace(inv))
	}
}
