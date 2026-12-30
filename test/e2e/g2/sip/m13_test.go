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
	"bytes"
	"crypto/md5"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipua"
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
	if _, _, ok := established(a[1:]); ok {
		t.Error("the 200 before the first INVITE of ua-a's log: the call was established")
	}
	if _, _, ok := established(slices.Concat(a[:3], a[4:5], a[3:4], a[5:])); ok {
		t.Error("only a later copy of the 200, after the ACK: the call was established")
	}
	if _, _, ok := established([]SIPLine{a[0], {Status: 200, CSeq: 2, Method: "INVITE"}}); ok {
		t.Error("only a re-INVITE's 200: the call was established")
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
		}, "ua-a got 500 to re-INVITE 3, want 491"},
		{"no response of ua-b's", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return a, slices.Delete(b, at(b, "SIP/2.0 491", 3), at(b, "SIP/2.0 491", 3)+1)
		}, "ua-b sent no final response to re-INVITE 3"},
		{"no response at ua-a", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, at(a, "SIP/2.0 491", 3), at(a, "SIP/2.0 491", 3)+1), b
		}, "ua-a got no final response to re-INVITE 3"},
		{"one re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, at(a, "INVITE", 3), at(a, "ACK", 3)+1), b
		}, "ua-a sent re-INVITEs [2], want 2"},
		{"only the other re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, at(a, "INVITE", 2), at(a, "ACK", 2)+1), b
		}, "ua-a sent re-INVITEs [3], want 2"},
		{"only the other re-INVITE, a 486 of ua-b's and a 500 at ua-a", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "SIP/2.0 491", 3)].Status = 486
			a[at(a, "SIP/2.0 491", 3)].Status = 500
			return slices.Delete(a, at(a, "INVITE", 2), at(a, "ACK", 2)+1), b
		}, "ua-b answered re-INVITE 3 with 486, want 491; ua-a got 500 to re-INVITE 3, want 491; ua-a sent re-INVITEs [3], want 2"},
		{"an early BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[at(a, "BYE", 4)].At = t0.Add(29 * time.Second)
			return a, b
		}, "ua-a: the BYE at 04:00:29.050 came before 04:00:30.050"},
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
		}, "ua-b: the BYE at 04:00:29.050 came before 04:00:30.049"},
		{"a BYE ua-b sent", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			b[at(b, "BYE", 4)].Sent = true
			return a, b
		}, `ua-b: "BYE sip:ua-b@10.77.0.22:5060 SIP/2.0" (4 BYE) came first`},
		{"no BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return a[:at(a, "BYE", 4)], b
		}, ""}, // cut voids it
		{"only the answer to the BYE in both logs", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			i, j := at(a, "BYE", 4), at(b, "BYE", 4)
			return slices.Delete(a, i, i+1), slices.Delete(b, j, j+1)
		}, ""}, // cut voids it
		{"only an early answer to the BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			i := at(a, "BYE", 4)
			a[i+1].At = t0.Add(29 * time.Second)
			return slices.Delete(a, i, i+1), b
		}, "ua-a: the answer to the BYE at 04:00:29.050 came before 04:00:30.050"},
		{"only ua-a's answer to a BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			i := at(a, "BYE", 4)
			a[i+1].Sent = true
			return slices.Delete(a, i, i+1), b
		}, `ua-a: "SIP/2.0 200 OK" (4 BYE) came first`},
		{"only a 408 to the BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			i := at(a, "BYE", 4)
			a[i+1].Start, a[i+1].Status = "SIP/2.0 408 Request Timeout", 408
			return slices.Delete(a, i, i+1), b
		}, `ua-a: "SIP/2.0 408 Request Timeout" (4 BYE) came first`},
		{"only a 481 to the BYE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			i := at(a, "BYE", 4)
			a[i+1].Start, a[i+1].Status = "SIP/2.0 481 Call/Transaction Does Not Exist", 481
			return slices.Delete(a, i, i+1), b
		}, `ua-a: "SIP/2.0 481 Call/Transaction Does Not Exist" (4 BYE) came first`},
	} {
		ca, cb := c.edit(slices.Clone(a), slices.Clone(b))
		fails, lacksA, lacksB := m13SIP(ca, cb, t0, m13Length, reinvites(ca, first), m13Codes, time.Millisecond)
		if got := strings.Join(slices.Concat(fails, lacksA, lacksB), "; "); got != c.want {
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
		name          string
		edit          func([]capture.UDP) []capture.UDP
		want, missing string
	}{
		{"the restores", func(u []capture.UDP) []capture.UDP { return u }, "", ""},
		{"no restore's answer", func(u []capture.UDP) []capture.UDP { return u[:len(u)-1] },
			"", "re-INVITE 3: no answer " + h + "-3-...-v1-xa"},
		{"a restore before the offer", func(u []capture.UDP) []capture.UDP { return append(u[:2], u[3], u[4], u[2], u[5], u[6], u[7]) },
			"re-INVITE 2: the offer " + h + "-2-...-v1-xo came before the offer " + h + "-2-c-ro; re-INVITE 2: the answer " + h + "-2-...-v1-xa came before the offer " + h + "-2-c-ro", ""},
		{"a restore's answer before its offer", func(u []capture.UDP) []capture.UDP { return append(u[:3], u[4], u[3], u[5], u[6], u[7]) },
			"re-INVITE 2: the answer " + h + "-2-...-v1-xa came before the offer " + h + "-2-c-v1-xo", ""},
		{"no refused offer, the hold's SDP restored", func(u []capture.UDP) []capture.UDP {
			u[3] = ngDatagram(20020, kamNG, relayNG, "command", "offer", "call-id", "m13", "from-tag", "fa", "to-tag", "tb",
				"sdp", "v=0 sendonly a", "dra-request-id", h+"-2-c-v1-xo")
			return slices.Delete(u, 2, 3)
		}, `re-INVITE 2: the restore's offer has not the SDP and tags ["fa" "tb"] of the offer of the call`, "re-INVITE 2: no offer " + h + "-2-...-ro"},
		{"the hold's SDP restored", func(u []capture.UDP) []capture.UDP {
			u[3] = ngDatagram(20020, kamNG, relayNG, "command", "offer", "call-id", "m13", "from-tag", "fa", "to-tag", "tb",
				"sdp", "v=0 sendonly a", "dra-request-id", h+"-2-c-v1-xo")
			return u
		}, `re-INVITE 2: the restore's offer has not the SDP and tags ["fa" "tb"] of the offer of the call`, ""},
		{"no to-tag", func(u []capture.UDP) []capture.UDP {
			u[7] = ngDatagram(30021, kamNG, relayNG, "command", "answer", "call-id", "m13", "from-tag", "fa",
				"sdp", "v=0 sendrecv b", "dra-request-id", h+"-3-c-v1-xa")
			return u
		}, `re-INVITE 3: the restore's answer has not the SDP and tags ["fa" "tb"] of the answer of the call`, ""},
		{"no first answer", func(u []capture.UDP) []capture.UDP { return u[:1] }, "", "no offer and answer of the call"},
		{"the first offer lost", func(u []capture.UDP) []capture.UDP { return u[1:] }, "", "no offer and answer of the call"},
		{"the first answer lost", func(u []capture.UDP) []capture.UDP { return slices.Delete(u, 1, 2) }, "", "no offer and answer of the call"},
	} {
		reqs, err := g2.KamailioRequests(c.edit(slices.Clone(udps)), kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fails, missing, notes := restored(reqs, "m13", []uint32{2, 3}, nil)
		if got, lacks := strings.Join(fails, "; "), strings.Join(missing, "; "); got != c.want || lacks != c.missing {
			t.Errorf("%s: got %q and missing %q, want %q and %q", c.name, got, lacks, c.want, c.missing)
		}
		if c.want == "" && c.missing == "" && !slices.Equal(notes, []string{"re-INVITE 2: 21ms from its offer to the restore's answer", "re-INVITE 3: 21ms from its offer to the restore's answer"}) {
			t.Errorf("%s: notes %q, want 21ms for each re-INVITE", c.name, notes)
		}
	}
}

// After an accepted re-INVITE, a refused one gets the restore of its
// exchange, not of the call's first.
func TestRestoredAfterAccepted(t *testing.T) {
	h := fmt.Sprintf("%x", md5.Sum([]byte("m13")))
	ng := func(ms int, cmd, id, sdp string) capture.UDP {
		return ngDatagram(ms, kamNG, relayNG, "command", cmd, "call-id", "m13", "from-tag", "fa", "to-tag", "tb", "sdp", sdp, "dra-request-id", h+id)
	}
	first := []capture.UDP{ng(0, "offer", "-1-0-o", "pcmu a"), ng(50, "answer", "-1-tb-a", "pcmu b")}
	change := []capture.UDP{ng(10000, "offer", "-2-c-ro", "pcma a"), ng(10020, "answer", "-2-tb-a", "pcma b")}
	back := []capture.UDP{ng(12000, "offer", "-3-c-ro", "pcmu a3"), ng(12020, "answer", "-3-tb-a", "pcmu b3")}
	refused := func(v int, a, b string) []capture.UDP {
		return []capture.UDP{ng(20000, "offer", "-4-c-ro", "pcmu a"), ng(20020, "offer", fmt.Sprintf("-4-c-v%d-xo", v), a), ng(20021, "answer", fmt.Sprintf("-4-c-v%d-xa", v), b)}
	}
	noRestore := func(v int) string {
		return fmt.Sprintf("re-INVITE 4: no offer %s-4-...-v%d-xo; re-INVITE 4: no answer %s-4-...-v%d-xa", h, v, h, v)
	}
	one, two := []uint32{2}, []uint32{2, 3}
	for _, c := range []struct {
		name          string
		udps          []capture.UDP
		accepted      []uint32
		want, missing string
	}{
		{"the accepted exchange", slices.Concat(first, change, refused(2, "pcma a", "pcma b")), one, "", ""},
		{"the last of two", slices.Concat(first, change, back, refused(3, "pcmu a3", "pcmu b3")), two, "", ""},
		{"another exchange's number", slices.Concat(first, change, refused(1, "pcma a", "pcma b")), one, "", noRestore(2)},
		{"the first exchange", slices.Concat(first, change, refused(2, "pcmu a", "pcmu b")), one,
			`re-INVITE 4: the restore's offer has not the SDP and tags ["fa" "tb"] of the offer of re-INVITE 2; ` +
				`re-INVITE 4: the restore's answer has not the SDP and tags ["fa" "tb"] of the answer of re-INVITE 2`, ""},
		{"no answer of the accepted one", slices.Concat(first, change[:1], refused(2, "pcma a", "pcma b")), one, "", "no offer and answer of re-INVITE 2"},
		{"no offer of the accepted one", slices.Concat(first, []capture.UDP{ng(10000, "offer", "-2-c-x", "pcma a")}, change[1:], refused(2, "pcma a", "pcma b")), one,
			"", "no offer and answer of re-INVITE 2"},
		{"another answer of the accepted one", slices.Concat(first, change[:1], []capture.UDP{ng(10020, "answer", "-2-c-x", "pcma b")}, refused(2, "pcma a", "pcma b")), one,
			"", "no offer and answer of re-INVITE 2"},
		{"no first offer", slices.Concat(first[1:], change, refused(2, "pcma a", "pcma b")), one, "", "no offer and answer of the call"},
		{"no first answer", slices.Concat(first[:1], change, refused(2, "pcma a", "pcma b")), one, "", "no offer and answer of the call"},
		{"no restore", slices.Concat(first, change, refused(2, "", "")[:1]), one, "", noRestore(2)},
	} {
		reqs, err := g2.KamailioRequests(c.udps, kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fails, missing, _ := restored(reqs, "m13", []uint32{4}, c.accepted)
		if got, lacks := strings.Join(fails, "; "), strings.Join(missing, "; "); got != c.want || lacks != c.missing {
			t.Errorf("%s: got %q and missing %q, want %q and %q", c.name, got, lacks, c.want, c.missing)
		}
	}
	if _, missing, _ := restored(nil, "m13", nil, nil); !slices.Equal(missing, []string{"no offer and answer of the call"}) {
		t.Errorf("no request and no re-INVITE: missing %q, want the call's first exchange", missing)
	}
}

func TestRestoreReplies(t *testing.T) {
	udps, h := m13NG()
	udps = udps[:5] // up to the restore after re-INVITE 2
	xo, xa := h+"-2-c-v1-xo", h+"-2-c-v1-xa"
	record := func(id, result string) journal.Record {
		return journal.Record{Kind: journal.Reply, ID: id, CallID: "m13", Result: result}
	}
	reply := func(q capture.UDP, src netip.AddrPort, body string) capture.UDP {
		cookie, _, _ := bytes.Cut(q.Payload, []byte(" "))
		return capture.UDP{At: q.At.Add(time.Millisecond), Src: src, Dst: kamNG, Payload: fmt.Appendf(nil, "%s %s", cookie, body)}
	}
	const ok, refused = "d6:result2:oke", "d6:result5:errore"
	both := []journal.Record{record(xo, "ok"), record(xa, "ok")}
	noXA := "no reply of the relay to the answer " + xa
	for _, c := range []struct {
		name          string
		records       []journal.Record
		replies       []capture.UDP
		want, missing string
	}{
		{"ok in the journal", both, nil, "", ""},
		{"ok in the capture", nil, []capture.UDP{reply(udps[3], relayNG, ok), reply(udps[4], relayNG, ok)}, "", ""},
		{"an error in the journal", []journal.Record{both[0], record(xa, "error")}, nil,
			"the relay answered the answer " + xa + ` with "error", want ok`, ""},
		{"an error in the capture only", both, []capture.UDP{reply(udps[3], relayNG, refused)},
			"the relay answered the offer " + xo + ` with "error", want ok`, ""},
		{"no reply to the answer", both[:1], nil, "", noXA},
		{"only its request in the journal", []journal.Record{both[0], {Kind: journal.Request, ID: xa, CallID: "m13"}}, nil, "", noXA},
		{"another relay's reply", both[:1], []capture.UDP{reply(udps[4], uaBSIP, ok)}, "", noXA},
		{"a reply that does not decode", both[:1], []capture.UDP{reply(udps[4], relayNG, "d6:res")}, "", noXA},
	} {
		reqs, err := g2.KamailioRequests(udps, kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatal(err)
		}
		fails, missing := restoreReplies(reqs, c.records, c.replies, relayNG)
		if got, lacks := strings.Join(fails, "; "), strings.Join(missing, "; "); got != c.want || lacks != c.missing {
			t.Errorf("%s: got %q and missing %q, want %q and %q", c.name, got, lacks, c.want, c.missing)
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
		name               string
		udps               []capture.UDP
		records            []journal.Record
		want, missing, why string
	}{
		{"one delete after the BYE", []capture.UDP{after}, ok, "", "", ""},
		{"offers and answers before the BYE", append(slices.Clone(offers[:5]), after), ok, "", "", ""},
		{"a delete before the BYE", []capture.UDP{del(29, "dra-request-id", "d0"), after}, ok,
			"a delete of the call at 04:00:29.000, before the BYE", "", ""},
		{"a branch's delete", []capture.UDP{del(15, "via-branch", "z9hG4bK1", "dra-request-id", "d0"), after}, ok,
			"", "", "a delete of via-branch z9hG4bK1 at 04:00:15.000"},
		{"an error", []capture.UDP{after}, []journal.Record{reply("d1", "error", false)},
			"the relay did not accept the delete of the call after the BYE", "", ""},
		{"a warning", []capture.UDP{after}, []journal.Record{reply("d1", "ok", true)},
			"the relay did not accept the delete of the call after the BYE", "", ""},
		{"no reply", []capture.UDP{after}, ok[:1],
			"the relay did not accept the delete of the call after the BYE", "", ""},
		{"another request's reply", []capture.UDP{after}, []journal.Record{reply("d2", "ok", false)},
			"the relay did not accept the delete of the call after the BYE", "", ""},
		{"only a branch's", []capture.UDP{del(31, "via-branch", "z9hG4bK1", "dra-request-id", "d1")}, ok,
			"", "no delete of the call after the BYE that the relay accepted", ""},
		{"no request ID", []capture.UDP{del(31)}, append(ok, reply("", "ok", false)),
			"", "no delete of the call after the BYE that the relay accepted", ""},
	} {
		reqs, err := g2.KamailioRequests(c.udps, kamNG.Addr(), relayNG, "m13")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fails, missing, notes := deleted(reqs, c.records, c.records != nil, bye)
		got, lacks, why := strings.Join(fails, "; "), strings.Join(missing, "; "), strings.Join(notes, "; ")
		if got != c.want || lacks != c.missing || why != c.why {
			t.Errorf("%s: got %q, missing %q and notes %q, want %q, %q and %q", c.name, got, lacks, why, c.want, c.missing, c.why)
		}
	}
}

// TestM13DeletedWithoutBYE deletes a call 12 s after its 200 that has no BYE
// of ua-a's.
func TestM13DeletedWithoutBYE(t *testing.T) {
	t.Parallel()
	r, c := ng13Run(t)
	t0 := r.A.SIP[3].At
	r = byeLost(byeLost(byeAfter(answeredAt(r, t0), m13Length), "ua-a"), "ua-b")
	// The capture ends before the BYE and the delete after it.
	drop(&r, func(u capture.UDP) bool { return u.At.After(t0.Add(25 * time.Second)) })
	at := t0.Add(12 * time.Second)
	del := ngDatagram(0, kamNG, relayNG, "command", "delete", "call-id", c.ID, "from-tag", "fa", "dra-request-id", "d1")
	del.At = at
	deletes := func(r Run) Run {
		r.Bridge = append(slices.Clone(r.Bridge), del)
		return r
	}
	lossy := deletes(r)
	lossy.BridgeStats.FragmentsDropped = 1
	unanswered := without(deletes(r), "SIP/2.0 200 ")
	unanswered.A.SIP, unanswered.B.SIP = r.A.SIP[:2], nil
	ended := deletes(r)
	bye := sipua.Msg{Start: "BYE sip:ua-a@10.77.0.21 SIP/2.0", Hdrs: [][2]string{{"call-id", c.ID}, {"cseq", "1 BYE"}}}
	ended.Bridge = append(ended.Bridge, capture.UDP{At: at.Add(-time.Second), Src: uaBSIP, Dst: kamSIP, Payload: bye.Bytes()})
	refused := ended
	refused.Journals = map[string][]journal.Record{c.Relay.Name: {{Kind: journal.Reply, ID: "d1", CallID: c.ID, Result: "error"}}}
	for _, tc := range []struct {
		name string
		run  Run
		want string
	}{
		{"no delete", r, ""},
		{"a delete", deletes(r), "before the BYE"},
		{"a delete, a fragment lost", lossy, ""},
		{"a delete, no answer", unanswered, ""},
		{"a delete after ua-b's BYE", ended, ""},
		{"the same, not accepted", refused, "did not accept the delete"},
	} {
		obs, _ := M13(tc.run, nil)
		if ng := obs[1]; (ng.Result == "fail") != (tc.want != "") || !strings.Contains(fmt.Sprint(ng.Reasons), tc.want) {
			t.Errorf("%s: m13-ng %s, want a failure %q: %q", tc.name, ng.Result, tc.want, ng.Reasons)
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
		name          string
		udps          []capture.UDP
		want, missing string
	}{
		{"through the relay", []capture.UDP{invite("2", "10.77.0.11", 20096), invite("3", "10.77.0.11", 20096)}, "", ""},
		{"ua-a's address", []capture.UDP{invite("2", "10.77.0.21", 4000), invite("3", "10.77.0.11", 20096)},
			"re-INVITE 2 reached 10.77.0.22:5060 without the relay's 10.77.0.11:20096", ""},
		{"ua-a's address, the relay's port", []capture.UDP{invite("2", "10.77.0.21", 20096), invite("3", "10.77.0.11", 20096)},
			"re-INVITE 2 reached 10.77.0.22:5060 without the relay's 10.77.0.11:20096", ""},
		{"another port", []capture.UDP{invite("2", "10.77.0.11", 20096), invite("3", "10.77.0.11", 20098)},
			"re-INVITE 3 reached 10.77.0.22:5060 without the relay's 10.77.0.11:20096", ""},
		{"not sent", []capture.UDP{invite("2", "10.77.0.11", 20096)}, "", "no re-INVITE 3 to 10.77.0.22:5060"},
	} {
		fails, missing := relayed(c.udps, kamSIP, uaBSIP, "m13", []uint32{2, 3}, relay)
		if got, lacks := strings.Join(fails, "; "), strings.Join(missing, "; "); got != c.want || lacks != c.missing {
			t.Errorf("%s: got %q and missing %q, want %q and %q", c.name, got, lacks, c.want, c.missing)
		}
	}
}

func TestM13(t *testing.T) {
	t.Parallel()
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = m13Logs(t)
	t0, _, _ := established(r.A.SIP)
	scripted(&r, t0, 31)
	bridged(&r, c.Legs)
	// m01 ran without gates, so its offer has no dra-* keys.
	r.Epochs = []v1alpha1.RelayEpoch{{}}
	// A delete to the other relay is not the call's.
	r.Bridge = append(slices.Clone(r.Bridge), capture.UDP{At: time.Date(2026, 12, 12, 12, 56, 0, 0, time.UTC),
		Src: netip.MustParseAddrPort("10.77.0.10:37619"), Dst: netip.MustParseAddrPort("10.77.0.12:25001"),
		Payload: []byte("c9 d7:command6:delete7:call-id32:LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQe")})
	reply, err := os.ReadFile(filepath.Join("testdata", "m13", "query.bencode"))
	if err != nil {
		t.Fatal(err)
	}
	const gate = "10.77.0.11:25001"
	query := []Query{{Relay: gate, CallID: c.ID, Reply: reply, At: t0.Add(25 * time.Second)}}
	obs, notes := M13(r, query)
	// m01 has no re-INVITEs, restores or gate journal.
	want := "m13-sip holds, m13-ng fail, m13-media holds, m13-query holds, m13-block holds"
	if got := kinds(obs); got != want || len(obs[1].Reasons) != 10 || !strings.Contains(string(obs[1].Reasons[0]), "re-INVITE 2: no offer") || notes != nil {
		t.Fatalf("M13 of m01 = %s, m13-ng %q, m13-query %q, notes %q; want %s, ten NG reasons", got, obs[1].Reasons, obs[3].Reasons, notes, want)
	}
	pcma := []Query{{Relay: gate, CallID: c.ID, Reply: bytes.Replace(reply, []byte("9:PCMU/8000"), []byte("9:PCMA/8000"), 1), At: query[0].At}}
	if obs, _ := M13(r, pcma); obs[2].Result != "fail" || obs[3].Result != "holds" {
		t.Errorf("a PCMA media in the query: got %s, want m13-media fail and m13-query holds", kinds(obs))
	}
	quiet := quietEdges(r, t0)
	if obs, _ := M13(quiet, query); obs[2].Result != "holds" {
		t.Errorf("quiet first and last seconds: got %s, m13-media %q; want m13-media holds", kinds(obs), obs[2].Reasons)
	}
	late := r
	late.B.In = slices.Clone(r.B.In)
	late.B.In[100].At = late.B.In[100].At.Add(20 * time.Millisecond)
	if obs, notes := M13(late, query); obs[2].Result != "holds" || len(notes) != 1 || !strings.Contains(notes[0], "from the UA's log to its peer's") {
		t.Errorf("a packet late at ua-b: got %s, notes %q; want m13-media holds and a note of the UA's transit", kinds(obs), notes)
	}
	quarantined := r
	quarantined.Epochs = []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{Block: "block-1"}}}
	quarantined.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "block-1"}}}
	if obs, _ := M13(quarantined, query); obs[4].Result != "fail" {
		t.Errorf("a quarantined block: got %s, want m13-block fail", kinds(obs))
	}
	nobye := r
	nobye.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("BYE ")) })
	if obs, _ := M13(nobye, query); !strings.Contains(fmt.Sprint(obs[1].Reasons), "the bridge capture has no BYE from ua-a") {
		t.Errorf("no BYE in the capture: m13-ng %q, want it void for that", obs[1].Reasons)
	}
	garbled := r
	garbled.Bridge = append(slices.Clone(r.Bridge), capture.UDP{At: time.Date(2026, 12, 12, 12, 56, 0, 0, time.UTC),
		Src: netip.MustParseAddrPort("10.77.0.10:37619"), Dst: netip.MustParseAddrPort("10.77.0.11:25001"), Payload: []byte("c10 d7:command")})
	if obs, _ := M13(garbled, query); !strings.Contains(fmt.Sprint(obs[1].Reasons), "is not an NG request") {
		t.Errorf("a datagram to the relay that is no NG request: m13-ng %q, want it void for that", obs[1].Reasons)
	}

	// Without re-INVITEs, and with a delete after the BYE that the call's
	// relay accepted, m13-ng holds.
	held := r
	held.A.SIP = slices.DeleteFunc(slices.Clone(r.A.SIP), func(l SIPLine) bool { return l.CSeq == 2 || l.CSeq == 3 })
	isBye := func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("BYE ")) }
	bye := r.Bridge[slices.IndexFunc(r.Bridge, isBye)].At
	// ms keeps the cookies apart: a second datagram under one cookie is a resend.
	del := func(b []capture.UDP, ms int, id string, at time.Time) []capture.UDP {
		u := ngDatagram(ms, kamNG, relayNG, "command", "delete", "call-id", c.ID, "from-tag", c.Keys["from-tag"], "dra-request-id", id)
		u.At = at
		b = append(slices.Clone(b), u)
		slices.SortStableFunc(b, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		return b
	}
	held.Bridge = del(r.Bridge, 1, "d1", bye.Add(time.Second))
	accepted := []journal.Record{{Kind: journal.Request, ID: "d1", CallID: c.ID}, {Kind: journal.Reply, ID: "d1", CallID: c.ID, Result: "ok"}}
	held.Journals = map[string][]journal.Record{c.Relay.Name: accepted}
	cut, early, other := held, held, held
	cut.Bridge = held.Bridge[:slices.IndexFunc(held.Bridge, isBye)]
	early.Bridge = del(held.Bridge, 2, "d0", bye.Add(-time.Second))
	other.Journals = map[string][]journal.Record{"relay-2": accepted}
	earlyOther, bare, noDelete := early, held, other
	noDelete.Bridge = r.Bridge
	earlyOther.Journals, bare.Journals = other.Journals, map[string][]journal.Record{c.Relay.Name: nil}
	// gone's capture lost the delete after the BYE that the journal shows.
	lossy, lossyEarly, gone, goneEarly, refused := held, early, held, held, held
	gone.Bridge, goneEarly.Bridge = r.Bridge, del(r.Bridge, 2, "d0", bye.Add(-time.Second))
	refused.Journals = map[string][]journal.Record{c.Relay.Name: {accepted[0], {Kind: journal.Reply, ID: "d1", CallID: c.ID, Result: "error"}}}
	for _, l := range []*Run{&lossy, &lossyEarly, &gone, &goneEarly, &refused} {
		l.BridgeStats.FragmentsDropped = 1
	}
	restore := ngDatagram(3, kamNG, relayNG, "command", "offer", "call-id", c.ID, "from-tag", "fa", "sdp", "v=0", "dra-request-id", "r-xo")
	restore.At = bye.Add(-time.Second)
	unrestored, unanswered, unkept := held, held, held
	for _, u := range []*Run{&unrestored, &unanswered, &unkept} {
		u.Bridge = append([]capture.UDP{restore}, held.Bridge...)
	}
	unrestored.Journals = map[string][]journal.Record{c.Relay.Name: append([]journal.Record{{Kind: journal.Reply, ID: "r-xo", CallID: c.ID, Result: "error"}}, accepted...)}
	unkept.Journals = other.Journals
	// The driver stopped a UA after the BYE, before or after a second of it.
	stoppedSoon := bare
	stoppedSoon.Bridge = r.Bridge
	stoppedLater := stoppedSoon
	stoppedSoon.A.Stopped, stoppedLater.B.Stopped = bye.Add(10*time.Millisecond), bye.Add(2*time.Second)
	lost := "the bridge capture has 1 fragments not put together"
	for _, h := range []struct {
		name string
		run  Run
		want string
		why  []string // how a void's reasons end
	}{
		{"a delete after the BYE", held, "holds", nil},
		{"a capture that ends before the BYE", cut, "void", []string{"the bridge capture has no BYE from ua-a"}},
		{"a delete before the BYE", early, "fail", nil},
		{"only the other relay's journal", other, "void", []string{"no journal of relay-1"}},
		{"that and no delete", noDelete, "fail", nil},
		{"that and a delete before the BYE", earlyOther, "fail", nil},
		{"a journal with no record", bare, "fail", nil},
		{"no delete, ua-a stopped 10 ms after the BYE", stoppedSoon, "void", []string{"no delete of the call after the BYE that the relay accepted"}},
		{"no delete, ua-b stopped 2 s after the BYE", stoppedLater, "fail", nil},
		{"a restore that the relay refused", unrestored, "fail", nil},
		{"a restore without a reply", unanswered, "fail", nil},
		{"that and only the other relay's journal", unkept, "void", []string{"no journal of relay-1"}},
		{"a capture with a fragment not put together", lossy, "void", []string{lost}},
		{"a delete before the BYE in that capture", lossyEarly, "fail", nil},
		{"that capture without the delete after the BYE", gone, "void", []string{"no delete of the call after the BYE that the relay accepted", lost}},
		{"that capture with only a delete before the BYE", goneEarly, "fail", nil},
		{"that capture with the delete after the BYE refused", refused, "fail", nil},
	} {
		t.Run(h.name, func(t *testing.T) {
			t.Parallel()
			obs, _ := M13(h.run, query)
			ok := string(obs[1].Result) == h.want && (h.want != "void" || len(obs[1].Reasons) == len(h.why))
			for i, w := range h.why {
				ok = ok && strings.HasSuffix(string(obs[1].Reasons[i]), w)
			}
			if !ok {
				t.Errorf("m13-ng %s %q, want %s ending %q", obs[1].Result, obs[1].Reasons, h.want, h.why)
			}
		})
	}
	for _, q := range []struct {
		name    string
		queries []Query
		want    string
	}{
		{"no reply", nil, "void"},
		{"a reply about another call", []Query{{Relay: gate, CallID: "c2", Reply: reply}}, "void"},
		{"the other relay's reply", []Query{{Relay: "10.77.0.12:25001", CallID: c.ID, Reply: reply}}, "void"},
		{"a reply without tags", []Query{{Relay: gate, CallID: c.ID, Reply: []byte("de"), At: query[0].At}}, "fail"},
	} {
		if obs, _ := M13(r, q.queries); string(obs[3].Result) != q.want {
			t.Errorf("%s: m13-query %s %q, want %s", q.name, obs[3].Result, obs[3].Reasons, q.want)
		}
	}
	garbledEarly, cutEarly, silent := early, early, unread(r)
	garbledEarly.Bridge = append(slices.Clone(early.Bridge), garbled.Bridge[len(garbled.Bridge)-1])
	cutEarly.Bridge = early.Bridge[:slices.IndexFunc(early.Bridge, isBye)]
	silent.B.WAV = slices.Clone(r.B.WAV)
	clear(silent.B.WAV[2*8000 : 3*8000])
	gap := r
	gap.B.In = slices.Delete(slices.Clone(r.B.In), 100, 120)
	busy := unread(r)
	busy.B.SIP = slices.Clone(r.B.SIP)
	busy.B.SIP[slices.IndexFunc(busy.B.SIP, func(l SIPLine) bool { return l.Status == 488 })].Status = 486
	neither := func(r Run) Run {
		r.A.SIP, r.Unread = nil, map[string]string{"capture/bridge.pcap": "missing or empty", "ua-a/out/sip.log": "missing or empty"}
		return r
	}
	noLog := func(r Run) Run {
		r.A.SIP, r.Unread = nil, map[string]string{"ua-a/out/sip.log": "missing or empty"}
		return r
	}
	// m01's SIP is a week older than the logs.
	nologs := noLog(held)
	nologs.B.SIP, nologs.Unread["ua-b/out/sip.log"] = nil, "missing or empty"
	nologs.Bridge = answeredAt(r, t0).Bridge
	nologs.Bridge = del(byeAfter(nologs, m13Length).Bridge, 1, "d1", t0.Add(m13Length+2*time.Second))
	refused2 := nologs
	re2 := func(ms int, src, dst netip.AddrPort, start string) capture.UDP {
		m := sipua.Msg{Start: start, Hdrs: [][2]string{{"call-id", c.ID}, {"to", "<sip:ua-b@10.77.0.22>;tag=b"}, {"cseq", "2 INVITE"}}}
		return capture.UDP{At: t0.Add(time.Duration(ms) * time.Millisecond), Src: src, Dst: dst, Payload: m.Bytes()}
	}
	refused2.Bridge = append(slices.Clone(nologs.Bridge), re2(10000, uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0"), re2(10005, kamSIP, uaASIP, "SIP/2.0 500 Server Internal Error"))
	ends := cut
	ends.A.SIP = r.A.SIP
	short, noJournal, noQuery := r, held, held
	short.B.SIP = r.B.SIP[:1]
	odd := short
	odd.A.SIP = slices.Clone(r.A.SIP)
	odd.A.SIP[slices.IndexFunc(odd.A.SIP, func(l SIPLine) bool { return l.Status == 491 })].Status = 500
	noJournal.Journals, noJournal.Unread = nil, map[string]string{"journals/relay-1.journal": "cut"}
	noQuery.Unread = map[string]string{"queries/queries.jsonl": "line 2"}
	noEpoch := without(early, "SIP/2.0 200 OK")
	noEpoch.Epochs = nil
	for _, u := range []struct {
		name string
		run  Run
		want string
	}{
		{"no capture", unread(held), "fail void void void void"},
		{"no capture, a 486 of ua-b's", busy, "fail void void void void"},
		{"no capture, a silent second at ua-b", silent, "holds void fail void void"},
		{"no 200 at ua-a", neither(unread(r)), "void void void void void"},
		{"no 200 at ua-a, a 486 of ua-b's", neither(busy), "fail void void void void"},
		{"no 200 at ua-a, a silent second at ua-b", neither(silent), "void void fail void void"},
		{"no 200 captured, a delete before the BYE, no RelayEpoch", noEpoch, "fail fail void void fail"},
		{"a garbled NG datagram and a delete before the BYE", garbledEarly, "fail fail holds holds holds"},
		{"no BYE captured and a delete before it", cutEarly, "fail fail void holds holds"},
		{"a capture that ends before the re-INVITEs", ends, "holds void void holds holds"},
		{"no BYE captured, nor a 200, no sip.log of ua-a", noLog(without(without(r, "BYE "), "SIP/2.0 200 OK")), "void void void void holds"},
		{"no sip.log", nologs, "void void holds holds holds"},
		{"no sip.log, a BYE captured after 28.9 s", byeAfter(nologs, 28900*time.Millisecond), "fail void holds holds holds"},
		{"no sip.log, a 500 to re-INVITE 2 captured", refused2, "fail fail holds holds holds"},
		{"no topology.json", noTopology(r), "holds void void void void"},
		{"no topology.json, a 486 of ua-b's", noTopology(busy), "fail void void void void"},
		{"no topology.json, a silent second at ua-b", noTopology(silent), "holds void void void void"},
		{"no topology.json, a gap at ua-b", noTopology(gap), "holds void fail void void"},
		{"ua-b's log cut after its first line", short, "void fail holds holds holds"},
		{"that and no BYE to ua-b", byeKept(short), "fail fail holds holds holds"},
		{"that and a 500 at ua-a", odd, "fail fail holds holds holds"},
		{"a broken journal", noJournal, "fail void holds holds holds"},
		{"a broken line of queries.jsonl", noQuery, "fail holds holds void holds"},
	} {
		t.Run(u.name, func(t *testing.T) {
			t.Parallel()
			if obs, _ := M13(u.run, query); resultsOf(obs) != u.want {
				t.Errorf("M13 %s, want %s: %q", resultsOf(obs), u.want, obs)
			}
		})
	}
	// Only a query after the last re-INVITE's end shows that the call stayed.
	soon := []Query{query[0]}
	soon[0].At = t0.Add(5 * time.Second)
	for _, tc := range []struct {
		queries []Query
		want    string
	}{{soon, "fail fail holds void holds"}, {append(soon, query...), "fail fail holds holds holds"}} {
		if obs, _ := M13(refused2, tc.queries); resultsOf(obs) != tc.want {
			t.Errorf("%d queries, the first at 5 s: M13 %s, want %s: %q", len(tc.queries), resultsOf(obs), tc.want, obs[3].Reasons)
		}
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		if obs, _ := M13(byeLost(r, ua), query); obs[0].Result != "void" || !strings.Contains(fmt.Sprint(obs[0].Reasons), ua+"'s sip.log has no BYE") {
			t.Errorf("%s's sip.log without its BYE: m13-sip %s %q, want it void for that", ua, obs[0].Result, obs[0].Reasons)
		}
	}
	failed := r
	failed.B.Exit = "1"
	if obs, _ := M13(failed, query); obs[0].Result != "void" {
		t.Errorf("ua-b exited with 1: m13-sip %s, want void", obs[0].Result)
	}
	r.A.SIP = slices.DeleteFunc(slices.Clone(r.A.SIP), func(l SIPLine) bool { return l.Status == 200 && l.CSeq == 1 })
	if obs, _ := M13(r, query); !strings.Contains(fmt.Sprint(obs[0].Reasons), "requirement/m13-sip: ua-a's sip.log has no final response to its first INVITE before an ACK") {
		t.Errorf("no 200 at ua-a: m13-sip %s %q, want it void for that", obs[0].Result, obs[0].Reasons)
	}
}

// byeLost returns r with ua's sip.log without its BYE, but with the 200.
func byeLost(r Run, ua string) Run {
	for _, u := range []*UA{&r.A, &r.B} {
		if u.Name == ua {
			u.SIP = slices.DeleteFunc(slices.Clone(u.SIP), func(l SIPLine) bool { return l.Status == 0 && l.Method == "BYE" })
		}
	}
	return r
}

// quietEdges returns r with no packet received in the call's first
// 900 ms or after t0 plus 29.1 s, each recording starting later to match.
func quietEdges(r Run, t0 time.Time) Run {
	for _, u := range []*UA{&r.A, &r.B} {
		n := len(u.In)
		u.In = slices.DeleteFunc(slices.Clone(u.In), func(p Packet) bool { return p.At.Before(t0.Add(900 * time.Millisecond)) })
		u.WAV = u.WAV[160*(n-len(u.In)):]
		u.In = slices.DeleteFunc(u.In, func(p Packet) bool { return p.At.After(t0.Add(29100 * time.Millisecond)) })
	}
	return r
}

// resultsOf returns obs's results in order.
func resultsOf(obs []g1.Observation) string {
	var s []string
	for _, o := range obs {
		s = append(s, string(o.Result))
	}
	return strings.Join(s, " ")
}

func kinds(obs []g1.Observation) string {
	var s []string
	for _, o := range obs {
		s = append(s, o.Kind+" "+string(o.Result))
	}
	return strings.Join(s, ", ")
}
