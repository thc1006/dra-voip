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
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// leg is the record Kamailio keeps of one side of an exchange.
func leg(v int, kind, who, from, to, sdp string) string {
	return fmt.Sprintf("%d:%s:%s:%s:%s:1:replace-origin:%x:%s", v, kind, who, from, to,
		sha256.Sum256([]byte(sdp)), base64.StdEncoding.EncodeToString([]byte(sdp)))
}

// dlgVars returns the variables of the dialog of call, from what kamcmd
// prints of dlg.list, with the parts of each record joined as xo and xa.
func (k *g2) dlgVars(call string) map[string]string {
	k.t.Helper()
	vars := map[string]string{}
	var in bool
	for l := range strings.Lines(string(k.kamcmd("dlg.list"))) {
		name, v, _ := strings.Cut(strings.TrimSpace(l), ": ")
		switch {
		case name == "call-id":
			in = v == call
		case in && name == "dra":
			vars[name] = v
		case in && len(name) == 3 && (name[:2] == "xo" || name[:2] == "xa"):
			if len(v) > 512 {
				k.t.Errorf("%s of %s has %d characters, more than 512", name, call, len(v))
			}
			vars[name] = v
		}
	}
	for _, r := range []string{"xo", "xa"} {
		for i := range 4 {
			vars[r] += vars[fmt.Sprintf("%s%d", r, i)]
		}
	}
	return vars
}

// Each side of a call's first exchange is recorded as it went to the relay,
// for a restore after a rejected re-INVITE, in as many dialog variables of
// 512 characters as it takes.
func TestG2ExchangeRecord(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, got := newCallee(t, "", 200)
	// The route, not the module, puts the relay's SDP in each message.
	if _, m := k.invite("record", "callee@"+callee); m.Status != 200 || string(m.Body) != relaySDP {
		t.Fatalf("INVITE: final response %d with %q, want 200 with the relay's SDP", m.Status, m.Body)
	}
	if m, err := sipmsg.Parse(recv(t, got, "INVITE at the callee")); err != nil || string(m.Body) != relaySDP {
		t.Errorf("the callee got an INVITE with %q (%v), want the relay's SDP", m.Body, err)
	}
	vars := k.dlgVars("record")
	for name, want := range map[string]string{
		"xo": leg(1, "o", "c", "f-record", "", offer),
		"xa": leg(1, "a", "c", "f-record", "callee", offer),
	} {
		if vars[name] != want {
			t.Errorf("%s is %q, want %q", name, vars[name], want)
		}
	}

	long := offer + strings.Repeat("a=x-pad:0123456789\r\n", 25)
	if _, m := k.inviteSDP("record-long", "callee@"+callee, long); m.Status != 200 {
		t.Fatalf("INVITE with a long SDP: final response %d, want 200", m.Status)
	}
	vars = k.dlgVars("record-long")
	if want := leg(1, "o", "c", "f-record-long", "", long); vars["xo"] != want || vars["xo1"] == "" || vars["xo2"] != "" {
		t.Errorf("the long offer side is %q in %v, want %q in two parts", vars["xo"], vars, want)
	}
}

// answerSDP is the SDP the callee of a dialog answers with.
const answerSDP = "v=0\r\no=- 2 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" +
	"m=audio 50000 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=sendrecv\r\n"

// held is answerSDP for a call on hold.
var held = strings.Replace(answerSDP, "a=sendrecv", "a=recvonly", 1)

// ua is the callee of a dialog. It answers the initial INVITE with 200 and
// its SDP under its To tag, and each re-INVITE with the status in re,
// with held on a 200; while re is 0, it passes the reply on to later
// instead. A BYE gets 200, or the status in bye, and an UPDATE 200. A
// reply keeps the request's Session-Expires. It passes all it gets on to
// got, except a response to another call than those of its requests. As a
// caller, it sends its INVITE from c.
type ua struct {
	c     *net.UDPConn
	addr  string
	tag   string
	sdp   string
	got   chan []byte
	re    atomic.Int32
	reSDP atomic.Pointer[string] // the SDP of a 2xx to a re-INVITE; if nil, sdp in recvonly, or held
	bye   atomic.Int32
	later chan func(status int)
	calls sync.Map // the Call-IDs of the requests it sent with send or got
}

func newUA(t *testing.T, tag, sdp string) *ua {
	t.Helper()
	return newUAOn(t, net.IPv4(127, 0, 0, 1), tag, sdp)
}

// newUAOn is newUA on ip, an address of the loopback net.
func newUAOn(t *testing.T, ip net.IP, tag, sdp string) *ua {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	u := &ua{c: c, addr: c.LocalAddr().String(), tag: tag, sdp: sdp, got: make(chan []byte, 16), later: make(chan func(int), 1)}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			m, err := sipmsg.Parse(buf[:n])
			if m.IsRequest {
				u.calls.Store(m.CallID, true)
			}
			if _, ok := u.calls.Load(m.CallID); err == nil && !ok {
				continue
			}
			select {
			case u.got <- bytes.Clone(buf[:n]):
			default:
			}
			head, _, _ := strings.Cut(string(buf[:n]), "\r\n\r\n")
			method, _, _ := strings.Cut(head, " ")
			if method != "INVITE" && method != "BYE" && method != "UPDATE" {
				continue
			}
			status, sdp, resp := 200, u.sdp, ""
			for _, l := range strings.Split(head, "\r\n")[1:] {
				name, _, _ := strings.Cut(l, ":")
				switch strings.ToLower(name) {
				case "via", "record-route", "from", "call-id", "cseq", "session-expires":
					resp += l + "\r\n"
				case "to":
					if strings.Contains(l, ";tag=") {
						status, sdp = int(u.re.Load()), cmp.Or(strings.Replace(u.sdp, "a=sendrecv", "a=recvonly", 1), held)
						if s := u.reSDP.Load(); s != nil {
							sdp = *s
						}
					} else {
						l += ";tag=" + u.tag
					}
					resp += l + "\r\n"
				}
			}
			if method == "BYE" || method == "UPDATE" {
				status, sdp = 200, ""
			}
			if s := u.bye.Load(); method == "BYE" && s != 0 {
				status = int(s)
			}
			reply := func(status int) {
				first, rest := fmt.Sprintf("SIP/2.0 %d Rejected\r\n", status), "Content-Length: 0\r\n\r\n"
				if status == 200 {
					first = "SIP/2.0 200 OK\r\n"
				}
				if status == 200 && sdp != "" {
					rest = "Contact: <sip:callee@" + u.addr + ">\r\n" +
						fmt.Sprintf("Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", len(sdp), sdp)
				}
				_, _ = c.WriteToUDP([]byte(first+resp+rest), from)
			}
			if status == 0 {
				select {
				case u.later <- reply:
				default:
				}
				continue
			}
			reply(status)
		}
	}()
	return u
}

// next returns the next request with method that u got, within 5 s each.
func (u *ua) next(t *testing.T, method string) []byte {
	t.Helper()
	for {
		if req := recv(t, u.got, method+" at the callee"); bytes.HasPrefix(req, []byte(method+" ")) {
			return req
		}
	}
}

