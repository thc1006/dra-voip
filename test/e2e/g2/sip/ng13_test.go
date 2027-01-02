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
	"maps"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// ng13Logs returns ua-a's and ua-b's sip.log of an NG13 call.
func ng13Logs(t *testing.T) (a, b []SIPLine) {
	t.Helper()
	a, err := ReadSIPLog(filepath.Join("testdata", "ng13", "ua-a", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	b, err = ReadSIPLog(filepath.Join("testdata", "ng13", "ua-b", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func TestNG13SIP(t *testing.T) {
	a, b := ng13Logs(t)
	t0, _, _ := established(a)
	for _, c := range []struct {
		name string
		edit func(a, b []SIPLine) ([]SIPLine, []SIPLine)
		want string
	}{
		{"the fixture", func(a, b []SIPLine) ([]SIPLine, []SIPLine) { return a, b }, ""},
		{"the reasons swapped", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[6].Start, a[9].Start = a[9].Start, a[6].Start
			return a, b
		}, `ua-a got "SIP/2.0 488 Outside Profile" to re-INVITE 2, want 488 Codec Change; ` +
			`ua-a got "SIP/2.0 488 Codec Change" to re-INVITE 3, want 488 Outside Profile`},
		{"a port change", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[6].Start = "SIP/2.0 488 Media Port Change"
			return a, b
		}, `ua-a got "SIP/2.0 488 Media Port Change" to re-INVITE 2, want 488 Codec Change`},
		{"no final response", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, 9, 10), b
		}, "ua-a got no final response to re-INVITE 3"},
		{"at ua-b", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return a, slices.Insert(b, 4, SIPLine{Start: "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", CSeq: 3, Method: "INVITE"})
		}, "re-INVITE 3 reached ua-b"},
		{"ua-b's log of an hour earlier", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			for i := range b {
				b[i].At = b[i].At.Add(-time.Hour)
			}
			return a, b
		}, "ua-b: the BYE at 03:00:30.056 came before 04:00:30.050"},
		{"ua-a's BYE a second early", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[11].At = a[11].At.Add(-time.Second)
			return a, b
		}, "ua-a: the BYE at 04:00:29.050 came before 04:00:30.050"},
		{"one re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, 8, 11), b
		}, "ua-a sent re-INVITEs [2], want 2"},
		{"only the other re-INVITE", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			return slices.Delete(a, 5, 8), b
		}, "ua-a sent re-INVITEs [3], want 2"},
		{"the same with the first one's reason", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[9].Start = a[6].Start
			return slices.Delete(a, 5, 8), b
		}, `ua-a got "SIP/2.0 488 Codec Change" to re-INVITE 3, want 488 Outside Profile; ua-a sent re-INVITEs [3], want 2`},
		{"one re-INVITE and a 200 to it", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[6].Start, a[6].Status = "SIP/2.0 200 OK", 200
			return slices.Delete(a, 8, 11), b
		}, `ua-a got "SIP/2.0 200 OK" to re-INVITE 2, want 488 Codec Change; ua-a sent re-INVITEs [2], want 2`},
	} {
		ca, cb := c.edit(slices.Clone(a), slices.Clone(b))
		fails, lacks := ng13SIP(ca, cb, t0, reinvites(ca, 1), 0)
		if got := strings.Join(append(fails, lacks...), "; "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestUnsent(t *testing.T) {
	h := fmt.Sprintf("%x", md5.Sum([]byte("m13")))
	ng := func(ms int, kv ...string) capture.UDP {
		return ngDatagram(ms, kamNG, relayNG, append([]string{"call-id", "m13", "from-tag", "fa"}, kv...)...)
	}
	call := []capture.UDP{
		ng(0, "command", "offer", "dra-request-id", h+"-1-0-o"),
		ng(50, "command", "answer", "to-tag", "tb", "dra-request-id", h+"-1-tb-a"),
		sipDatagram(10000, uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", "2 INVITE", ""),
		sipDatagram(10005, kamSIP, uaASIP, "SIP/2.0 488 Codec Change", "2 INVITE", ""),
		sipDatagram(20000, uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", "3 INVITE", ""),
		sipDatagram(20004, kamSIP, uaASIP, "SIP/2.0 488 Outside Profile", "3 INVITE", ""),
		ng(30010, "command", "delete", "dra-request-id", h+"-4-c-d"),
	}
	other := netip.MustParseAddrPort("10.77.0.12:25001")
	relays := []netip.AddrPort{relayNG, other}
	for _, c := range []struct {
		name        string
		more        []capture.UDP
		fails, void string
	}{
		{"no request", nil, "", ""},
		{"a query after a 100", []capture.UDP{sipDatagram(10001, kamSIP, uaASIP, "SIP/2.0 100 trying", "2 INVITE", ""), ng(10002, "command", "query")},
			"a query at 04:00:10.002, while Kamailio held re-INVITE 2", ""},
		{"at the re-INVITE", []capture.UDP{ng(10000, "command", "query")}, "a query at 04:00:10.000, while Kamailio held re-INVITE 2", ""},
		{"at the 488", []capture.UDP{ng(20004, "command", "query")}, "a query at 04:00:20.004, while Kamailio held re-INVITE 3", ""},
		{"another call's", []capture.UDP{ngDatagram(10002, kamNG, relayNG, "command", "query", "call-id", "other")}, "", ""},
		{"an offer later", []capture.UDP{ng(20050, "command", "offer", "to-tag", "tb", "dra-request-id", h+"-3-c-ro")},
			"an offer " + h + "-3-c-ro for a re-INVITE", ""},
		{"at the other relay", []capture.UDP{ngDatagram(10002, kamNG, other, "command", "query", "call-id", "m13")},
			"a query at 04:00:10.002, while Kamailio held re-INVITE 2", ""},
		{"a reply without its request", []capture.UDP{ngDatagram(10002, relayNG, kamNG, "result", "ok")},
			"", "the bridge capture has a reply of 10.77.0.11:25001 at 04:00:10.002 and not its request"},
		{"one between the re-INVITEs", []capture.UDP{ngDatagram(15000, relayNG, kamNG, "result", "ok")}, "", ""},
		{"no NG request", []capture.UDP{{At: testTime.Add(10003 * time.Millisecond), Src: kamNG, Dst: relayNG, Payload: []byte("c9 d7:command")}},
			"", "the bridge capture: the datagram from 10.77.0.10:37619 to 10.77.0.11:25001 at 04:00:10.003 is not an NG request"},
	} {
		udps := append(slices.Clone(call), c.more...)
		slices.SortStableFunc(udps, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
		fails, voids := unsent(udps, kamSIP, uaASIP, relays, "m13", []uint32{2, 3})
		if got, void := strings.Join(fails, "; "), strings.Join(voids, "; "); got != c.fails || void != c.void {
			t.Errorf("%s: got %q, void %q; want %q, void %q", c.name, got, void, c.fails, c.void)
		}
	}
	if _, voids := unsent(slices.Delete(slices.Clone(call), 5, 6), kamSIP, uaASIP, relays, "m13", []uint32{2, 3}); !slices.Equal(voids,
		[]string{"the bridge capture lacks re-INVITE 3 or its final response"}) {
		t.Errorf("no 488 to re-INVITE 3: void %q", voids)
	}
	offer := ng(20002, "command", "offer", "to-tag", "tb", "dra-request-id", h+"-3-c-ro")
	fails, voids := unsent(append(slices.Delete(slices.Clone(call), 5, 6), offer), kamSIP, uaASIP, relays, "m13", []uint32{2, 3})
	if !slices.Equal(fails, []string{"an offer " + h + "-3-c-ro for a re-INVITE"}) || len(voids) != 1 {
		t.Errorf("no 488 to re-INVITE 3 and an offer for it: got %q, void %q; want the offer to fail and one void", fails, voids)
	}
	if fails, _ := unsent(append(slices.Clone(call[:4]), offer), kamSIP, uaASIP, relays, "m13", []uint32{2}); len(fails) != 1 {
		t.Errorf("no re-INVITE 3, only an offer for it: got %q, want the offer to fail", fails)
	}
	fails, voids = unsent(slices.Delete(slices.Clone(call), 4, 5), kamSIP, uaASIP, relays, "m13", []uint32{2, 3})
	if fails != nil || len(voids) != 1 {
		t.Errorf("no re-INVITE 3, only its 488: got %q, void %q; want one void", fails, voids)
	}
}

func TestTimerFree(t *testing.T) {
	invite := func(hdrs ...[2]string) capture.UDP {
		return sipDatagram(0, uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.10 SIP/2.0", "1 INVITE", "", hdrs...)
	}
	for _, c := range []struct {
		name string
		udp  capture.UDP
		want string
	}{
		{"no timer", invite([2]string{"supported", "replaces, 100rel"}), ""},
		{"Supported", invite([2]string{"supported", "replaces, Timer"}), `"INVITE sip:ua-b@10.77.0.10 SIP/2.0" from 10.77.0.21:5060 has supported: replaces, Timer`},
		{"k", invite([2]string{"k", "timer"}), `"INVITE sip:ua-b@10.77.0.10 SIP/2.0" from 10.77.0.21:5060 has supported: timer`},
		{"Require", invite([2]string{"require", "timer"}), `"INVITE sip:ua-b@10.77.0.10 SIP/2.0" from 10.77.0.21:5060 has require: timer`},
		{"Session-Expires", sipDatagram(0, kamSIP, uaBSIP, "SIP/2.0 200 OK", "1 INVITE", "", [2]string{"session-expires", "1800;refresher=uac"}),
			`"SIP/2.0 200 OK" from 10.77.0.10:5060 has session-expires: 1800;refresher=uac`},
		{"x", invite([2]string{"x", "1800"}), `"INVITE sip:ua-b@10.77.0.10 SIP/2.0" from 10.77.0.21:5060 has session-expires: 1800`},
		{"Min-SE", invite([2]string{"min-se", "90"}), `"INVITE sip:ua-b@10.77.0.10 SIP/2.0" from 10.77.0.21:5060 has min-se: 90`},
		{"timer elsewhere", invite([2]string{"allow", "timer"}), ""},
	} {
		if got := strings.Join(timerFree([]capture.UDP{c.udp}, "m13"), "; "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := timerFree([]capture.UDP{invite([2]string{"min-se", "90"})}, "other"); got != nil {
		t.Errorf("another call's Min-SE: got %q", got)
	}
}

func TestNG13(t *testing.T) {
	t.Parallel()
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = ng13Logs(t)
	t0, _, _ := established(r.A.SIP)
	scripted(&r, t0, 31)
	bridged(&r, c.Legs)
	// m01 ran without gates, so its offer has no dra-* keys.
	r.Epochs = []v1alpha1.RelayEpoch{{}}
	// m01 has no re-INVITE for unsent to judge.
	want := "ng13-sip holds, ng13-ng void, ng13-media holds, ng13-block holds"
	if obs, _ := NG13(r); kinds(obs) != want {
		t.Errorf("NG13 of m01: got %s, want %s", kinds(obs), want)
	}
	garbled := r
	garbled.Bridge = append(slices.Clone(r.Bridge), capture.UDP{At: time.Date(2026, 12, 12, 12, 56, 0, 0, time.UTC),
		Src: netip.MustParseAddrPort("10.77.0.10:37619"), Dst: netip.MustParseAddrPort("10.77.0.12:25001"), Payload: []byte("c10 d7:command")})
	if obs, _ := NG13(garbled); !strings.Contains(fmt.Sprint(obs[1].Reasons), "to 10.77.0.12:25001 at 12:56:00.000 is not an NG request") {
		t.Errorf("a datagram to the other relay that is no NG request: ng13-ng %q, want it void for that", obs[1].Reasons)
	}
	i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("BYE ")) })
	bye := r.Bridge[i]
	bye.Payload = bytes.Replace(bye.Payload, []byte("\r\n\r\n"), []byte("\r\nMin-SE: 90\r\n\r\n"), 1)
	r.Bridge = slices.Insert(slices.Clone(r.Bridge), i+1, bye)
	if obs, _ := NG13(r); obs[0].Result != "fail" || len(obs[0].Reasons) != 1 || !strings.Contains(string(obs[0].Reasons[0]), "min-se: 90") {
		t.Errorf("a Min-SE: got %s, ng13-sip %q; want ng13-sip to fail for it", kinds(obs), obs[0].Reasons)
	}
	late := r
	late.B.In = slices.Clone(r.B.In)
	late.B.In[100].At = late.B.In[100].At.Add(20 * time.Millisecond)
	if obs, notes := NG13(late); obs[2].Result != "holds" || len(notes) != 1 || !strings.Contains(notes[0], "from the UA's log to its peer's") {
		t.Errorf("a packet late at ua-b: got %s, notes %q; want ng13-media holds and a note of the UA's transit", kinds(obs), notes)
	}
	// A re-INVITE that Kamailio sent ua-b and that ua-b's log lacks.
	i = slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		return u.Dst == netip.MustParseAddrPort("10.77.0.22:5060") && bytes.HasPrefix(u.Payload, []byte("INVITE "))
	})
	passed, invite := r, r.Bridge[i]
	invite.Payload = bytes.Replace(invite.Payload, []byte("CSeq: 1812 INVITE"), []byte("CSeq: 2 INVITE"), 1)
	passed.Bridge = append(slices.Clone(r.Bridge), invite)
	if obs, _ := NG13(passed); !strings.Contains(fmt.Sprint(obs[0].Reasons), "acceptance-limit/ng13-sip: the bridge capture has re-INVITE 2 to ua-b") {
		t.Errorf("re-INVITE 2 to ua-b on the bridge: ng13-sip %s %q, want it to fail for that", obs[0].Result, obs[0].Reasons)
	}
	quiet := quietEdges(r, t0)
	if obs, _ := NG13(quiet); obs[2].Result != "holds" {
		t.Errorf("quiet first and last seconds: got %s, ng13-media %q; want ng13-media holds", kinds(obs), obs[2].Reasons)
	}
	r.A.SIP = slices.DeleteFunc(slices.Clone(r.A.SIP), func(l SIPLine) bool { return l.Status == 200 && l.CSeq == 1 })
	if obs, _ := NG13(r); !strings.Contains(fmt.Sprint(obs[0].Reasons), "requirement/ng13-sip: ua-a's sip.log has no final response to its first INVITE before an ACK") {
		t.Errorf("no 200 at ua-a: ng13-sip %s %q, want it void for that", obs[0].Result, obs[0].Reasons)
	}
}

// TestRefused has Kamailio answer ua-a's INVITE with 500 after the relay
// took the offer.
func TestRefused(t *testing.T) {
	r, _ := ng13Run(t)
	r.Bridge = slices.Clone(r.Bridge)
	for i, u := range r.Bridge {
		p := bytes.Replace(u.Payload, []byte("SIP/2.0 200 OK"), []byte("SIP/2.0 500 Error"), 1)
		r.Bridge[i].Payload = bytes.Replace(p, []byte("CSeq: 1812 "), []byte("CSeq: 1 "), 1)
	}
	r.A.SIP = []SIPLine{r.A.SIP[0], {At: r.A.SIP[2].At, Start: "SIP/2.0 500 Error", Status: 500, CSeq: 1, Method: "INVITE"}}
	r.B.SIP, r.A.Exit, r.B.Exit = r.B.SIP[:1], "1", "1"
	r.A.In, r.A.Out, r.B.In, r.B.Out = nil, nil, nil, nil
	nolog := r
	nolog.A.SIP = nil
	reinvite := r
	reinvite.A.SIP = []SIPLine{{Sent: true, CSeq: 2, Method: "INVITE"}, {CSeq: 2, Status: 488, Method: "INVITE"}}
	busy := unread(nolog)
	busy.B.SIP = []SIPLine{r.B.SIP[0], {At: r.A.SIP[1].At, Sent: true, Start: "SIP/2.0 486 Busy Here", Status: 486, CSeq: 1, Method: "INVITE"}}
	// ua-b's log lost its 200, and a copy of the INVITE came after the ACK.
	again := lacking(busy, "ua-b/out/sip.log")
	again.B.SIP = slices.Insert(slices.Clone(busy.B.SIP), 1, SIPLine{At: busy.B.SIP[1].At.Add(-time.Millisecond), Method: "ACK", CSeq: 1})
	busyRe := busy
	busyRe.B.SIP = []SIPLine{{CSeq: 2, Method: "INVITE"}, {Sent: true, CSeq: 2, Status: 488, Method: "INVITE"}}
	for _, c := range []struct {
		name      string
		run       Run
		ng13, m13 string
	}{
		{"whole evidence", r, "fail holds void holds", "fail fail void void holds"},
		{"no capture", unread(r), "fail void void void", "fail void void void void"},
		{"no sip.log of ua-a", nolog, "fail holds void holds", "fail fail void void holds"},
		{"neither", unread(nolog), "void void void void", "void void void void void"},
		{"neither, a 486 of ua-b's", busy, "fail void void void", "fail void void void void"},
		{"neither, a 486 of ua-b's after an ACK", again, "void void void void", "void void void void void"},
		{"neither, only a re-INVITE's 488 of ua-b's", busyRe, "fail void void void", "void void void void void"},
		{"only a re-INVITE's 488 in ua-a's log", unread(reinvite), "void void void void", "void void void void void"},
	} {
		n, _ := NG13(c.run)
		m, _ := M13(c.run, nil)
		if resultsOf(n) != c.ng13 || resultsOf(m) != c.m13 {
			t.Errorf("%s: NG13 %s, M13 %s; want %s and %s", c.name, resultsOf(n), resultsOf(m), c.ng13, c.m13)
		}
	}
}

func TestNG13CutLog(t *testing.T) {
	t.Parallel()
	whole, _ := m01Run(t)
	whole.A.SIP, whole.B.SIP = ng13Logs(t)
	failed, empty, first, replies := whole, whole, whole, whole
	broken, short, odd := whole, whole, whole
	broken.Unread = map[string]string{"ua-a/out/sip.log": "line 6"}
	broken.A.SIP = slices.Delete(slices.Clone(whole.A.SIP), 5, 6)
	short.A.SIP = whole.A.SIP[:8]
	odd.A.SIP = slices.Clone(short.A.SIP)
	odd.B.SIP = append(slices.Clone(whole.B.SIP), SIPLine{Start: "INVITE", CSeq: 2, Method: "INVITE"})
	failed.B.Exit = "1"
	empty.B.SIP = nil
	first.B.SIP = whole.B.SIP[:1]
	replies.B.SIP = whole.B.SIP[1:]
	late := whole
	late.A.SIP = slices.Concat(whole.A.SIP[:3], whole.A.SIP[4:5], whole.A.SIP[3:4], whole.A.SIP[5:])
	for _, c := range []struct {
		name string
		run  Run
		want string
	}{
		{"whole logs", whole, "holds []"},
		{"ua-a's log without its BYE", byeLost(whole, "ua-a"), "void [observation-requirement/ng13-sip: ua-a's sip.log has no BYE]"},
		{"ua-b's log without its BYE", byeLost(whole, "ua-b"), "void [observation-requirement/ng13-sip: ua-b's sip.log has no BYE]"},
		{"ua-a's log with its 200 after the ACK", late, "void [observation-requirement/ng13-sip: ua-a's sip.log has no final response to its first INVITE before an ACK]"},
		{"ua-a's log without re-INVITE 2", broken, "void [observation-requirement/ng13-sip: ua-a/out/sip.log: line 6]"},
		{"ua-a's log up to re-INVITE 2's 488", short, "void [observation-requirement/ng13-sip: ua-a's sip.log has no BYE]"},
		{"that and re-INVITE 2 at ua-b", odd, "fail [acceptance-limit/ng13-sip: re-INVITE 2 reached ua-b observation-requirement/ng13-sip: ua-a's sip.log has no BYE]"},
		{"ua-b exited with 1", failed, `void [observation-requirement/ng13-sip: ua-b's sipua exited with "1", want 0]`},
		{"an empty log of ua-b", empty, "void [observation-requirement/ng13-sip: ua-b's sip.log has no INVITE observation-requirement/ng13-sip: ua-b's sip.log has no BYE]"},
		{"only the first line of ua-b's log", first, "void [observation-requirement/ng13-sip: ua-b's sip.log has no BYE observation-requirement/ng13-sip: ua-b's sip.log has no final response to its first INVITE before an ACK]"},
		{"ua-b's log without its first line", replies, "void [observation-requirement/ng13-sip: ua-b's sip.log has no INVITE]"},
	} {
		obs, _ := NG13(c.run)
		if got := fmt.Sprintf("%s %v", obs[0].Result, obs[0].Reasons); got != c.want {
			t.Errorf("%s: ng13-sip %s, want %s", c.name, got, c.want)
		}
	}
}

// ng13Run returns the run of an NG13 call that holds, and its call.
func ng13Run(t *testing.T) (Run, call) {
	t.Helper()
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = ng13Logs(t)
	t0, _, _ := established(r.A.SIP)
	scripted(&r, t0, 31)
	bridged(&r, c.Legs)
	r.Epochs = []v1alpha1.RelayEpoch{{}}
	// ua-a's re-INVITEs and their 488s, as its sip.log has them.
	for _, l := range []SIPLine{r.A.SIP[5], r.A.SIP[6], r.A.SIP[8], r.A.SIP[9]} {
		src, dst := uaASIP, kamSIP
		if !l.Sent {
			src, dst = kamSIP, uaASIP
		}
		m := sipua.Msg{Start: l.Start, Hdrs: [][2]string{{"call-id", c.ID}, {"to", "<sip:ua-b@10.77.0.22>;tag=b"}, {"cseq", fmt.Sprint(l.CSeq, " ", l.Method)}}}
		r.Bridge = append(r.Bridge, capture.UDP{At: l.At, Src: src, Dst: dst, Payload: m.Bytes()})
	}
	r.BridgeStats.Frames += 4
	r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
	return r, c
}

var toHeader = regexp.MustCompile(`(?m)^(To: [^\r]*)\r\n`)

// A re-INVITE's 200 is not the start of the call.
func TestSetUpReINVITE(t *testing.T) {
	r, c := ng13Run(t)
	r.A.SIP = slices.Clone(r.A.SIP)
	r.A.SIP[6].Status = 200 // to re-INVITE 2
	r.Unread = map[string]string{"ua-a/out/sip.log": "line 3 is broken"}
	want, _, _ := established(r.onBridge(c.ID))
	for name, log := range map[string][]SIPLine{
		"no 200 to the first INVITE": slices.Delete(slices.Clone(r.A.SIP), 3, 4),
		"no line of the first":       r.A.SIP[5:],
	} {
		run := r
		run.A.SIP = log
		if t0, _, _ := run.setUp(ng13Length); !t0.Equal(want) {
			t.Errorf("%s: t0 is %v, want the capture's %v", name, t0, want)
		}
	}
}

// byeKept returns r with ua-a's BYE at Kamailio only, and ua-b's log
// without it.
func byeKept(r Run) Run {
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool { return u.Src == kamSIP && bytes.HasPrefix(u.Payload, []byte("BYE ")) })
	r.B.SIP = slices.DeleteFunc(slices.Clone(r.B.SIP), func(l SIPLine) bool { return l.Method == "BYE" })
	return r
}

func TestNG13Unread(t *testing.T) {
	t.Parallel()
	r, c := ng13Run(t)
	held := r.A.SIP[5].At // when ua-a sent re-INVITE 2
	query := func(r *Run) {
		q := ngDatagram(1, kamNG, relayNG, "command", "query", "call-id", c.ID)
		q.At = held.Add(time.Millisecond)
		r.Bridge = append(slices.Clone(r.Bridge), q)
	}
	nolog := r
	nolog.A.SIP, nolog.Unread = nil, map[string]string{"ua-a/out/sip.log": "missing or empty"}
	// The capture's call is m01's, which had its 200 a week before.
	ok := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		return u.Dst == uaASIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200 OK"))
	})
	nolog = byeAfter(answeredAt(nolog, r.A.SIP[2].At), ng13Length)
	// ua-a's clock is 20 ms behind the capture's.
	behind := nolog
	behind.A.Exit, behind.Clock = "1", 20*time.Millisecond
	behind.A.SIP = []SIPLine{{At: r.A.SIP[2].At.Add(ng13Length - 20*time.Millisecond), Sent: true, CSeq: 4, Method: "BYE"}}
	early := r
	early.A.SIP, early.Bridge = r.A.SIP[:4], nolog.Bridge
	// answer2 has the capture show start as the answer to re-INVITE 2.
	answer2 := func(start string) func(r *Run) {
		return func(r *Run) {
			r.Bridge = slices.Clone(r.Bridge)
			for i, u := range r.Bridge {
				if m, err := sipua.Parse(u.Payload); err == nil && u.Dst == uaASIP && strings.HasPrefix(m.Start, "SIP/2.0 488") && m.Get("cseq") == "2 INVITE" {
					m.Start = start
					r.Bridge[i].Payload = m.Bytes()
				}
			}
		}
	}
	// copied has the 200 in ua-a's sip.log only as a copy after the ACK.
	copied := func(r *Run) {
		a, _ := ng13Logs(t)
		ok := a[3]
		ok.At = ok.At.Add(3 * time.Second)
		a[4].Missing, ok.Missing = 1, 1
		r.A.SIP = slices.Concat(a[:3], a[4:5], []SIPLine{ok}, a[5:])
	}
	// copies has the 200 and its ACK only as they came again 3 s later.
	copies := func(r *Run) {
		a, _ := ng13Logs(t)
		a[3].At, a[4].At = a[3].At.Add(3*time.Second), a[4].At.Add(3*time.Second)
		a[3].Missing, a[4].Missing = 2, 2
		r.A.SIP = a
	}
	lose := func(r *Run) { r.BridgeStats.FragmentsDropped = 1 }
	// onlyCopies has a lossy capture show the 200 to ua-a and its ACK when
	// ua-a's sip.log does.
	onlyCopies := func(r *Run) {
		lose(r)
		r.Bridge = slices.Clone(r.Bridge)
		i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
			return u.Dst == uaASIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200 OK"))
		})
		j := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.Src == uaASIP && bytes.HasPrefix(u.Payload, []byte("ACK ")) })
		r.Bridge[i].At, r.Bridge[j].At = r.A.SIP[3].At, r.A.SIP[4].At
	}
	// resent has ua-a exit with 1 and get only a copy of the 200, 0.6 s
	// late, and both BYEs come 0.3 s too early.
	resent := func(r *Run) {
		a, b := ng13Logs(t)
		a[3].At, a[4].At = a[3].At.Add(600*time.Millisecond), a[4].At.Add(600*time.Millisecond)
		r.A.Exit, r.A.SIP, r.B.SIP, r.Unread = "1", a, b, nil
		*r = byeAfter(answeredAt(*r, a[3].At), ng13Length-300*time.Millisecond)
		for _, ls := range [][]SIPLine{a, b} {
			i := slices.IndexFunc(ls, func(l SIPLine) bool { return l.Method == "BYE" })
			ls[i].At = a[3].At.Add(ng13Length - 300*time.Millisecond)
		}
	}
	// only481 replaces the BYE and its answers between ua-a and Kamailio by a
	// 481 to ua-a.
	only481 := func(r *Run) {
		i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == kamSIP && bytes.HasPrefix(u.Payload, []byte("BYE ")) })
		m := sipua.Msg{Start: "SIP/2.0 481 Call/Transaction Does Not Exist", Hdrs: [][2]string{{"call-id", c.ID}, {"cseq", "4 BYE"}}}
		gone := capture.UDP{At: r.Bridge[i].At, Src: kamSIP, Dst: uaASIP, Payload: m.Bytes()}
		r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool {
			m, err := sipua.Parse(u.Payload)
			return err == nil && strings.HasSuffix(m.Get("cseq"), " BYE")
		})
		r.Bridge = append(r.Bridge, gone)
	}
	nologs := nolog
	nologs.B.SIP, nologs.Unread = nil, map[string]string{"ua-a/out/sip.log": "missing", "ua-b/out/sip.log": "missing"}
	skewed := unread(nolog)
	skewed.Clock = 20 * time.Millisecond
	timer := func(r *Run) {
		m := sipua.Msg{Start: "SIP/2.0 200 OK", Hdrs: [][2]string{{"call-id", c.ID}, {"min-se", "90"}}}
		r.Bridge = append(slices.Clone(r.Bridge), capture.UDP{Src: kamSIP, Dst: uaASIP, Payload: m.Bytes()})
	}
	garbled := r
	garbled.Bridge = append(slices.Clone(r.Bridge), capture.UDP{At: r.A.SIP[5].At, Src: kamNG, Dst: relayNG, Payload: []byte("c9 d7:command")})
	// Without the relay's reply, no relay is known to have taken the offer.
	refused := r
	refused.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool { return u.Src == relayNG })
	// m01's INVITE to Kamailio, with the To tag of a re-INVITE.
	started := r
	started.Bridge = slices.Clone(r.Bridge)
	for i, u := range r.Bridge {
		if u.Dst == kamSIP && bytes.HasPrefix(u.Payload, []byte("INVITE ")) {
			started.Bridge[i].Payload = toHeader.ReplaceAll(u.Payload, []byte("$1;tag=x\r\n"))
		}
	}
	lost, ends := byeKept(r), byeKept(r)
	lost.BridgeStats.FragmentsDropped = 1
	bye := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("BYE ")) })
	ends.Bridge = slices.DeleteFunc(slices.Clone(ends.Bridge), func(u capture.UDP) bool { return u.At.After(r.Bridge[bye].At) })
	lossy := refused
	lossy.BridgeStats.FragmentsDropped = 1
	// ua-a's 200 is in neither its sip.log nor the capture.
	neither := unread(nolog)
	neither.Unread["ua-a/out/sip.log"] = "missing or empty"
	quietB := func(r *Run) {
		r.B.WAV = slices.Clone(r.B.WAV)
		clear(r.B.WAV[2*8000 : 3*8000])
	}
	// setSum changes the payload of the last packet ua-b got before at.
	setSum := func(r *Run, at time.Time) {
		i := slices.IndexFunc(r.B.In, func(p Packet) bool { return !p.At.Before(at) })
		r.B.In[i-1].Sum = "x"
	}
	noACK := func(r *Run) {
		r.B.SIP = slices.DeleteFunc(slices.Clone(r.B.SIP), func(l SIPLine) bool { return l.Method == "ACK" })
	}
	// noOut drops ua-b's rtp-out.tsv, so only its sip.log gives the time.
	noOut := func(r *Run) {
		r.B.Out, r.Unread = nil, maps.Clone(r.Unread)
		r.Unread["ua-b/out/rtp-out.tsv"] = "missing"
	}
	editB := func(r *Run, method string, edit func(l *SIPLine)) {
		r.B.SIP = slices.Clone(r.B.SIP)
		edit(&r.B.SIP[slices.IndexFunc(r.B.SIP, func(l SIPLine) bool { return !l.Sent && l.Method == method })])
	}
	// until ends the capture 15 s after t0, or, with a dst, only what goes
	// there, and drops ua-b's rtp-in.tsv.
	until := func(dst netip.AddrPort) func(r *Run) {
		return func(r *Run) {
			end := r.A.SIP[2].At.Add(15 * time.Second)
			r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(u capture.UDP) bool {
				return u.At.After(end) && (!dst.IsValid() || u.Dst == dst)
			})
			r.B.In, r.Unread = nil, map[string]string{"ua-b/out/rtp-in.tsv": "missing"}
		}
	}
	for _, tc := range []struct {
		name string
		run  Run
		edit func(r *Run)
		want string
	}{
		{"no 200 at ua-a", neither, nil, "void void void void"},
		{"no 200 at ua-a, re-INVITE 3 at ua-b", neither, func(r *Run) {
			r.B.SIP = append(slices.Clone(r.B.SIP), SIPLine{Start: "INVITE", CSeq: 3, Method: "INVITE"})
		}, "fail void void void"},
		{"no 200 at ua-a, a silent second at ua-b", neither, quietB, "void void fail void"},
		{"the same, but ua-b got the ACK only after 2.5 s", neither, func(r *Run) {
			quietB(r)
			editB(r, "ACK", func(l *SIPLine) { l.At = l.At.Add(2500 * time.Millisecond) })
		}, "void void fail void"},
		{"that and no rtp-out.tsv of ua-b", neither, func(r *Run) {
			quietB(r)
			noOut(r)
			editB(r, "ACK", func(l *SIPLine) { l.At = l.At.Add(2500 * time.Millisecond) })
		}, "void void void void"},
		{"no 200 at ua-a, no ACK and a silent second at ua-b", neither, func(r *Run) {
			quietB(r)
			noACK(r)
		}, "void void fail void"},
		{"no 200 at ua-a or ua-b, a silent second at ua-b", neither, func(r *Run) {
			quietB(r)
			r.B.SIP = nil
		}, "void void fail void"},
		{"that and no rtp-out.tsv of ua-b", neither, func(r *Run) {
			quietB(r)
			noOut(r)
			r.B.SIP = nil
		}, "void void void void"},
		{"no 200 at ua-a, no rtp-out.tsv and a silent second at ua-b, its ACK after 27.9 s", neither, func(r *Run) {
			quietB(r)
			noOut(r)
			editB(r, "ACK", func(l *SIPLine) { l.At = l.At.Add(27900 * time.Millisecond) })
		}, "void void void void"},
		{"no 200 at ua-a, a BYE at ua-b after 20 s", neither, func(r *Run) {
			editB(r, "BYE", func(l *SIPLine) { l.At = l.At.Add(-10 * time.Second) })
		}, "fail void void void"},
		{"the same, but ua-b got no ACK", neither, func(r *Run) {
			editB(r, "BYE", func(l *SIPLine) { l.At = l.At.Add(-10 * time.Second) })
			noACK(r)
		}, "fail void void void"},
		{"no 200 at ua-a, whose clock is 20 ms behind", neither, func(r *Run) {
			r.Clock = 20 * time.Millisecond
			r.A.SIP = []SIPLine{{At: r.B.SIP[2].At.Add(ng13Length - r.Clock), Sent: true, CSeq: 4, Method: "BYE"}}
		}, "void void void void"},
		{"no 200 at ua-a, a changed payload at ua-b", neither, func(r *Run) {
			r.B.In = slices.Clone(r.B.In)
			r.B.In[100].Sum = "x"
		}, "void void fail void"},
		{"the same, but ua-b has no rtp-out.tsv and got the ACK 1.01 s before it, by clocks 20 ms apart", neither, func(r *Run) {
			noOut(r)
			r.Clock = 20 * time.Millisecond
			r.B.In = slices.Clone(r.B.In)
			r.B.In[100].Sum = "x"
			editB(r, "ACK", func(l *SIPLine) { l.At = r.B.In[100].At.Add(-1010 * time.Millisecond) })
		}, "void void void void"},
		{"no 200 at ua-a, a changed payload at ua-b just before the last second", neither, func(r *Run) {
			r.B.In = slices.Clone(r.B.In)
			setSum(r, r.B.SIP[2].At.Add(ng13Length-time.Second-30*time.Millisecond))
		}, "void void fail void"},
		{"the same, by clocks 60 ms apart", neither, func(r *Run) {
			r.Clock = 60 * time.Millisecond
			r.B.In = slices.Clone(r.B.In)
			setSum(r, r.B.SIP[2].At.Add(ng13Length-time.Second-30*time.Millisecond))
		}, "void void void void"},
		{"no 200 at ua-a, only a later copy of ua-b's 200 in its broken sip.log", neither, func(r *Run) {
			r.Unread = maps.Clone(r.Unread)
			r.Unread["ua-b/out/sip.log"] = "line 3: broken"
			r.B.SIP = slices.Clone(r.B.SIP)
			r.B.SIP[2].At = r.B.SIP[2].At.Add(500 * time.Millisecond)
		}, "void void void void"},
		{"no 200 at ua-a and none sent by ua-b, re-INVITE 3 at ua-b", neither, func(r *Run) {
			r.B.SIP = []SIPLine{r.B.SIP[0], {Start: "INVITE", CSeq: 3, Method: "INVITE"}}
		}, "fail void void void"},
		{"no capture", unread(r), nil, "void void void void"},
		{"no capture, re-INVITE 3 at ua-b", unread(r), func(r *Run) {
			r.B.SIP = append(slices.Clone(r.B.SIP), SIPLine{Start: "INVITE", CSeq: 3, Method: "INVITE"})
		}, "fail void void void"},
		{"no capture, a silent second at ua-b", unread(r), func(r *Run) {
			r.B.WAV = slices.Clone(r.B.WAV)
			clear(r.B.WAV[2*8000 : 3*8000])
		}, "void void fail void"},
		{"no BYE to ua-b", byeKept(r), nil, "fail holds holds holds"},
		{"no BYE to ua-b, a fragment lost", lost, nil, "void void void holds"},
		{"no BYE to ua-b, a capture that ends with ua-a's", ends, nil, "void void void holds"},
		{"a capture that ends after 15 s, no rtp-in.tsv of ua-b", r, until(netip.AddrPort{}), "holds void void holds"},
		{"that, but only the relay's packets to ua-b end", r, until(c.Legs.Callee.RTP), "holds holds fail holds"},
		{"no BYE captured", without(r, "BYE "), nil, "void void holds holds"},
		{"no BYE captured, a query", without(r, "BYE "), query, "void fail holds holds"},
		{"no sip.log, a BYE captured after 28.9 s", byeAfter(nologs, 28900*time.Millisecond), nil, "fail holds holds holds"},
		{"no sip.log, a BYE captured after 29.1 s", byeAfter(nologs, 29100*time.Millisecond), nil, "void holds holds holds"},
		{"no sip.log, a BYE captured after 28 s, a fragment lost", byeAfter(nologs, 28*time.Second), lose, "fail void void holds"},
		{"no sip.log, a BYE captured after 28 s, no bridge.stderr", byeAfter(nologs, 28*time.Second), func(r *Run) {
			r.Unread = maps.Clone(r.Unread)
			r.Unread["capture/bridge.stderr"] = "missing"
		}, "fail void void holds"},
		{"no sip.log, a BYE captured after 28 s, no 200", without(byeAfter(nologs, 28*time.Second), "SIP/2.0 200 OK"), nil, "fail holds void holds"},
		{"no sip.log, a whole call captured, a fragment lost", nologs, lose, "void void void holds"},
		{"no sip.log, a BYE after 30 s and a late copy of the 200 captured, a fragment lost", nologs, func(r *Run) {
			lose(r)
			r.Bridge = slices.Clone(r.Bridge)
			r.Bridge[ok].At = r.Bridge[ok].At.Add(1500 * time.Millisecond)
		}, "void void void holds"},
		{"no sip.log, no BYE captured", nologs, func(r *Run) { only481(r); r.Bridge = r.Bridge[:len(r.Bridge)-1] }, "void void holds holds"},
		{"no sip.log, only a 481 to the BYE captured", nologs, only481, "fail void holds holds"},
		{"the same, a fragment lost", nologs, func(r *Run) { only481(r); lose(r) }, "void void void holds"},
		{"a capture that starts at re-INVITE 2", started, nil, "void void void void"},
		{"no INVITE captured", without(r, "INVITE"), nil, "void void void void"},
		{"no topology.json", noTopology(r), nil, "void void void void"},
		{"no topology.json, re-INVITE 3 at ua-b", noTopology(r), func(r *Run) {
			r.B.SIP = append(slices.Clone(r.B.SIP), SIPLine{Start: "INVITE", CSeq: 3, Method: "INVITE"})
		}, "fail void void void"},
		{"no 200 captured", without(r, "SIP/2.0 200 OK"), nil, "holds holds void holds"},
		{"no 200 captured, a query", without(r, "SIP/2.0 200 OK"), query, "holds fail void holds"},
		{"no 200 captured, a Min-SE", without(r, "SIP/2.0 200 OK"), timer, "fail holds void holds"},
		{"no 200 captured, no RelayEpoch", without(r, "SIP/2.0 200 OK"), func(r *Run) { r.Epochs = nil }, "holds holds void fail"},
		{"a garbled NG datagram", garbled, nil, "holds void holds holds"},
		{"a garbled NG datagram and a query", garbled, query, "holds fail holds holds"},
		{"no relay took the offer", refused, nil, "holds holds void fail"},
		{"the same, a fragment lost", lossy, nil, "void void void void"},
		{"the same, a query", lossy, query, "void fail void void"},
		{"the same, a Min-SE", lossy, timer, "fail void void void"},
		{"ua-a's sip.log cut after the 200", early, nil, "void holds holds holds"},
		{"no sip.log of ua-a", nolog, nil, "void holds holds holds"},
		{"only ua-a's BYE in its sip.log", behind, nil, "void holds holds holds"},
		{"no sip.log of ua-a, a query", nolog, query, "void fail holds holds"},
		{"no sip.log of ua-a, a 500 to re-INVITE 2 captured", nolog, answer2("SIP/2.0 500 Server Internal Error"), "fail holds holds holds"},
		{"no sip.log of ua-a, the reason for re-INVITE 3 to 2 captured", nolog, answer2("SIP/2.0 488 Outside Profile"), "fail holds holds holds"},
		{"no sip.log of ua-a and no 200 captured, the same", without(nolog, "SIP/2.0 200 OK"), answer2("SIP/2.0 488 Outside Profile"), "fail holds void holds"},
		{"ua-a's sip.log cut after the 200, the same", early, answer2("SIP/2.0 488 Outside Profile"), "fail holds holds holds"},
		{"a whole sip.log of ua-a, the same", r, answer2("SIP/2.0 488 Outside Profile"), "holds holds holds holds"},
		{"a whole sip.log of ua-a without a 488 that the capture has", r, func(r *Run) {
			r.A.SIP = slices.DeleteFunc(slices.Clone(r.A.SIP), func(l SIPLine) bool { return l.Status == 488 && l.CSeq == 2 })
		}, "fail holds holds holds"},
		{"only a copy of the 200, 3 s later, in ua-a's broken sip.log", nolog, copied, "void holds holds holds"},
		{"only a copy of the 200 and its ACK, 3 s later", nolog, copies, "void holds holds holds"},
		{"the same, no capture", unread(nolog), func(r *Run) {
			copies(r)
			r.Unread["ua-a/out/sip.log"] = "line 4: broken"
		}, "void void void void"},
		{"the same, the capture lossy and with only the copies too", nolog, func(r *Run) {
			copies(r)
			onlyCopies(r)
		}, "void void void holds"},
		{"only the capture has a copy, 500 ms later, and ua-b's clock is 20 ms ahead", nolog, func(r *Run) {
			a, b := ng13Logs(t)
			for i := range b {
				b[i].At = b[i].At.Add(20 * time.Millisecond)
			}
			i := slices.IndexFunc(b, func(l SIPLine) bool { return l.Status == 200 })
			b[i].At, b[i+1].At = a[3].At.Add(19*time.Millisecond), a[3].At.Add(521*time.Millisecond)
			a[3].At, a[4].At = a[3].At.Add(500*time.Millisecond), a[4].At.Add(500*time.Millisecond)
			r.A.SIP, r.B.SIP, r.Clock = a, b, 20*time.Millisecond
			onlyCopies(r)
			r.A.SIP = slices.Delete(a, 3, 4)
		}, "void void void holds"},
		{"ua-b's timer's copy of the 200, 502 ms later, and its ACK, no capture", unread(nolog), func(r *Run) {
			a, b := ng13Logs(t)
			late := b[slices.IndexFunc(b, func(l SIPLine) bool { return l.Status == 200 })].At.Add(502 * time.Millisecond)
			a[3].At, a[4].At = late, late.Add(time.Millisecond)
			r.A.SIP, r.Clock, a[3].Missing = a, 20*time.Millisecond, 2
			r.Unread["ua-a/out/sip.log"] = "line 4: 2 lines lost"
		}, "void void void void"},
		{"ua-a exited with 1, ua-b's first 200 lost, BYEs 0.3 s too early", nolog, resent, "fail holds holds holds"},
		{"the same, two lines of ua-a's sip.log lost above the 200 it got", nolog, func(r *Run) {
			resent(r)
			r.A.SIP[3].Missing = 2
			r.Unread = map[string]string{"ua-a/out/sip.log": "line 3: 2 lines lost"}
		}, "fail holds holds holds"},
		{"two lines of ua-a's sip.log lost above the first 200, a BYE 20 ms too early, no capture", unread(r), func(r *Run) {
			r.A.SIP, _ = ng13Logs(t)
			r.A.SIP[3].Missing = 2
			i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Method == "BYE" })
			r.A.SIP[i].At = r.A.SIP[3].At.Add(ng13Length - 20*time.Millisecond)
			r.Unread["ua-a/out/sip.log"] = "line 3: 2 lines lost"
		}, "fail void void void"},
		{"ua-a exited with 1, a BYE after 29 s, clocks 2 s apart, no capture", unread(r), func(r *Run) {
			r.A.SIP, _ = ng13Logs(t)
			i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Method == "BYE" })
			r.A.SIP[i].At = r.A.SIP[3].At.Add(ng13Length - time.Second)
			r.A.Exit, r.Clock = "1", 2*time.Second
		}, "fail void void void"},
		{"two lines of ua-a's sip.log lost after the 200, a BYE after 29 s, clocks a day apart, no capture", unread(r), func(r *Run) {
			r.A.SIP, _ = ng13Logs(t)
			i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Method == "BYE" })
			r.A.SIP[i].At = r.A.SIP[3].At.Add(ng13Length - time.Second)
			r.A.SIP[i].Missing, r.Clock = 2, 24*time.Hour
			r.Unread["ua-a/out/sip.log"] = "line 9: 2 lines lost"
		}, "fail void void void"},
		{"ua-b's first 200 lost, one line of ua-a's sip.log broken above the 200 it got, BYEs 0.3 s too early, no capture", nolog, func(r *Run) {
			resent(r)
			*r = unread(*r)
			r.A.SIP[3].Missing = 1
			r.Unread["ua-a/out/sip.log"] = "line 3: broken"
		}, "fail void void void"},
		{"a broken sip.log of ua-a with the 200, a BYE 10 ms too early for clocks 50 ms apart", nolog, func(r *Run) {
			r.Clock = 50 * time.Millisecond
			r.A.SIP, _ = ng13Logs(t)
			r.A.SIP[3].Missing = 2
			i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Method == "BYE" })
			r.A.SIP[i].At = r.A.SIP[3].At.Add(ng13Length - 60*time.Millisecond)
		}, "fail holds holds holds"},
		{"a copy of the 200 after the ACK, a 500 to re-INVITE 2, no capture", unread(nolog), func(r *Run) {
			copied(r)
			i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Status == 488 })
			r.A.SIP[i].Start, r.A.SIP[i].Status = "SIP/2.0 500 Server Internal Error", 500
		}, "fail void void void"},
		{"only a copy of the 200 in ua-a's readable sip.log, a BYE after 5 s, no capture", unread(r), func(r *Run) {
			copied(r)
			i := slices.IndexFunc(r.A.SIP, func(l SIPLine) bool { return l.Method == "BYE" })
			r.A.SIP[i].At = r.A.SIP[0].At.Add(5 * time.Second)
		}, "fail void void void"},
		{"no sip.log of ua-a, no capture", unread(nolog), nil, "void void void void"},
		{"the same, clocks 20 ms apart", skewed, nil, "void void void void"},
		{"no sip.log of ua-a, no RelayEpoch", nolog, func(r *Run) { r.Epochs = nil }, "void holds holds fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.edit != nil {
				tc.edit(&tc.run)
			}
			obs, _ := NG13(tc.run)
			if got := resultsOf(obs); got != tc.want {
				t.Errorf("NG13 %s, want %s: %q", got, tc.want, obs)
			}
		})
	}
	const no200 = "neither ua-a's sip.log nor the bridge capture has the first 200 to its INVITE"
	quietB(&neither)
	obs, _ := NG13(neither)
	if !strings.Contains(fmt.Sprint(obs[2].Reasons), no200) {
		t.Errorf("no 200 at ua-a, a silent second at ua-b: ng13-media %q, want the missing 200 beside the failure", obs[2].Reasons)
	}
	noACK(&neither)
	if obs, _ := NG13(neither); obs[2].Result != "fail" || !strings.Contains(fmt.Sprint(obs[2].Reasons), no200) {
		t.Errorf("no 200 at ua-a and no ACK at ua-b: ng13-media %s %q, want fail and the missing 200 beside it", obs[2].Result, obs[2].Reasons)
	}
	neither.B.SIP = nil
	if obs, _ := NG13(neither); obs[2].Result != "fail" || !strings.Contains(fmt.Sprint(obs[2].Reasons), no200) {
		t.Errorf("no 200 at ua-a or ua-b: ng13-media %s %q, want fail and the missing 200 beside it", obs[2].Result, obs[2].Reasons)
	}
	obs, _ = NG13(unread(r))
	for _, o := range obs {
		if !strings.Contains(fmt.Sprint(o.Reasons), "capture/bridge.pcap: missing or empty") {
			t.Errorf("no capture: %s %q, want the missing file named", o.Kind, o.Reasons)
		}
	}
}

