//go:build g0a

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
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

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
// or not at all while re is 0, with held on a 200. It passes every request
// on to got.
type ua struct {
	addr string
	tag  string
	sdp  string
	got  chan []byte
	re   atomic.Int32
}

func newUA(t *testing.T, tag, sdp string) *ua {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	u := &ua{addr: c.LocalAddr().String(), tag: tag, sdp: sdp, got: make(chan []byte, 16)}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			select {
			case u.got <- bytes.Clone(buf[:n]):
			default:
			}
			head, _, _ := strings.Cut(string(buf[:n]), "\r\n\r\n")
			if !strings.HasPrefix(head, "INVITE ") {
				continue
			}
			status, sdp, resp := 200, u.sdp, ""
			for _, l := range strings.Split(head, "\r\n")[1:] {
				name, _, _ := strings.Cut(l, ":")
				switch strings.ToLower(name) {
				case "via", "record-route", "from", "call-id", "cseq":
					resp += l + "\r\n"
				case "to":
					if strings.Contains(l, ";tag=") {
						status, sdp = int(u.re.Load()), held
					} else {
						l += ";tag=" + u.tag
					}
					resp += l + "\r\n"
				}
			}
			switch status {
			case 0:
			case 200:
				_, _ = c.WriteToUDP([]byte("SIP/2.0 200 OK\r\n"+resp+"Contact: <sip:callee@"+u.addr+">\r\n"+
					fmt.Sprintf("Content-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", len(sdp), sdp)), from)
			default:
				_, _ = c.WriteToUDP([]byte(fmt.Sprintf("SIP/2.0 %d Rejected\r\n", status)+resp+"Content-Length: 0\r\n\r\n"), from)
			}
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
	k     *g2
	id    string
	u     *ua
	route string // the Record-Route of the 200
	cseq  int
}

var recordRoute = regexp.MustCompile(`(?m)^Record-Route: (.+)\r$`)

// dial makes a call to u and acknowledges its 200.
func (k *g2) dial(id string, u *ua) *call {
	k.t.Helper()
	raw, m := k.invite(id, "callee@"+u.addr)
	rr := recordRoute.FindSubmatch(raw)
	if m.Status != 200 || rr == nil {
		k.t.Fatalf("INVITE %s: got\n%s\nwant a 200 with a Record-Route", id, raw)
	}
	c := &call{k: k, id: id, u: u, route: string(rr[1]), cseq: 1}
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
	s, err := net.Dial("udp4", c.k.sip.String())
	if err != nil {
		c.k.t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.Write([]byte(c.in("ACK", "127.0.0.1:9", ""))); err != nil {
		c.k.t.Fatal(err)
	}
}

// send sends method with sdp in the dialog, with the next CSeq, and returns
// its final response.
func (c *call) send(method, sdp string) ([]byte, sipmsg.Message) {
	c.k.t.Helper()
	c.cseq++
	return c.k.request(method+" "+c.id, func(me string) string { return c.in(method, me, sdp) })
}

// The ACK of a 2xx goes on to the callee through the dialog's route, and an
// UPDATE gets 488: the profile has none.
func TestG2InDialog(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	u := newUA(t, "callee", answerSDP)
	c := k.dial("in-dialog", u)
	u.next(t, "ACK")
	if _, m := c.send("UPDATE", offer); m.Status != 488 {
		t.Errorf("UPDATE: final response %d, want 488", m.Status)
	}
}