// call is a dialog through Kamailio, seen from its caller.
type call struct {
	k  *g2
	id string
	u  *ua
	// from is the caller's socket, where its ACK and BYEs leave from. send
	// reads replies there, so only a call from dial, whose socket nothing
	// else reads, sends.
	from   *net.UDPConn
	route  string // the Record-Route of the 200
	answer string // the 200's SDP
	cseq   int
}

var recordRoute = regexp.MustCompile(`(?m)^Record-Route: (.+)\r$`)

// dial makes a call to u with sdp and acknowledges its 200.
func (k *g2) dial(id, sdp string, u *ua) *call {
	k.t.Helper()
	s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		k.t.Fatal(err)
	}
	k.requests = append(k.requests, s)
	raw, m := k.requestFrom(s, "INVITE "+id, func(me string) string { return inviteRequest(me, id, "callee@"+u.addr, sdp) })
	rr := recordRoute.FindSubmatch(raw)
	if m.Status != 200 || rr == nil {
		k.t.Fatalf("INVITE %s: got\n%s\nwant a 200 with a Record-Route", id, raw)
	}
	c := &call{k: k, id: id, u: u, from: s, route: string(rr[1]), answer: string(m.Body), cseq: 1}
	c.ack()
	return c
}

// in returns the request method of the caller in the dialog, sent from me.
func (c *call) in(method, me, sdp string) string {
	return fmt.Sprintf("%s sip:callee@%s SIP/2.0\r\n"+
		"Via: SIP/2.0/UDP %s;branch=z9hG4bK-%s-%d-%s\r\n"+
		"Route: %s\r\n"+
		"Max-Forwards: 70\r\n"+
		"From: <sip:caller@127.0.0.1>;tag=f-%s\r\n"+
		"To: <sip:callee@%s>;tag=%s\r\n"+
		"Call-ID: %s\r\n"+
		"CSeq: %d %s\r\n"+
		"Contact: <sip:caller@%s>\r\n"+
		"Content-Type: application/sdp\r\n"+
		"Content-Length: %d\r\n\r\n%s", method, c.u.addr, me, c.id, c.cseq, method, c.route, c.id, c.u.addr, c.u.tag,
		c.id, c.cseq, method, me, len(sdp), sdp)
}

// ack sends the ACK of the last INVITE's 2xx.
func (c *call) ack() {
	c.k.t.Helper()
	c.post(c.in("ACK", "127.0.0.1:9", ""))
}

// post sends msg to Kamailio from the caller's socket and waits for
// nothing.
func (c *call) post(msg string) {
	c.k.t.Helper()
	if _, err := c.from.WriteToUDP([]byte(msg), net.UDPAddrFromAddrPort(c.k.sip)); err != nil {
		c.k.t.Fatal(err)
	}
}