func TestTalk(t *testing.T) {
	at := func(ms ...int) (ps []Packet) {
		for _, m := range ms {
			ps = append(ps, Packet{At: testTime.Add(time.Duration(m) * time.Millisecond)})
		}
		return ps
	}
	long, short := at(0, 5000, 30000), at(500, 5000, 29500)
	want := window{testTime.Add(1500 * time.Millisecond), testTime.Add(28500 * time.Millisecond)}
	if got, swapped := talk(long, short), talk(short, long); got != want || swapped != want {
		t.Errorf("one UA sent from 0 to 30 s, the other from 0.5 to 29.5 s: got %v and %v, want %v", got, swapped, want)
	}
	for _, other := range [][]Packet{nil, at(0, 1900)} {
		if got, swapped := talk(long, other), talk(other, long); got != (window{}) || swapped != (window{}) {
			t.Errorf("one UA sent for 30 s, the other %d packets: got %v and %v, want none", len(other), got, swapped)
		}
	}
}

func TestNG13Lost(t *testing.T) {
	t.Parallel()
	r, c := ng13Run(t)
	if obs, _ := NG13(r); kinds(obs) != "ng13-sip holds, ng13-ng holds, ng13-media holds, ng13-block holds" {
		t.Fatalf("NG13 with its re-INVITEs: got %s, want every observation to hold", kinds(obs))
	}
	// A Session-Expires on re-INVITE 2 and a query while Kamailio held it.
	timed := slices.Clone(r.Bridge)
	i := slices.IndexFunc(timed, func(u capture.UDP) bool { return u.At.Equal(r.A.SIP[5].At) })
	m, _ := sipua.Parse(timed[i].Payload)
	m.Hdrs = append(m.Hdrs, [2]string{"session-expires", "1800"})
	timed[i].Payload = m.Bytes()
	query := ngDatagram(1, kamNG, relayNG, "command", "query", "call-id", c.ID)
	query.At = timed[i].At.Add(time.Millisecond)
	timed = append(timed, query)
	for _, tc := range []struct {
		name string
		edit func(st *capture.Stats)
		want string
	}{
		{"fragments not put together", func(st *capture.Stats) { st.FragmentsDropped = 1 }, "the bridge capture has 1 fragments not put together"},
		{"a capture cut off", func(st *capture.Stats) { st.IncompleteTail = true }, "the bridge capture ends inside a record"},
	} {
		lossy := r
		tc.edit(&lossy.BridgeStats)
		obs, _ := NG13(lossy)
		if kinds(obs[:2]) != "ng13-sip void, ng13-ng void" || len(obs[0].Reasons) != 1 || len(obs[1].Reasons) != 1 ||
			!strings.HasSuffix(string(obs[0].Reasons[0]), tc.want) || !strings.HasSuffix(string(obs[1].Reasons[0]), tc.want) {
			t.Errorf("%s: got %s, ng13-sip %q, ng13-ng %q; want both void for %q", tc.name, kinds(obs), obs[0].Reasons, obs[1].Reasons, tc.want)
		}
		failed := lossy
		failed.Bridge = timed
		if obs, _ := NG13(failed); kinds(obs[:2]) != "ng13-sip fail, ng13-ng fail" ||
			!strings.HasSuffix(string(obs[0].Reasons[0]), "has session-expires: 1800") || !strings.Contains(string(obs[1].Reasons[0]), "a query at") {
			t.Errorf("%s with a session timer and a query: got %s, ng13-sip %q, ng13-ng %q; want both fail", tc.name, kinds(obs), obs[0].Reasons, obs[1].Reasons)
		}
		lossy.Epochs = nil
		v := g1.VariantRun{}
		v.Observations, _ = NG13(lossy)
		if v.Judge(); v.Verdict.Value != "FAIL" {
			t.Errorf("%s and no RelayEpoch: got %s, want FAIL", tc.name, v.Verdict.Value)
		}
	}
}
