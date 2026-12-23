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

package sip

import (
	"crypto/md5"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// m13Logs returns ua-a's and ua-b's sip.log of an M13 call.
func m13Logs(t *testing.T) (a, b []SIPLine) {
	t.Helper()
	a, err := ReadSIPLog(filepath.Join("testdata", "m13", "ua-a", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	b, err = ReadSIPLog(filepath.Join("testdata", "m13", "ua-b", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func TestM13SIP(t *testing.T) {
	a, b := m13Logs(t)
	t0, first, ok := established(a)
	cs := reinvites(a, first)
	if !ok || !t0.Equal(a[3].At) || first != 1 || !slices.Equal(cs, []uint32{2, 3}) {
		t.Fatalf("got t0 %s, INVITE %d, re-INVITEs %v, %v; want %s, 1, [2 3]", t0, first, cs, ok, a[3].At)
	}
	if _, _, ok := established(slices.Delete(slices.Clone(a), 3, 4)); ok {
		t.Error("no 200 at ua-a: the call was established")
	}
	at := func(lines []SIPLine, start string, cseq uint32) int {
		return slices.IndexFunc(lines, func(l SIPLine) bool { return strings.HasPrefix(l.Start, start) && l.CSeq == cseq })
	}
	for _, c := range []struct {
		name string
		edit func(a, b []SIPLine) ([]SIPLine, []SIPLine)
		want string
	}{
		{"the fixture", func(a, b []SIPLine) ([]SIPLine, []SIPLine) { return a, b }, ""},
		{"a 488 of Kamailio's", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return a, slices.Delete(b, at(b, "INVITE", 2), at(b, "SIP/2.0 488", 2)+1)
		}, "re-INVITE 2 did not reach ua-b"},
		{"a 486 of ua-b's", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "SIP/2.0 488", 2)].Status = 486
			return a, b
		}, "ua-b answered re-INVITE 2 with 486, want 488"},
		{"a 500 at ua-a", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[at(a, "SIP/2.0 491", 3)].Status = 500
			return a, b
		}, "ua-a got 500 to re-INVITE 3, ua-b sent 491"},
		{"one re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, at(a, "INVITE", 3), at(a, "ACK", 3)+1), b
		}, "ua-a sent re-INVITEs [2], want 2"},
		{"an early BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[at(a, "BYE", 4)].At = t0.Add(29 * time.Second)
			return a, b
		}, "ua-a: the BYE at 04:00:29 came before 04:00:30"},
		{"a CANCEL", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "BYE", 4), SIPLine{Sent: true, Start: "CANCEL sip:ua-b@10.77.0.22:5060 SIP/2.0", CSeq: 3, Method: "CANCEL"}), b
		}, `ua-a: "CANCEL sip:ua-b@10.77.0.22:5060 SIP/2.0" (3 CANCEL) came first`},
		{"a 100 to a re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "SIP/2.0 488", 2), SIPLine{Start: "SIP/2.0 100 trying", Status: 100, CSeq: 2, Method: "INVITE"}), b
		}, ""},
		{"ua-b's clock behind", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "BYE", 4)].At = t0.Add(m13Length - 500*time.Microsecond)
			return a, b
		}, ""},
		{"a 408", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "BYE", 4), SIPLine{Start: "SIP/2.0 408 Request Timeout", Status: 408, CSeq: 4, Method: "INFO"}), b
		}, `ua-a: "SIP/2.0 408 Request Timeout" (4 INFO) came first`},
		{"a 481", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Insert(a, at(a, "BYE", 4), SIPLine{Start: "SIP/2.0 481 Call/Transaction Does Not Exist", Status: 481, CSeq: 4, Method: "INFO"}), b
		}, `ua-a: "SIP/2.0 481 Call/Transaction Does Not Exist" (4 INFO) came first`},
		{"a BYE ua-b got early", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "BYE", 4)].At = t0.Add(29 * time.Second)
			return a, b
		}, "ua-b: the BYE at 04:00:29 came before 04:00:30"},
		{"a BYE ua-b sent", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "BYE", 4)].Sent = true
			return a, b
		}, `ua-b: "BYE sip:ua-b@10.77.0.22:5060 SIP/2.0" (4 BYE) came first`},
		{"no BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return a[:at(a, "BYE", 4)], b
		}, "ua-a: no BYE"},
	} {
		ca, cb := c.edit(slices.Clone(a), slices.Clone(b))
		if got := strings.Join(m13SIP(ca, cb, t0, reinvites(ca, first), time.Millisecond), "; "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// m13NG returns the NG requests of an M13 call to its relay, with the
// restore after each re-INVITE, and the hex MD5 of its Call-ID.
func m13NG() ([]capture.UDP, string) {
	h := fmt.Sprintf("%x", md5.Sum([]byte("m13")))
	offer, answer, hold := "v=0 sendrecv a", "v=0 sendrecv b", "v=0 sendonly a"
	ng := func(ms int, cmd, id, sdp string, tags ...string) capture.UDP {
		kv := []string{"command", cmd, "call-id", "m13", "from-tag", "fa"}
		if len(tags) > 0 {
			kv = append(kv, "to-tag", tags[0])
		}
		return ngDatagram(ms, kamNG, relayNG, append(kv, "sdp", sdp, "dra-request-id", id)...)
	}
	udps := []capture.UDP{ng(0, "offer", h+"-1-0-o", offer), ng(50, "answer", h+"-1-tb-a", answer, "tb")}
	for _, c := range []int{2, 3} {
		id := fmt.Sprintf("%s-%d-c-", h, c)
		udps = append(udps, ng(c*10000, "offer", id+"ro", hold, "tb"),
			ng(c*10000+20, "offer", id+"v1-xo", offer, "tb"), ng(c*10000+21, "answer", id+"v1-xa", answer, "tb"))
	}
	return udps, h
}

func TestM13Restored(t *testing.T) {
	udps, h := m13NG()
	for _, c := range []struct {
		name string
		edit func([]capture.UDP) []capture.UDP
		want string
	}{
		{"the restores", func(u []capture.UDP) []capture.UDP { return u }, ""},
		{"no restore's answer", func(u []capture.UDP) []capture.UDP { return u[:len(u)-1] },
			"re-INVITE 3: no answer " + h + "-3-...-v1-xa after the one before"},
		{"a restore before the offer", func(u []capture.UDP) []capture.UDP { return append(u[:2], u[3], u[4], u[2], u[5], u[6], u[7]) },
			"re-INVITE 2: no offer " + h + "-2-...-v1-xo after the one before"},
		{"the hold's SDP restored", func(u []capture.UDP) []capture.UDP {
			u[3] = ngDatagram(20020, kamNG, relayNG, "command", "offer", "call-id", "m13", "from-tag", "fa", "to-tag", "tb",
				"sdp", "v=0 sendonly a", "dra-request-id", h+"-2-c-v1-xo")
			return u
		}, `re-INVITE 2: the restore's offer has not the first offer's SDP and tags ["fa" "tb"]`},
		{"no to-tag", func(u []capture.UDP) []capture.UDP {
			u[7] = ngDatagram(30021, kamNG, relayNG, "command", "answer", "call-id", "m13", "from-tag", "fa",
				"sdp", "v=0 sendrecv b", "dra-request-id", h+"-3-c-v1-xa")
			return u
		}, `re-INVITE 3: the restore's answer has not the first answer's SDP and tags ["fa" "tb"]`},
		{"no first answer", func(u []capture.UDP) []capture.UDP { return u[:1] }, "no offer and answer of the call"},
	} {
		reqs, err := g2.KamailioRequests(c.edit(slices.Clone(udps)), kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fails, notes := restored(reqs, "m13", []uint32{2, 3})
		if got := strings.Join(fails, "; "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if c.want == "" && !slices.Equal(notes, []string{"re-INVITE 2: 21ms from its offer to the restore's answer", "re-INVITE 3: 21ms from its offer to the restore's answer"}) {
			t.Errorf("%s: notes %q, want 21ms for each re-INVITE", c.name, notes)
		}
	}
}

func TestM13Deleted(t *testing.T) {
	bye := testTime.Add(30 * time.Second)
	del := func(s int, kv ...string) capture.UDP {
		return ngDatagram(s*1000, kamNG, relayNG, append([]string{"command", "delete", "call-id", "m13", "from-tag", "fa"}, kv...)...)
	}
	reply := func(id, result string, warning bool) journal.Record {
		return journal.Record{Kind: journal.Reply, ID: id, CallID: "m13", Result: result, Warning: warning}
	}
	after := del(31, "dra-request-id", "d1")
	ok := []journal.Record{{Kind: journal.Request, ID: "d1", CallID: "m13"}, reply("d1", "ok", false)}
	offers, _ := m13NG()
	for _, c := range []struct {
		name      string
		udps      []capture.UDP
		records   []journal.Record
		want, why string
	}{
		{"one delete after the BYE", []capture.UDP{after}, ok, "", ""},
		{"offers and answers before the BYE", append(slices.Clone(offers[:5]), after), ok, "", ""},
		{"a delete before the BYE", []capture.UDP{del(29, "dra-request-id", "d0"), after}, ok,
			"a delete of the call at 04:00:29.000, before the BYE", ""},
		{"a branch's delete", []capture.UDP{del(15, "via-branch", "z9hG4bK1", "dra-request-id", "d0"), after}, ok,
			"", "a delete of via-branch z9hG4bK1 at 04:00:15.000"},
		{"an error", []capture.UDP{after}, []journal.Record{reply("d1", "error", false)},
			"no delete of the call after the BYE that the relay accepted", ""},
		{"a warning", []capture.UDP{after}, []journal.Record{reply("d1", "ok", true)},
			"no delete of the call after the BYE that the relay accepted", ""},
		{"only a branch's", []capture.UDP{del(31, "via-branch", "z9hG4bK1", "dra-request-id", "d1")}, ok,
			"no delete of the call after the BYE that the relay accepted", ""},
		{"no request ID", []capture.UDP{del(31)}, append(ok, reply("", "ok", false)),
			"no delete of the call after the BYE that the relay accepted", ""},
	} {
		reqs, err := g2.KamailioRequests(c.udps, kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fails, notes := deleted(reqs, c.records, bye)
		if got, why := strings.Join(fails, "; "), strings.Join(notes, "; "); got != c.want || why != c.why {
			t.Errorf("%s: got %q and notes %q, want %q and %q", c.name, got, why, c.want, c.why)
		}
	}
}

func TestM13Relayed(t *testing.T) {
	relay := netip.MustParseAddrPort("10.77.0.11:20096")
	sdp := func(ip string, port int) string {
		return fmt.Sprintf("v=0\r\no=- 1 2 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\na=sendonly\r\n", ip, ip, port)
	}
	invite := func(cseq, ip string, port int) capture.UDP {
		return sipDatagram(0, kamSIP, uaBSIP, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", cseq+" INVITE", sdp(ip, port), [2]string{"content-type", "application/sdp"})
	}
	for _, c := range []struct {
		name string
		udps []capture.UDP
		want string
	}{
		{"through the relay", []capture.UDP{invite("2", "10.77.0.11", 20096), invite("3", "10.77.0.11", 20096)}, ""},
		{"ua-a's address", []capture.UDP{invite("2", "10.77.0.21", 4000), invite("3", "10.77.0.11", 20096)},
			"re-INVITE 2 reached 10.77.0.22:5060 without the relay's 10.77.0.11:20096"},
		{"ua-a's address, the relay's port", []capture.UDP{invite("2", "10.77.0.21", 20096), invite("3", "10.77.0.11", 20096)},
			"re-INVITE 2 reached 10.77.0.22:5060 without the relay's 10.77.0.11:20096"},
		{"another port", []capture.UDP{invite("2", "10.77.0.11", 20096), invite("3", "10.77.0.11", 20098)},
			"re-INVITE 3 reached 10.77.0.22:5060 without the relay's 10.77.0.11:20096"},
		{"not sent", []capture.UDP{invite("2", "10.77.0.11", 20096)},
			"re-INVITE 3 reached 10.77.0.22:5060 without the relay's 10.77.0.11:20096"},
	} {
		if got := strings.Join(relayed(c.udps, kamSIP, uaBSIP, "m13", []uint32{2, 3}, relay), "; "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