// post sends msg to Kamailio and waits for nothing.
func (k *g2) post(msg string) {
	k.t.Helper()
	s, err := net.Dial("udp4", k.sip.String())
	if err != nil {
		k.t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.Write([]byte(msg)); err != nil {
		k.t.Fatal(err)
	}
}

// fromCallee returns a re-INVITE of the callee in the dialog, with sdp.
func (c *call) fromCallee(sdp string) string {
	return fmt.Sprintf("INVITE sip:caller@127.0.0.1:9 SIP/2.0\r\n"+
		"Via: SIP/2.0/UDP %s;branch=z9hG4bK-%s-callee\r\n"+
		"Route: %s\r\n"+
		"Max-Forwards: 70\r\n"+
		"From: <sip:callee@%s>;tag=%s\r\n"+
		"To: <sip:caller@127.0.0.1>;tag=f-%s\r\n"+
		"Call-ID: %s\r\n"+
		"CSeq: 1 INVITE\r\n"+
		"Contact: <sip:callee@%s>\r\n"+
		"Content-Type: application/sdp\r\n"+
		"Content-Length: %d\r\n\r\n%s", c.u.addr, c.id, c.route, c.u.addr, c.u.tag, c.id, c.id, c.u.addr, len(sdp), sdp)
}

// send sends method with sdp in the dialog, with the next CSeq, and returns
// its final response.
func (c *call) send(method, sdp string) ([]byte, sipmsg.Message) {
	c.k.t.Helper()
	c.cseq++
	return c.k.requestFrom(c.from, method+" "+c.id, func(me string) string { return c.in(method, me, sdp) })
}

// The ACK of a 2xx goes on to the callee through the dialog's route, and an
// UPDATE gets 488: the profile has none.
func TestG2InDialog(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("in-dialog", offer, u)
	u.next(t, "ACK")
	if _, m := c.send("UPDATE", offer); m.Status != 488 {
		t.Errorf("UPDATE: final response %d, want 488", m.Status)
	}
}

// hold is offer put on hold.
var hold = strings.Replace(offer, "a=sendrecv", "a=sendonly", 1)

// sdpField is how sdp appears in an NG request.
func sdpField(sdp string) string {
	return fmt.Sprintf("3:sdp%d:%s", len(sdp), sdp)
}

// A re-INVITE that changes only the direction goes to the call's own set
// with the call's dra-* fields; its 2xx gets an answer, and both sides of
// the exchange record move one version on.
func TestG2Reinvite(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	c := k.dial("reinvite", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	if raw, m := c.send("INVITE", hold); m.Status != 200 || string(m.Body) != relaySDP {
		t.Fatalf("re-INVITE: got\n%s\nwant a 200 with the relay's SDP", raw)
	}
	c.ack()
	u.next(t, "INVITE")
	if m, err := sipmsg.Parse(u.next(t, "INVITE")); err != nil || string(m.Body) != relaySDP {
		t.Errorf("the callee got a re-INVITE with %q (%v), want the relay's SDP", m.Body, err)
	}
	h := fmt.Sprintf("%x", md5.Sum([]byte("reinvite")))
	req := recv(t, b.got, "offer of the re-INVITE")
	for _, f := range []string{"7:command5:offer", "13:dra-claim-uid7:claim-1", "15:dra-relay-epoch4:ep-1",
		h + "-2-c-ro", sdpField(hold)} {
		if !bytes.Contains(req, []byte(f)) {
			t.Errorf("the re-INVITE's offer has no %s:\n%s", f, req)
		}
	}
	if bytes.Contains(req, []byte("track-state")) {
		t.Errorf("the re-INVITE's offer asks for a checkpoint without WITH_ROLLBACK:\n%s", req)
	}
	if req := recv(t, b.got, "answer of the re-INVITE"); !bytes.Contains(req, []byte(h+"-2-callee-a")) ||
		!bytes.Contains(req, []byte(sdpField(held))) {
		t.Errorf("the re-INVITE's answer has not its request ID or the callee's SDP:\n%s", req)
	}
	vars := k.dlgVars("reinvite")
	for name, want := range map[string]string{
		"xo": leg(2, "o", "c", "f-reinvite", "callee", hold),
		"xa": leg(2, "a", "c", "f-reinvite", "callee", held),
	} {
		if vars[name] != want {
			t.Errorf("%s is %q, want %q", name, vars[name], want)
		}
	}
}

// A hold to 0.0.0.0 (RFC 2543) and a connection line moved to the media
// level change only the direction; back from the hold, the side must have
// its address again.
func TestG2ReinviteSameAddress(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	hold0 := strings.Replace(hold, "c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0", 1)
	moved := strings.Replace(strings.Replace(offer, "c=IN IP4 127.0.0.1\r\n", "", 1), "RTP/AVP 0\r\n", "RTP/AVP 0\r\nc=IN IP4 127.0.0.1\r\n", 1)
	elsewhere := strings.Replace(offer, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", 1)
	c := k.dial("same-address", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	for _, step := range []struct {
		name, sdp string
		status    int
	}{
		{"hold to 0.0.0.0", hold0, 200},
		{"back elsewhere", elsewhere, 488},
		{"back", offer, 200},
		{"c= at the media level", moved, 200},
	} {
		if _, m := c.send("INVITE", step.sdp); m.Status != step.status {
			t.Fatalf("%s: final response %d, want %d", step.name, m.Status, step.status)
		}
		if step.status != 200 {
			if len(b.got) != 0 {
				t.Errorf("%s: the relay got\n%s", step.name, <-b.got)
			}
			continue
		}
		c.ack()
		recv(t, b.got, "offer of "+step.name)
		recv(t, b.got, "answer of "+step.name)
	}

	e, caller := newUA(t, "callee", answerSDP), newUA(t, "", offer)
	caller.re.Store(200)
	c = k.dial("callee-same-address", offer, e)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	hold0 = strings.Replace(strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1), "c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0", 1)
	e.send(k, c.fromCalleeAt(caller, 1, hold0))
	caller.next(t, "INVITE")
	e.next(t, "SIP/2.0 200")
	recv(t, b.got, "offer of the callee's hold")
	recv(t, b.got, "answer of the callee's hold")
	e.send(k, c.fromCalleeAt(caller, 2, strings.Replace(answerSDP, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", 1)))
	if raw := e.next(t, "SIP/2.0 488"); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 Media Address Change\r\n")) {
		t.Errorf("callee back elsewhere: got\n%s\nwant 488 Media Address Change", raw)
	}
	if len(b.got) != 0 {
		t.Errorf("callee back elsewhere: the relay got\n%s", <-b.got)
	}
}

// The callee's address before its hold to 0.0.0.0 still counts after it.
func TestG2CalleeHoldAddress(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u, caller := newUA(t, "callee", answerSDP), newUA(t, "f-callee-hold", offer)
	caller.re.Store(200)
	caller.reSDP.Store(new(offer))
	c := k.dial("callee-hold", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	hold0 := strings.NewReplacer("c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0", "a=sendrecv", "a=sendonly").Replace(answerSDP)
	u.send(k, c.fromCalleeAt(caller, 1, hold0))
	caller.next(t, "INVITE")
	u.next(t, "SIP/2.0 200")
	recv(t, b.got, "offer of the hold")
	recv(t, b.got, "answer of the hold")
	u.send(k, c.fromCalleeAt(caller, 2, strings.Replace(answerSDP, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", 1)))
	if raw := u.next(t, "SIP/2.0"); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 Media Address Change\r\n")) {
		t.Errorf("callee back from the hold at another address: got\n%s\nwant 488 Media Address Change", raw)
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
	// Back at its own address.
	u.send(k, c.fromCalleeAt(caller, 3, answerSDP))
	u.next(t, "SIP/2.0 200")
}

// A re-INVITE that would take new relay ports, or whose offer the relay
// cannot take, is refused before or at its offer, and the call stays as it
// was. An error to the offer may come after the relay applied it, so it
// counts as unknown: the call's last exchange cannot be sent again from the
// re-INVITE's route.
func TestG2ReinviteRefused(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1)+shortTries)
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	for _, tc := range []struct {
		name, again string
		u           *ua
	}{
		{"port change", strings.Replace(offer, "m=audio 40000", "m=audio 40002", 1), u},
		{"port change in upper case", strings.Replace(offer, "m=audio 40000", "m=AUDIO 40002", 1), u},
		{"address change", strings.Replace(offer, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", 1), u},
		{"media address", strings.Replace(offer, "RTP/AVP 0\r\n", "RTP/AVP 0\r\nc=IN IP4 127.0.0.3\r\n", 1), u},
		// An "m" before the m-line, here in s=, is no m-line.
		{"media address after an s line with m", strings.Replace(strings.Replace(offer, "s=-", "s=media", 1),
			"RTP/AVP 0\r\n", "RTP/AVP 0\r\nc=IN IP4 127.0.0.3\r\n", 1), u},
		{"codec change", strings.Replace(offer, "RTP/AVP 0", "RTP/AVP 8", 1), u},
	} {
		first := offer
		if strings.Contains(tc.again, "m=AUDIO") {
			first = strings.Replace(offer, "m=audio", "m=AUDIO", 1)
		}
		c := k.dial("refused-"+strings.ReplaceAll(tc.name, " ", "-"), first, tc.u)
		recv(t, b.got, "offer")
		recv(t, b.got, "answer")
		if _, m := c.send("INVITE", tc.again); m.Status != 488 {
			t.Errorf("%s: final response %d, want 488", tc.name, m.Status)
		}
		if len(b.got) != 0 {
			t.Errorf("%s: the relay got\n%s", tc.name, <-b.got)
		}
	}
	c := k.dial("refused-offer-fails", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	b.failOn.Store(new("-ro"))
	if _, m := c.send("INVITE", hold); m.Status != 500 {
		t.Errorf("re-INVITE whose offer fails: final response %d, want 500", m.Status)
	}
	recv(t, b.got, "offer of the re-INVITE")
	if len(b.got) != 0 {
		t.Errorf("after the failed offer the relay got\n%s", <-b.got)
	}
	if n := k.value("resu", 1); n != "1" {
		t.Errorf("unknown outcomes of set 1: %s, want 1", n)
	}
	if log := k.settledLog("ci=refused-offer-fails"); !strings.Contains(log, "G2-RESTORE-UNKNOWN rc=-7 set=1 ci=refused-offer-fails\n") || strings.Count(log, "G2-RESTORE") != 1 {
		t.Errorf("log:\n%s\nwant only the failed offer's unknown outcome", log)
	}
	// An offer with no reply at all has an unknown outcome too. The module
	// then leaves the relay out for a while, so an offer of another call
	// fails without being sent, which is not counted.
	b.failOn.Store(nil)
	c = k.dial("refused-offer-no-reply", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	other := k.dial("refused-offer-not-sent", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	b.dropOn.Store(new("-ro"))
	if _, m := c.send("INVITE", hold); m.Status != 500 {
		t.Errorf("re-INVITE whose offer gets no reply: final response %d, want 500", m.Status)
	}
	for len(b.got) > 0 {
		if req := <-b.got; !bytes.Contains(req, []byte("-ro")) {
			t.Errorf("after the offer with no reply the relay got\n%s", req)
		}
	}
	if n := k.value("resu", 1); n != "2" {
		t.Errorf("unknown outcomes of set 1 after an offer with no reply: %s, want 2", n)
	}
	if log := k.settledLog("ci=refused-offer-no-reply"); !strings.Contains(log, "G2-RESTORE-UNKNOWN rc=-8 set=1 ci=refused-offer-no-reply\n") || strings.Count(log, "G2-RESTORE") != 1 {
		t.Errorf("log:\n%s\nwant only the offer's unknown outcome", log)
	}
	if _, m := other.send("INVITE", hold); m.Status != 500 {
		t.Errorf("re-INVITE while the relay is left out: final response %d, want 500", m.Status)
	}
	if len(b.got) != 0 {
		t.Errorf("while the relay is left out it got\n%s", <-b.got)
	}
	if n := k.value("resu", 1); n != "2" {
		t.Errorf("unknown outcomes of set 1 after an offer not sent: %s, want 2", n)
	}
	if log := k.settledLog("ci=refused-offer-not-sent"); strings.Contains(log, "G2-RESTORE") {
		t.Errorf("an offer not sent was logged:\n%s", log)
	}
}

// With WITH_CODEC_CHANGE too, a re-INVITE that would take new relay ports
// is refused before its offer, whatever its codec, also when it comes back
// from a hold to 0.0.0.0 at another address.
func TestG2CodecChangeRefused(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_CODEC_CHANGE\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	c := k.dial("codec-refused", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	pcma := strings.Replace(strings.Replace(offer, "RTP/AVP 0", "RTP/AVP 8", 1), "rtpmap:0 PCMU", "rtpmap:8 PCMA", 1)
	for _, tc := range []struct{ name, sdp, reason string }{
		{"port change", strings.Replace(offer, "m=audio 40000", "m=audio 40002", 1), "Media Port Change"},
		{"PCMA on another port", strings.Replace(pcma, "m=audio 40000", "m=audio 40002", 1), "Media Port Change"},
		{"address change", strings.Replace(pcma, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", 1), "Media Address Change"},
		{"media address", strings.Replace(pcma, "RTP/AVP 8\r\n", "RTP/AVP 8\r\nc=IN IP4 127.0.0.3\r\n", 1), "Media Address Change"},
	} {
		if raw, _ := c.send("INVITE", tc.sdp); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 "+tc.reason+"\r\n")) {
			t.Errorf("%s: got\n%s\nwant 488 %s", tc.name, raw, tc.reason)
		}
	}
	// The caller's address before a hold to 0.0.0.0 still counts after it.
	if _, m := c.send("INVITE", strings.Replace(hold, "c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0", 1)); m.Status != 200 {
		t.Fatalf("hold to 0.0.0.0: final response %d, want 200", m.Status)
	}
	c.ack()
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	back := strings.Replace(offer, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", 1)
	if raw, _ := c.send("INVITE", back); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 Media Address Change\r\n")) {
		t.Errorf("back from the hold at another address: got\n%s\nwant 488 Media Address Change", raw)
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
}

// A re-INVITE of the callee is checked against the media c= line of its
// answer also when that line comes after 100 others.
func TestG2ReinviteLongAnswer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	c4 := "c=IN IP4 127.0.0.1\r\n"
	u := newUA(t, "callee", strings.Replace(answerSDP, c4, "", 1)+strings.Repeat("a=x\r\n", 100)+c4)
	c := k.dial("long-answer", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.send(k, c.fromCallee(strings.Replace(answerSDP, c4, "c=IN IP4 127.0.0.3\r\n", 1)))
	if raw := u.next(t, "SIP/2.0"); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 Media Address Change\r\n")) {
		t.Errorf("callee's re-INVITE to a new address: got\n%s\nwant 488 Media Address Change", raw)
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
}

// The address of the last offer is read after its m-line too: the same
// offer again, with an "m" in s= and a media c= line, gets 200.
func TestG2ReinviteSameMediaAddress(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	sdp := strings.NewReplacer("s=-", "s=media", "RTP/AVP 0\r\n", "RTP/AVP 0\r\nc=IN IP4 127.0.0.3\r\n").Replace(offer)
	c := k.dial("same-media-address", sdp, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	if raw, m := c.send("INVITE", sdp); m.Status != 200 {
		t.Errorf("the same offer again: got\n%s\nwant 200", raw)
	}
}

// With WITH_UPDATE_REFRESH, an UPDATE without a body, a session refresh,
// reaches the callee and its 200 the caller, and the relay gets nothing.
// One with an offer still gets 488.
func TestG2UpdateRefresh(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_UPDATE_REFRESH\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("refresh", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.next(t, "ACK")
	if _, m := c.send("UPDATE", ""); m.Status != 200 {
		t.Errorf("UPDATE without a body: final response %d, want the callee's 200", m.Status)
	}
	u.next(t, "UPDATE")
	if _, m := c.send("UPDATE", offer); m.Status != 488 {
		t.Errorf("UPDATE with an offer: final response %d, want 488", m.Status)
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
}

// With WITH_NAT_ALIAS too, a refresh UPDATE to a side behind a NAT goes
// where that side's 2xx came from, not to its private Contact.
func TestG2UpdateRefreshNat(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_UPDATE_REFRESH\n#!define WITH_NAT_ALIAS\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee := newRawUA(t)
	c, uri := natCallee(t, k, "refresh-nat", newUA(t, "", ""), callee)
	c.post(strings.Replace(c.in("UPDATE", "127.0.0.1:9", ""), "UPDATE sip:callee@"+callee.addr, "UPDATE "+uri, 1))
	callee.next(t, "UPDATE ")
}

// A refresh UPDATE and its 200 each move the target of the side they go to
// (RFC 3311 5.1), so with WITH_NAT_ALIAS a private Contact in either gets
// the alias of where it came from, and its side the mark. A BYE to either
// Contact then reaches the side behind the NAT.
func TestG2UpdateRefreshNatContact(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_UPDATE_REFRESH\n#!define WITH_NAT_ALIAS\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	for _, by := range []string{"caller", "callee"} {
		id, callee, caller := "refresh-nat-"+by, newRawUA(t), newRawUA(t)
		c := &call{k: k, id: id, u: &ua{c: callee.c, addr: callee.addr, tag: "callee"}, from: caller.c, cseq: 1}
		c.post(inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
		callee.reply(callee.next(t, "INVITE "), "200 OK", answerSDP)
		c.route = string(recordRoute.FindSubmatch(caller.next(t, "SIP/2.0 200").b)[1])
		c.ack()
		callee.next(t, "ACK ")
		if rec := k.record(id); rec["caal"] != "" || rec["eaal"] != "" {
			t.Fatalf("record before the UPDATE: %v, want no caal or eaal", rec)
		}
		c.cseq++
		c.post(strings.Replace(c.in("UPDATE", "192.0.2.11:5070", ""), "192.0.2.11:5070;branch", "192.0.2.11:5070;rport;branch", 1))
		update := callee.next(t, "UPDATE ")
		callee.reply(update, "200 OK\r\nContact: <sip:callee@10.255.255.1:5060>", "")
		toCaller := string(contactURI.FindSubmatch(update.b)[1])
		toCallee := string(contactURI.FindSubmatch(caller.next(t, "SIP/2.0 200").b)[1])
		if rec := k.record(id); rec["caal"] != "1" || rec["eaal"] != "1" {
			t.Errorf("record after the UPDATE: %v, want caal and eaal 1", rec)
		}
		if by == "caller" {
			c.cseq++
			c.post(strings.Replace(c.in("BYE", "192.0.2.11:5070", ""), "BYE sip:callee@"+callee.addr, "BYE "+toCallee, 1))
			callee.next(t, "BYE ")
		} else {
			c.u.send(k, strings.Replace(c.byeFromCallee(), "sip:caller@127.0.0.1:9", toCaller, 1))
			caller.next(t, "BYE ")
		}
	}
}

// toPCMA changes an SDP of PCMU to PCMA.
var toPCMA = strings.NewReplacer("RTP/AVP 0", "RTP/AVP 8", "rtpmap:0 PCMU", "rtpmap:8 PCMA")

// codecCall starts Kamailio with WITH_CODEC_CHANGE and makes call id to a
// callee that answers each re-INVITE with 200 in PCMA. The caller's first
// re-INVITE then changes PCMU to PCMA: the relay gets its offer and the
// record moves on.
func codecCall(t *testing.T, id string) (*g2, *ngBackend, *ua, *call) {
	t.Helper()
	b := newNGBackend(t, false)
	k := startCfg(t, append([]byte("#!define WITH_CODEC_CHANGE\n"), kamailio.G2...), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(200)
	u.reSDP.Store(new(toPCMA.Replace(answerSDP)))
	c := k.dial(id, offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	pcma := toPCMA.Replace(offer)
	if _, m := c.send("INVITE", pcma); m.Status != 200 {
		t.Fatalf("re-INVITE to PCMA: final response %d, want 200", m.Status)
	}
	c.ack()
	h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
	if req := recv(t, b.got, "offer of the change"); !bytes.Contains(req, []byte(h+"-2-c-ro")) || !bytes.Contains(req, []byte(sdpField(pcma))) {
		t.Errorf("the change's offer has not its request ID or the PCMA SDP:\n%s", req)
	}
	recv(t, b.got, "answer of the change")
	if vars := k.dlgVars(id); vars["xo"] != leg(2, "o", "c", "f-"+id, "callee", pcma) {
		t.Errorf("record after the change: %v, want version 2 with the PCMA offer", vars)
	}
	return k, b, u, c
}

// wantCodecRestore checks that the relay got the restore of call c's PCMA
// exchange for c's last re-INVITE, which ended with what.
func wantCodecRestore(t *testing.T, b *ngBackend, c *call, what string) {
	t.Helper()
	id := fmt.Sprintf("%x-%d-c-v2-", md5.Sum([]byte(c.id)), c.cseq)
	for _, want := range []struct{ step, sdp string }{{"xo", toPCMA.Replace(offer)}, {"xa", toPCMA.Replace(answerSDP)}} {
		if req := recv(t, b.got, "restore's "+want.step); !bytes.Contains(req, []byte(id+want.step)) || !bytes.Contains(req, []byte(sdpField(want.sdp))) {
			t.Errorf("after %s, the restore's %s has not %s or the PCMA SDP:\n%s", what, want.step, id+want.step, req)
		}
	}
}

// With WITH_CODEC_CHANGE, a re-INVITE may change PCMU to PCMA. A later
// change back that the callee rejects gets the restore of the PCMA
// exchange, so the relay keeps the codec the call has.
func TestG2ReinviteCodecChange(t *testing.T) {
	_, b, u, c := codecCall(t, "codec")
	for _, status := range []int{488, 491} {
		u.re.Store(int32(status))
		if _, m := c.send("INVITE", offer); m.Status != status {
			t.Errorf("re-INVITE back to PCMU: final response %d, want the callee's %d", m.Status, status)
		}
		recv(t, b.got, "offer of the change back")
		wantCodecRestore(t, b, c, strconv.Itoa(status))
	}
}

// cancelRinging has c's re-INVITE ring at the callee and then canceled, and
// returns the callee's way to reply to it.
func (c *call) cancelRinging(t *testing.T) (reply func(int)) {
	t.Helper()
	select {
	case reply = <-c.u.later:
	case <-time.After(5 * time.Second):
		t.Fatal("the re-INVITE did not reach the callee")
	}
	// tm forwards a CANCEL only once it has stored a provisional reply,
	// as it has when the caller gets the 180.
	reply(180)
	_ = c.from.SetReadDeadline(time.Now().Add(5 * time.Second))
	for buf := make([]byte, 65535); !bytes.HasPrefix(buf, []byte("SIP/2.0 180 ")); {
		if _, err := c.from.Read(buf); err != nil {
			t.Fatalf("no 180 at the caller: %v", err)
		}
	}
	// in ends the branch with the method; a CANCEL has the INVITE's.
	c.post(strings.Replace(c.in("CANCEL", c.from.LocalAddr().String(), ""), "-CANCEL\r\n", "-INVITE\r\n", 1))
	c.u.next(t, "CANCEL")
	return reply
}

// A CANCEL of a change back to PCMU reaches the callee, whose 487 the
// caller gets, and the relay gets the restore of the PCMA exchange, as
// after a rejection (RFC 3261 14.1).
func TestG2CancelCodecChange(t *testing.T) {
	k, b, u, c := codecCall(t, "codec-cancel")
	u.re.Store(0)
	k.sent = func() { c.cancelRinging(t)(487) }
	if _, m := c.send("INVITE", offer); m.Status != 487 {
		t.Errorf("canceled re-INVITE: final response %d, want the callee's 487", m.Status)
	}
	k.sent = nil
	recv(t, b.got, "offer of the change back")
	wantCodecRestore(t, b, c, "the CANCEL")
}

// A call whose codec changed keeps the PCMA exchange in the database: after
// Kamailio restarts with WITH_CODEC_CHANGE, a rejected change back to PCMU
// gets the restore of that exchange.
func TestG2CodecChangeRestart(t *testing.T) {
	k, b, u, c := codecCall(t, "codec-restart")
	k.restart()
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u.re.Store(488)
	if _, m := c.send("INVITE", offer); m.Status != 488 {
		t.Fatalf("re-INVITE back to PCMU: final response %d, want the callee's 488", m.Status)
	}
	recv(t, b.got, "offer of the change back")
	wantCodecRestore(t, b, c, "the restart")
}

// After Kamailio restarts without WITH_CODEC_CHANGE, a call whose codec
// changed is held to the PCMA of its record: a re-INVITE back to PCMU gets
// 488 and the relay nothing, and a hold in PCMA goes on.
func TestG2CodecChangeRestartOff(t *testing.T) {
	k, b, _, c := codecCall(t, "codec-restart-off")
	k.restartWithout("WITH_CODEC_CHANGE")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	if raw, _ := c.send("INVITE", offer); !bytes.HasPrefix(raw, []byte("SIP/2.0 488 Codec Change\r\n")) {
		t.Errorf("re-INVITE back to PCMU: got\n%s\nwant 488 Codec Change", raw)
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
	pcmaHold := toPCMA.Replace(hold)
	if _, m := c.send("INVITE", pcmaHold); m.Status != 200 {
		t.Fatalf("hold in PCMA: final response %d, want 200", m.Status)
	}
	c.ack()
	if req := recv(t, b.got, "offer of the hold"); !bytes.Contains(req, []byte(sdpField(pcmaHold))) {
		t.Errorf("the hold's offer has not the PCMA SDP:\n%s", req)
	}
}

// A re-INVITE the callee rejects leaves its offer on the relay, so the relay
// gets the call's last exchange again, offer then answer, between the same
// tags and under request IDs of their own. The caller gets the rejection,
// the record stays, and a later re-INVITE still moves it on.
func TestG2ReinviteRestore(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("restore", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	h := fmt.Sprintf("%x", md5.Sum([]byte("restore")))
	for _, status := range []int{488, 491, 486} {
		u.re.Store(int32(status))
		if _, m := c.send("INVITE", hold); m.Status != status {
			t.Errorf("re-INVITE: final response %d, want the callee's %d", m.Status, status)
		}
		recv(t, b.got, "offer of the re-INVITE")
		id := fmt.Sprintf("%s-%d-c-v1", h, c.cseq)
		for _, want := range []struct{ cmd, sdp, id string }{{"5:offer", offer, id + "-xo"}, {"6:answer", answerSDP, id + "-xa"}} {
			req := recv(t, b.got, "restore's "+want.cmd)
			for _, f := range []string{"7:command" + want.cmd, sdpField(want.sdp), "8:from-tag9:f-restore", "6:to-tag6:callee",
				want.id, "13:dra-claim-uid7:claim-1"} {
				if !bytes.Contains(req, []byte(f)) {
					t.Errorf("after %d, the restore's %s has no %s:\n%s", status, want.cmd, f, req)
				}
			}
		}
	}
	vars := k.dlgVars("restore")
	if vars["xo"] != leg(1, "o", "c", "f-restore", "", offer) || vars["xa"] != leg(1, "a", "c", "f-restore", "callee", answerSDP) {
		t.Errorf("record after the restores: %v, want the first exchange", vars)
	}
	u.re.Store(200)
	if _, m := c.send("INVITE", hold); m.Status != 200 {
		t.Fatalf("re-INVITE after the restores: final response %d, want 200", m.Status)
	}
	c.ack()
	if vars := k.dlgVars("restore"); vars["xo"] != leg(2, "o", "c", "f-restore", "callee", hold) {
		t.Errorf("record after a re-INVITE that succeeded: %v, want version 2", vars)
	}
}

// No restore when the dialog ends: on 408 or 481 (RFC 3261 14.1), or after
// a BYE. A re-INVITE of a call whose delete is pending gets 500 and does not
// go on.
func TestG2ReinviteNoRestore(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	for _, tc := range []struct {
		name   string
		status int
	}{{"408", 408}, {"481", 481}, {"pending-delete", 500}, {"bye", 488}} {
		id := "no-restore-" + tc.name
		c := k.dial(id, offer, u)
		recv(t, b.got, "offer")
		recv(t, b.got, "answer")
		u.re.Store(int32(tc.status))
		switch tc.name {
		case "pending-delete":
			k.kamcmd("htable.seti", "dels", fmt.Sprintf("s:%x:1:ep-1", md5.Sum([]byte(id))), "1")
		case "bye":
			u.re.Store(0)
			k.sent = func() {
				var reply func(int)
				select {
				case reply = <-u.later:
				case <-time.After(5 * time.Second):
					t.Fatal("the re-INVITE did not reach the callee")
				}
				k.kamcmd("dlg.terminate_dlg", "s:"+id, "s:f-"+id, "s:callee")
				// The callee's 200 to its BYE ends the dialog.
				if !eventually(func() bool { return k.dlgVars(id)["dra"] == "" }) {
					t.Fatal("the dialog did not end")
				}
				reply(tc.status)
			}
		}
		if _, m := c.send("INVITE", hold); m.Status != tc.status {
			t.Errorf("%s: final response %d, want %d", tc.name, m.Status, tc.status)
		}
		k.sent = nil
		recv(t, b.got, "offer of the re-INVITE")
		if len(b.got) != 0 {
			t.Errorf("%s: the relay got\n%s", tc.name, <-b.got)
		}
	}
}

// iceSDP is answerSDP with ICE and SDES, 658 bytes: with the Call-ID and
// tags of TestG2ReinviteRestoreLong, as much as a restore may send.
var iceSDP = answerSDP + "a=ice-ufrag:8hhY\r\na=ice-pwd:asd88fgpdd777uzjYhagZgasd88asd8\r\n" +
	strings.Repeat("a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:WVNfX19zZW1jdGwgKCkgewkyMjA7fQp9CnVubGVz|1:32\r\n", 3) +
	strings.Repeat("a=candidate:1 1 UDP 213070 10.0.1.1 50000 typ host\r\n", 4)

// A record in two parts restores whole: the longest answer a restore can
// send, as one with ICE and SDES, goes back to the relay as it came.
func TestG2ReinviteRestoreLong(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, strict(kamailio.G2), uaList, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	// A To tag of 2 bytes, which the first answer's own check takes twice.
	u := newUA(t, "tt", iceSDP)
	c := k.dial("restore-ice", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	// The record keeps the exchange's flags.
	want := strings.Replace(leg(1, "a", "c", "f-restore-ice", "tt", iceSDP), ":replace-origin:", ":replace-origin strict-source port-latching:", 1)
	if vars := k.dlgVars("restore-ice"); vars["xa"] != want || vars["xa1"] == "" || vars["xa2"] != "" {
		t.Errorf("answer side %q, want the answer in two parts", vars["xa"])
	}
	u.re.Store(488)
	c.send("INVITE", hold)
	recv(t, b.got, "offer of the re-INVITE")
	recv(t, b.got, "restore's offer")
	req := recv(t, b.got, "restore's answer")
	if !bytes.Contains(req, []byte(sdpField(iceSDP))) {
		t.Errorf("the restore's answer has not the SDP:\n%s", req)
	}
	// The cookie, CSeq and source address as in TestG2InviteOfferSize.
	if n := len(req) + 24 + 9 + 6; n > 1117 {
		t.Errorf("the restore's answer takes %d bytes at the gate, want at most 1117:\n%s", n, req)
	}
}

// The restore holds the call's lock from its offer to its answer: a
// re-INVITE the callee sends while the relay is slow to answer the
// restore's offer reaches the relay only after the restore.
func TestG2RestoreBeforeNextOffer(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("restore-race", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	h := fmt.Sprintf("%x", md5.Sum([]byte("restore-race")))
	next := func(id string) {
		t.Helper()
		if req := recv(t, b.got, id); !bytes.Contains(req, []byte(id)) {
			t.Errorf("want %s next, got\n%s", id, req)
		}
	}
	b.slowOn.Store(new("-xo"))
	u.re.Store(0)
	k.sent = func() {
		select {
		case reply := <-u.later:
			reply(491)
		case <-time.After(5 * time.Second):
			t.Fatal("the re-INVITE did not reach the callee")
		}
		next(h + "-2-c-ro")
		// Sent earlier, it could reach a free worker and the call's lock
		// before the 491.
		next(h + "-2-c-v1-xo")
		k.post(c.fromCallee(strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1)))
	}
	if _, m := c.send("INVITE", hold); m.Status != 491 {
		t.Errorf("re-INVITE: final response %d, want the callee's 491", m.Status)
	}
	k.sent = nil
	next(h + "-2-c-v1-xa")
	next(h + "-1-e-ro")
}

// In glare the callee's own re-INVITE can take the call's lock before its
// 491 to the caller's. The relay then gets the callee's offer, the restore,
// the callee's offer again and the answer to it, and the dialog records the
// callee's exchange: the relay's last offer is the one that answer is for.
func TestG2GlareCalleeFirst(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("glare", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	caller := newUA(t, "f-glare", offer)
	caller.re.Store(0)
	u.re.Store(0)
	h := fmt.Sprintf("%x", md5.Sum([]byte("glare")))
	var ids []string
	var reqs [][]byte
	next := func(want string) {
		t.Helper()
		req := recv(t, b.got, want)
		ids, reqs = append(ids, ngField(req, "dra-request-id")), append(reqs, req)
	}
	sendonly := strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1)
	k.sent = func() {
		var reject func(int)
		select {
		case reject = <-u.later:
		case <-time.After(5 * time.Second):
			t.Fatal("the re-INVITE did not reach the callee")
		}
		next(h + "-2-c-ro")
		k.post(strings.Replace(c.fromCallee(sendonly), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
		next(h + "-1-e-ro")
		reject(491)
	}
	if _, m := c.send("INVITE", hold); m.Status != 491 {
		t.Errorf("re-INVITE: final response %d, want the callee's 491", m.Status)
	}
	k.sent = nil
	next("the restore's offer")
	next("the restore's answer")
	next("the callee's offer again")
	select {
	case accept := <-caller.later:
		accept(200)
	case <-time.After(5 * time.Second):
		t.Fatal("the callee's re-INVITE did not reach the caller")
	}
	next("the answer to the callee's offer")
	want := []string{h + "-2-c-ro", h + "-1-e-ro", h + "-2-c-v1-xo", h + "-2-c-v1-xa", h + "-2-c-v1-po", h + "-1-f-glare-a"}
	if !slices.Equal(ids, want) {
		t.Fatalf("the relay got %v, want %v", ids, want)
	}
	if ngField(reqs[4], "from-tag") != "callee" || ngField(reqs[4], "sdp") != ngField(reqs[1], "sdp") {
		t.Errorf("offer sent again\n%s\nwant the callee's\n%s", reqs[4], reqs[1])
	}
	// Written after the answer.
	var vars map[string]string
	if !eventually(func() bool {
		vars = k.dlgVars("glare")
		return strings.HasPrefix(vars["xo"], "2:o:e:callee:f-glare:") && strings.HasPrefix(vars["xa"], "2:a:e:callee:f-glare:")
	}) {
		t.Errorf("record %q and %q, want the callee's exchange as version 2", vars["xo"], vars["xa"])
	}
}

// A re-INVITE that tm cannot send counts as a failed restore for the set
// and leaves no pending offer behind: the restore of a later re-INVITE of
// the other side sends none again.
func TestG2PendingOfferNotRelayed(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("pof-not-relayed", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	c.cseq++
	// Kamailio has no IPv6 socket to send from.
	_, m := k.requestFrom(c.from, "INVITE pof-not-relayed", func(me string) string {
		return strings.Replace(c.in("INVITE", me, hold), "INVITE sip:callee@"+u.addr, "INVITE sip:callee@[::1]:9", 1)
	})
	if m.Status < 400 {
		t.Errorf("re-INVITE that cannot go out: final response %d, want an error", m.Status)
	}
	recv(t, b.got, "the offer of the re-INVITE")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-REINVITE-NOT-RELAYED set=1 ci=pof-not-relayed", 10*time.Second); err != nil {
		t.Error(err)
	}
	if n := k.value("resf", 1); n != "1" {
		t.Errorf("failed restores of set 1: %s, want 1", n)
	}
	caller := newUA(t, "f-pof-not-relayed", offer)
	caller.re.Store(488)
	k.post(strings.Replace(c.fromCallee(strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1)), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
	h := fmt.Sprintf("%x", md5.Sum([]byte("pof-not-relayed")))
	for _, id := range []string{h + "-1-e-ro", h + "-1-e-v1-xo", h + "-1-e-v1-xa"} {
		if req := recv(t, b.got, id); ngField(req, "dra-request-id") != id {
			t.Fatalf("want %s next, got\n%s", id, req)
		}
	}
	// The reply route has ended once the callee has the 488.
	u.next(t, "SIP/2.0 488")
	if len(b.got) != 0 {
		t.Errorf("after the restore the relay got\n%s", <-b.got)
	}
}

// An offer sent again after a restore that the relay refuses, or never
// answers, leaves the relay on the restore's offer, which the answer to
// come is not for; it counts for the set as a restore that failed would.
func TestG2PendingOfferFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, table string
		drop        bool
	}{{"refused", "resf", false}, {"no-reply", "resu", true}} {
		t.Run(tc.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startG2(t, b.sock(1)+shortTries)
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			u := newUA(t, "callee", answerSDP)
			id := "resent-" + tc.name
			c := k.dial(id, offer, u)
			recv(t, b.got, "offer")
			recv(t, b.got, "answer")
			if tc.drop {
				b.dropOn.Store(new("-v1-po"))
			} else {
				b.failOn.Store(new("-v1-po"))
			}
			caller := newUA(t, "f-"+id, offer)
			caller.re.Store(0)
			u.re.Store(0)
			h := fmt.Sprintf("%x", md5.Sum([]byte(id)))
			next := func(want string) {
				t.Helper()
				if req := recv(t, b.got, want); ngField(req, "dra-request-id") != want {
					t.Fatalf("want %s next, got\n%s", want, req)
				}
			}
			// The callee's re-INVITE is offered before its 491 to the caller's.
			k.sent = func() {
				var reject func(int)
				select {
				case reject = <-u.later:
				case <-time.After(5 * time.Second):
					t.Fatal("the re-INVITE did not reach the callee")
				}
				next(h + "-2-c-ro")
				k.post(strings.Replace(c.fromCallee(strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1)), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
				next(h + "-1-e-ro")
				reject(491)
			}
			if _, m := c.send("INVITE", hold); m.Status != 491 {
				t.Errorf("re-INVITE: final response %d, want the callee's 491", m.Status)
			}
			k.sent = nil
			next(h + "-2-c-v1-xo")
			next(h + "-2-c-v1-xa")
			next(h + "-2-c-v1-po")
			if n := k.value(tc.table, 1); n != "1" {
				t.Errorf("%s of set 1 after an offer sent again got %s: %s, want 1", tc.table, tc.name, n)
			}
		})
	}
}

// The callee's re-INVITE may have its offer at the relay when the caller's
// re-INVITE gets an error for its own offer. Without WITH_ROLLBACK nothing
// is restored from the request route, so the callee's offer does not go
// again.
func TestG2PendingOfferAfterOfferError(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("pof-offer-error", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	caller := newUA(t, "f-pof-offer-error", offer)
	caller.re.Store(0)
	h := fmt.Sprintf("%x", md5.Sum([]byte("pof-offer-error")))
	var ids []string
	next := func(want string) {
		t.Helper()
		ids = append(ids, ngField(recv(t, b.got, want), "dra-request-id"))
	}
	k.post(strings.Replace(c.fromCallee(strings.Replace(answerSDP, "a=sendrecv", "a=sendonly", 1)), "sip:caller@127.0.0.1:9", "sip:caller@"+caller.addr, 1))
	next("the callee's offer")
	var accept func(int)
	select {
	case accept = <-caller.later:
	case <-time.After(5 * time.Second):
		t.Fatal("the callee's re-INVITE did not reach the caller")
	}
	b.failOn.Store(new(h + "-2-c-ro"))
	if _, m := c.send("INVITE", hold); m.Status != 500 {
		t.Errorf("re-INVITE whose offer fails: final response %d, want 500", m.Status)
	}
	next("the caller's offer")
	accept(200)
	next("the answer to the callee's offer")
	want := []string{h + "-1-e-ro", h + "-2-c-ro", h + "-1-f-pof-offer-error-a"}
	if !slices.Equal(ids, want) {
		t.Errorf("the relay got %v, want %v", ids, want)
	}
}

// A re-INVITE the callee never answers times out, which ends the dialog:
// no restore, and a line says why.
func TestG2ReinviteTimeout(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1)+"modparam(\"tm\", \"fr_timer\", 2000)\n")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("timeout", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	u.re.Store(0)
	if _, m := c.send("INVITE", hold); m.Status != 408 {
		t.Errorf("re-INVITE without an answer: final response %d, want 408", m.Status)
	}
	recv(t, b.got, "offer of the re-INVITE")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-NO-RESTORE dialog-ends rs=408 ci=timeout", 10*time.Second); err != nil {
		t.Error(err)
	}
	if len(b.got) != 0 {
		t.Errorf("the relay got\n%s", <-b.got)
	}
}

// A canceled re-INVITE that the callee never ends gets tm's 487, and the
// call goes on, so the relay gets the rollback. Without WITH_ROLLBACK the
// outcome counts as unknown, and a late 487 still brings the restore.
func TestG2CancelNoFinalReply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, table string
		cfg         []byte
		undo, late  []string
	}{
		{"rollback", "rbk1", rollbackCfg, []string{"rb"}, nil},
		{"restore", "resu", kamailio.G2, nil, []string{"v1-xo", "v1-xa"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newNGBackend(t, false)
			k := startCfg(t, tc.cfg, uaList, b.sock(1)+"modparam(\"tm\", \"fr_inv_timer\", 2000)\n")
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			u := newUA(t, "callee", answerSDP)
			c := k.dial("cancel-silent-"+tc.name, offer, u)
			recv(t, b.got, "offer")
			recv(t, b.got, "answer")
			u.re.Store(0)
			var reply func(int)
			k.sent = func() { reply = c.cancelRinging(t) }
			if _, m := c.send("INVITE", hold); m.Status != 487 {
				t.Errorf("canceled re-INVITE: final response %d, want tm's 487", m.Status)
			}
			k.sent = nil
			recv(t, b.got, "offer of the re-INVITE")
			id := fmt.Sprintf("%x-2-c-", md5.Sum([]byte(c.id)))
			next := func(steps []string) {
				t.Helper()
				for _, step := range steps {
					if got := ngField(recv(t, b.got, step), "dra-request-id"); got != id+step {
						t.Errorf("the relay got request %s, want %s", got, id+step)
					}
				}
			}
			next(tc.undo)
			if n := k.value(tc.table, 1); n != "1" {
				t.Errorf("%s of set 1: %s, want 1", tc.table, n)
			}
			reply(487)
			next(tc.late)
			if log := k.settledLog("G2-NO-RESTORE"); log != "" || len(b.got) != 0 {
				t.Errorf("the relay got %d more requests, and Kamailio logged:\n%s", len(b.got), log)
			}
		})
	}
}

// Once the callee's own re-INVITE has succeeded, the end of a canceled one
// of the caller undoes nothing.
func TestG2CancelNoFinalReplyLate(t *testing.T) {
	b := newNGBackend(t, false)
	k := startCfg(t, rollbackCfg, uaList, b.sock(1)+"modparam(\"tm\", \"fr_inv_timer\", 4000)\n")
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u, caller := newUA(t, "callee", answerSDP), newUA(t, "f-cancel-late", offer)
	c := k.dial("cancel-late", offer, u)
	u.re.Store(0)
	caller.re.Store(200)
	k.sent = func() {
		c.cancelRinging(t)
		u.send(k, c.fromCalleeAt(caller, 1, held))
		u.next(t, "SIP/2.0 200")
	}
	if _, m := c.send("INVITE", hold); m.Status != 487 {
		t.Errorf("canceled re-INVITE: final response %d, want tm's 487", m.Status)
	}
	k.sent = nil
	for _, want := range []string{"offer", "answer", "offer", "offer", "answer"} {
		if got := ngField(recv(t, b.got, want), "command"); got != want {
			t.Errorf("the relay got a command %s, want %s", got, want)
		}
	}
	if len(b.got) != 0 {
		t.Errorf("after the callee's exchange the relay got %d requests, want none", len(b.got))
	}
	if _, err := k.call("htable.get", "resu", "s:1"); err == nil {
		t.Errorf("unknown outcomes of set 1: %s, want none", k.value("resu", 1))
	}
}

// A restore the relay refuses leaves the call's media on the rejected offer,
// which nothing else would show, so Kamailio logs it and counts it for the
// set. It neither retries nor goes on to the answer.
func TestG2RestoreFails(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("restore-fails", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	b.failOn.Store(new("-xo"))
	u.re.Store(488)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Errorf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	recv(t, b.got, "offer of the re-INVITE")
	if req := recv(t, b.got, "restore's offer"); !bytes.Contains(req, []byte("-c-v1-xo")) {
		t.Errorf("want the restore's offer, got\n%s", req)
	}
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-RESTORE-FAILED rc=-2 set=1 ci=restore-fails", 10*time.Second); err != nil {
		t.Error(err)
	}
	if n := k.value("resf", 1); n != "1" {
		t.Errorf("failed restores of set 1: %s, want 1", n)
	}
	if len(b.got) != 0 {
		t.Errorf("after the failed restore offer the relay got\n%s", <-b.got)
	}
}

// A restore offer the relay never answers may have been applied, so
// Kamailio logs it and counts it apart from refusals. The module resends
// it under the same request ID, and nothing else follows.
func TestG2RestoreUnknown(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1)+shortTries)
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("restore-unknown", offer, u)
	recv(t, b.got, "offer")
	recv(t, b.got, "answer")
	b.dropOn.Store(new("-xo"))
	u.re.Store(488)
	if _, m := c.send("INVITE", hold); m.Status != 488 {
		t.Errorf("re-INVITE: final response %d, want the callee's 488", m.Status)
	}
	recv(t, b.got, "offer of the re-INVITE")
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-RESTORE-UNKNOWN rc=-4 set=1 ci=restore-unknown", 10*time.Second); err != nil {
		t.Error(err)
	}
	if n := k.value("resu", 1); n != "1" {
		t.Errorf("restores of set 1 without a reply: %s, want 1", n)
	}
	var sent int
	for len(b.got) > 0 {
		if req := <-b.got; !bytes.Contains(req, []byte("-2-c-v1-xo")) {
			t.Errorf("want only copies of the restore's offer, got\n%s", req)
		}
		sent++
	}
	if sent < 2 {
		t.Errorf("the restore's offer went %d times, want it resent", sent)
	}
}
