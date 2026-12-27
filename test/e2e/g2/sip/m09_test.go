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
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// m09Logs returns ua-a's and ua-b's sip.log of an M09-MVP call: the
// first INVITE of NG13's, then a re-INVITE every step and the BYE.
func m09Logs(t *testing.T, step time.Duration) (a, b []SIPLine) {
	t.Helper()
	a, b = ng13Logs(t)
	a, b = a[:5:5], b[:4:4]
	t0, _, _ := established(a)
	for i, answer := range []string{"200 OK", "200 OK", "488 Codec Change", "488 Outside Profile"} {
		at, c := t0.Add(time.Duration(i+1)*step), uint32(i+2)
		status := 488
		invite := SIPLine{At: at, Sent: true, Start: "INVITE sip:ua-b@10.77.0.22:5060 SIP/2.0", CSeq: c, Method: "INVITE"}
		if i < 2 {
			status = 200
			got, ok := invite, SIPLine{At: at.Add(2 * time.Millisecond), Sent: true, Start: "SIP/2.0 200 OK", Status: 200, CSeq: c, Method: "INVITE"}
			got.At, got.Sent = at.Add(time.Millisecond), false
			b = append(b, got, ok)
		}
		a = append(a, invite, SIPLine{At: at.Add(5 * time.Millisecond), Start: "SIP/2.0 " + answer, Status: status, CSeq: c, Method: "INVITE"})
	}
	bye := SIPLine{At: t0.Add(5 * step), Sent: true, Start: "BYE sip:ua-b@10.77.0.22:5060 SIP/2.0", CSeq: 6, Method: "BYE"}
	got := bye
	got.At, got.Sent = bye.At.Add(time.Millisecond), false
	return append(a, bye), append(b, got)
}

func TestRedirected(t *testing.T) {
	a, b := m09Logs(t, 10*time.Second)
	for _, c := range []struct {
		name string
		edit func(a, b []SIPLine) ([]SIPLine, []SIPLine)
		want [3]string // the fails, and what a and b lack
	}{
		{"both answered", func(a, b []SIPLine) ([]SIPLine, []SIPLine) { return a, b }, [3]string{}},
		{"the resume refused", func(a, b []SIPLine) ([]SIPLine, []SIPLine) {
			a[8].Start, a[8].Status = "SIP/2.0 488 Media Port Change", 488
			return a, b
		}, [3]string{`ua-a got "SIP/2.0 488 Media Port Change" to re-INVITE 3, want 200`}},
		{"no response to the resume", func(a, b []SIPLine) ([]SIPLine, []SIPLine) { return slices.Delete(a, 8, 9), b },
			[3]string{1: "ua-a got no final response to re-INVITE 3"}},
		{"the hold not at ua-b", func(a, b []SIPLine) ([]SIPLine, []SIPLine) { return a, slices.Delete(b, 4, 5) },
			[3]string{2: "re-INVITE 2 did not reach ua-b"}},
		{"no response of ua-b to the hold", func(a, b []SIPLine) ([]SIPLine, []SIPLine) { return a, slices.Delete(b, 5, 6) },
			[3]string{2: "ua-b sent no final response to re-INVITE 2"}},
	} {
		ca, cb := c.edit(slices.Clone(a), slices.Clone(b))
		fails, lacksA, lacksB := redirected(ca, cb, m09Moved)
		if got := [3]string{strings.Join(fails, "; "), strings.Join(lacksA, "; "), strings.Join(lacksB, "; ")}; got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestExchanged(t *testing.T) {
	const call = "m09"
	id := func(cseq uint32, end string) string { return requestPrefix(call, cseq) + end }
	req := func(cmd, id string) ngstream.Message {
		return ngstream.Message{Value: map[string]any{"command": cmd, "dra-request-id": id}}
	}
	reqs := []ngstream.Message{req("offer", id(1, "0-o")), req("answer", id(1, "tb-a")),
		req("offer", id(2, "c-ro")), req("answer", id(2, "tb-a")), req("offer", id(3, "c-ro")), req("answer", id(3, "tb-a"))}
	records := func() []journal.Record {
		var js []journal.Record
		for _, r := range reqs {
			js = append(js, journal.Record{Kind: journal.Reply, ID: ngString(r, "dra-request-id"), Result: "ok"})
		}
		return js
	}
	for _, c := range []struct {
		name           string
		edit           func(reqs []ngstream.Message, js []journal.Record) ([]ngstream.Message, []journal.Record)
		fails, missing string
	}{
		{"no journal", func(rs []ngstream.Message, _ []journal.Record) ([]ngstream.Message, []journal.Record) { return rs, nil }, "", ""},
		{"one of each", func(rs []ngstream.Message, js []journal.Record) ([]ngstream.Message, []journal.Record) { return rs, js }, "", ""},
		{"an offer sent again", func(rs []ngstream.Message, js []journal.Record) ([]ngstream.Message, []journal.Record) {
			return slices.Insert(rs, 3, rs[2]), js
		}, "", ""},
		{"a second offer", func(rs []ngstream.Message, js []journal.Record) ([]ngstream.Message, []journal.Record) {
			return append(rs, req("offer", id(3, "v1-xo"))), js
		}, fmt.Sprintf("re-INVITE 3: offers %q, want one", []string{id(3, "c-ro"), id(3, "v1-xo")}), ""},
		{"no answer to the hold", func(rs []ngstream.Message, js []journal.Record) ([]ngstream.Message, []journal.Record) {
			return slices.Delete(rs, 3, 4), js
		}, "", "re-INVITE 2: no answer"},
		{"the resume's offer refused", func(rs []ngstream.Message, js []journal.Record) ([]ngstream.Message, []journal.Record) {
			js[4].Result = "error"
			return rs, js
		}, "re-INVITE 3: the relay did not accept the offer " + id(3, "c-ro"), ""},
		{"the hold's answer first", func(rs []ngstream.Message, js []journal.Record) ([]ngstream.Message, []journal.Record) {
			rs[2], rs[3] = rs[3], rs[2]
			return rs, js
		}, "re-INVITE 2: its answer came before its offer", ""},
	} {
		rs, js := c.edit(slices.Clone(reqs), records())
		fails, missing := exchanged(rs, js, js != nil, call, m09Moved)
		if got, lacks := strings.Join(fails, "; "), strings.Join(missing, "; "); got != c.fails || lacks != c.missing {
			t.Errorf("%s: got %q, missing %q; want %q, missing %q", c.name, got, lacks, c.fails, c.missing)
		}
	}
}

// m09Run returns m01's run as an M09-MVP call that holds: with m09Logs'
// re-INVITEs in the bridge capture, an offer and an answer that the relay
// accepted for the hold and for the resume, and media for seconds in which
// ua-b's stops for the hold and goes on after it.
func m09Run(t *testing.T, step time.Duration, seconds int) (Run, call) {
	t.Helper()
	r, c := m01Run(t)
	r.A.SIP, r.B.SIP = m09Logs(t, step)
	// The capture's call is m01's, a week before.
	r = byeAfter(answeredAt(r, r.A.SIP[3].At), 5*step)
	// m01 ran without gates, so its offer has no dra-* keys.
	r.Epochs = []v1alpha1.RelayEpoch{{}}
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	var js []journal.Record
	for _, l := range r.A.SIP[5:13] {
		src, dst := uaASIP, kamSIP
		if !l.Sent {
			src, dst = kamSIP, uaASIP
		}
		m := sipua.Msg{Start: l.Start, Hdrs: [][2]string{{"call-id", c.ID}, {"cseq", fmt.Sprint(l.CSeq, " ", l.Method)},
			{"from", "<sip:ua-a@10.77.0.10>;tag=fa"}, {"to", "<sip:ua-b@10.77.0.10>;tag=tb"}}}
		r.Bridge = append(r.Bridge, capture.UDP{At: l.At, Src: src, Dst: dst, Payload: m.Bytes()})
		if !l.Sent || l.CSeq > 3 {
			continue
		}
		for i, x := range [][2]string{{"offer", "c-ro"}, {"answer", "tb-a"}} {
			id := requestPrefix(c.ID, l.CSeq) + x[1]
			u := ngDatagram(int(10*l.CSeq)+i, kamNG, gate, "command", x[0], "call-id", c.ID, "dra-request-id", id)
			u.At = l.At.Add(time.Duration(i+1) * time.Millisecond)
			r.Bridge = append(r.Bridge, u)
			js = append(js, journal.Record{Kind: journal.Reply, ID: id, Result: "ok"})
		}
	}
	r.Journals = map[string][]journal.Record{c.Relay.Name: js}
	r.BridgeStats.Frames = len(r.Bridge)
	r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)

	t0, _, _ := established(r.A.SIP)
	r.Clock = time.Millisecond
	scripted(&r, t0, seconds)
	for _, ps := range []*[]Packet{&r.B.Out, &r.A.In} {
		for i, p := range *ps {
			if !p.At.Before(t0.Add(step)) {
				(*ps)[i].At = p.At.Add(step + 10*time.Millisecond)
			}
		}
		*ps = slices.DeleteFunc(*ps, func(p Packet) bool { return p.At.After(t0.Add(time.Duration(seconds) * time.Second)) })
	}
	bridged(&r, c.Legs)
	return r, c
}

// dropNG removes the last NG request cmd from r's bridge capture.
func (r *Run) dropNG(cmd string) {
	for i, u := range slices.Backward(r.Bridge) {
		if strings.Contains(string(u.Payload), fmt.Sprintf("7:command%d:%s", len(cmd), cmd)) {
			r.Bridge = slices.Delete(r.Bridge, i, i+1)
			r.BridgeStats.Frames--
			r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
			return
		}
	}
}

func TestM09(t *testing.T) {
	t.Parallel()
	r, c := m09Run(t, 10*time.Second, 50)
	codec := r.A.SIP[9].At // when ua-a sent the codec change
	t0, _, _ := established(r.A.SIP)
	offer := func(r *Run) {
		u := ngDatagram(9, kamNG, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort), "command", "offer", "call-id", c.ID, "dra-request-id", requestPrefix(c.ID, 4)+"c-ro")
		u.At = codec.Add(time.Millisecond)
		r.add(u)
	}
	// deaf removes a second of what u heard, at from after t0.
	deaf := func(u *UA, from time.Duration) {
		u.In = slices.DeleteFunc(slices.Clone(u.In), func(p Packet) bool { return p.At.After(t0.Add(from)) && p.At.Before(t0.Add(from+time.Second)) })
	}
	onHold := func(r *Run) {
		r.B.Out = slices.Insert(slices.Clone(r.B.Out), 500, Packet{At: t0.Add(15 * time.Second)})
	}
	// resumed adds the SDP of the hold and the resume: ua-b gets the resume
	// with the direction dir.
	resumed := func(dir string) func(*Run) {
		return func(r *Run) {
			for i, dirs := range [][2]string{{"sendonly", "sendonly"}, {"sendrecv", dir}} {
				at, cseq := r.A.SIP[5+2*i].At, fmt.Sprintf("%d INVITE", m09Moved[i])
				var us [2]capture.UDP
				for k, d := range dirs {
					us[k] = sdpToB(r, &c, at.Add(time.Duration(k)*time.Millisecond), "a=sendrecv", "a="+d)
					us[k].Payload = bytes.Replace(us[k].Payload, []byte("2 INVITE"), []byte(cseq), 1)
				}
				us[0].Src, us[0].Dst = uaASIP, kamSIP
				r.add(us[0])
				r.add(us[1])
				r.add(answerOf(us[1], "200 OK", cseq))
			}
		}
	}
	fragment := func(r *Run) { r.BridgeStats.FragmentsDropped = 1 }
	// The relay refuses the hold's offer.
	refuses := func(r *Run) {
		js := slices.Clone(r.Journals[c.Relay.Name])
		js[0].Result = "error"
		r.Journals = map[string][]journal.Record{c.Relay.Name: js}
	}
	lacks := func(name string) func(*Run) {
		return func(r *Run) { r.Unread = map[string]string{name: "missing or empty"} }
	}
	noA := func(r *Run) { r.A.SIP = nil; lacks("ua-a/out/sip.log")(r) }
	// The codec change gets 200 in the bridge capture.
	answered := func(r *Run) {
		i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.Dst == uaASIP && bytes.Contains(u.Payload, []byte("488 Codec")) })
		r.Bridge[i].Payload = bytes.Replace(r.Bridge[i].Payload, []byte("488 Codec Change"), []byte("200 OK"), 1)
	}
	// ua-a's sip.log lacks the lines before the second copy of its hold.
	lateHold := func(r *Run) {
		lacks("ua-a/out/sip.log")(r)
		r.A.SIP = r.A.SIP[5:]
		r.A.SIP[0].At, r.A.SIP[0].Missing = r.A.SIP[0].At.Add(500*time.Millisecond), 6
		r.A.SIP[1].At = r.A.SIP[1].At.Add(500 * time.Millisecond)
	}
	// ua-b's sip.log is from another run, d later.
	stray := func(d time.Duration) func(*Run) {
		return func(r *Run) {
			r.B.SIP = slices.Clone(r.B.SIP)
			for i := range r.B.SIP {
				r.B.SIP[i].At = r.B.SIP[i].At.Add(d)
			}
		}
	}
	noJournal := func(r *Run) { r.Journals = nil; lacks("journals/" + c.Relay.Name + ".journal")(r) }
	noCapture := func(r *Run) { *r = unread(*r) }
	for _, tc := range []struct {
		name  string
		edits []func(*Run)
		want  string // the results of direction, refused, ng, media and block
	}{
		{"as it should", nil, "holds holds holds holds holds"},
		{"an NG request for the codec change", []func(*Run){offer}, "holds holds fail holds holds"},
		{"the codec change answered", []func(*Run){func(r *Run) { r.A.SIP[10].Start, r.A.SIP[10].Status = "SIP/2.0 200 OK", 200 }}, "holds fail holds holds holds"},
		{"the codec change at ua-b", []func(*Run){func(r *Run) {
			u := sipDatagram(0, kamSIP, uaBSIP, "INVITE sip:ua-b@10.77.0.22 SIP/2.0", "4 INVITE", "")
			u.Payload = bytes.Replace(u.Payload, []byte("m13"), []byte(c.ID), 1)
			r.add(u)
		}}, "holds fail holds holds holds"},
		{"a fifth re-INVITE", []func(*Run){func(r *Run) {
			r.A.SIP = slices.Insert(r.A.SIP, 13, SIPLine{At: codec, Sent: true, Start: "INVITE", CSeq: 6, Method: "INVITE"})
		}}, "holds fail holds holds holds"},
		{"the hold not accepted", []func(*Run){refuses}, "fail holds holds holds holds"},
		{"no answer for the resume", []func(*Run){func(r *Run) { r.dropNG("answer") }}, "fail holds holds holds holds"},
		{"the same, a fragment lost", []func(*Run){func(r *Run) { r.dropNG("answer") }, fragment}, "void void void void holds"},
		{"no 200 to the resume", []func(*Run){func(r *Run) { r.A.SIP = slices.Delete(r.A.SIP, 8, 9) }}, "fail holds holds void holds"},
		{"the resume not at ua-b", []func(*Run){func(r *Run) { r.B.SIP = slices.Delete(r.B.SIP, 6, 7) }}, "fail holds holds void holds"},
		{"no BYE to ua-b", []func(*Run){func(r *Run) {
			*r = byeKept(*r)
			r.add(capture.UDP{At: t0.Add(m09Length + 2*time.Second)})
		}}, "fail void holds holds holds"},
		{"no RelayEpoch at the end", []func(*Run){func(r *Run) { r.Epochs = nil }}, "holds holds holds holds fail"},
		{"the call refused", []func(*Run){func(r *Run) { r.A.SIP[3].Status, r.A.SIP[3].Start = 503, "SIP/2.0 503" }}, "fail holds holds void holds"},
		{"the hold missing from ua-a's sip.log", []func(*Run){func(r *Run) { r.A.SIP = slices.Delete(r.A.SIP, 5, 6) }}, "holds holds holds void holds"},
		{"the hold in the call's first second", []func(*Run){func(r *Run) { r.A.SIP[5].At = t0.Add(time.Second) }}, "holds holds holds void holds"},
		{"no 200 to the hold at ua-b", []func(*Run){func(r *Run) { r.B.SIP = slices.Delete(r.B.SIP, 5, 6) }}, "fail holds holds void holds"},
		{"ua-b sends on hold", []func(*Run){onHold}, "holds holds holds fail holds"},
		{"the same, no 200 to the first INVITE anywhere", []func(*Run){noA, noCapture, onHold, func(r *Run) { r.B.SIP = r.B.SIP[4:] }}, "void void void fail void"},
		{"ua-b does not hear ua-a on hold", []func(*Run){func(r *Run) { deaf(&r.B, 12*time.Second) }}, "holds holds holds fail holds"},
		{"ua-a does not hear ua-b before the hold", []func(*Run){func(r *Run) { deaf(&r.A, 4*time.Second) }}, "holds holds holds fail holds"},
		{"ua-a does not hear ua-b at the codec change", []func(*Run){func(r *Run) { deaf(&r.A, 30*time.Second) }}, "holds holds holds fail holds"},
		{"the same, no capture", []func(*Run){func(r *Run) { deaf(&r.A, 30*time.Second) }, noCapture}, "void void void fail void"},
		{"the resume as sent", []func(*Run){resumed("sendrecv")}, "holds holds holds holds holds"},
		{"the resume reached ua-b as inactive", []func(*Run){resumed("inactive")}, "holds holds holds fail holds"},
		{"the video added at the end", []func(*Run){func(r *Run) { r.A.SIP[11].At = t0.Add(48 * time.Second) }}, "holds holds holds void holds"},
		{"media straight from UA to UA", []func(*Run){func(r *Run) {
			r.add(capture.UDP{At: t0.Add(5 * time.Second), Src: c.Legs.Caller.RTP, Dst: c.Legs.Callee.RTP, Payload: []byte("x")})
		}}, "holds holds holds fail holds"},
		{"ua-b ended the call", []func(*Run){func(r *Run) {
			r.A.SIP = slices.Insert(r.A.SIP, 9, SIPLine{At: codec, Start: "BYE", CSeq: 1, Method: "BYE"})
		}}, "fail holds holds holds holds"},
		{"ua-a ended the call early", []func(*Run){func(r *Run) { r.A.SIP[13].At = t0.Add(49 * time.Second) }}, "fail holds holds holds holds"},
		{"ua-b got the BYE early", []func(*Run){func(r *Run) { r.B.SIP = endAt(r.B.SIP, t0.Add(40*time.Second)) }}, "fail holds holds holds holds"},
		{"ua-b's sip.log an hour old, ua-b sends on hold", []func(*Run){stray(-time.Hour), onHold}, "void holds holds void holds"},
		{"the same, an hour late", []func(*Run){stray(time.Hour), onHold}, "void holds holds void holds"},
		{"ua-b's sip.log an hour old, with an early BYE", []func(*Run){func(r *Run) { r.B.SIP = endAt(r.B.SIP, t0.Add(40*time.Second)) }, stray(-time.Hour)},
			"void holds holds void holds"},
		{"ua-b's sip.log an hour old, without the resume", []func(*Run){func(r *Run) { r.B.SIP = slices.Delete(slices.Clone(r.B.SIP), 6, 7) }, stray(-time.Hour)},
			"void holds holds void holds"},
		{"ua-b's sip.log 2 s old, none of ua-a", []func(*Run){noA, stray(-2 * time.Second)}, "void void holds void holds"},
		{"ua-b's sip.log an hour old, none of ua-a", []func(*Run){noA, stray(-time.Hour)}, "void void holds void holds"},
		// A file that is missing voids what reads it, and hides no failure.
		{"no sip.log of ua-a, an early BYE", []func(*Run){noA, func(r *Run) { *r = byeAfter(*r, 48*time.Second) }}, "fail void holds holds holds"},
		{"no sip.log of ua-a, the codec change answered", []func(*Run){noA, answered}, "void fail holds holds holds"},
		{"no sip.log of ua-a", []func(*Run){noA}, "void void holds holds holds"},
		{"no 200 to ua-a's first INVITE in its sip.log", []func(*Run){func(r *Run) { r.A.SIP = slices.Delete(r.A.SIP, 3, 4) }}, "void void holds holds holds"},
		{"ua-a's sip.log starts again at the hold sent again", []func(*Run){lateHold}, "void void holds holds holds"},
		{"the same, a fragment lost", []func(*Run){lateHold, fragment}, "void void void void holds"},
		// Only ua-b's sip.log shows that the hold began earlier.
		{"the same, no capture", []func(*Run){lateHold, func(r *Run) {
			noCapture(r)
			r.Unread["ua-a/out/sip.log"] = "missing or empty"
		}}, "void void void void void"},
		{"the same, and no sip.log of ua-b", []func(*Run){lateHold, func(r *Run) {
			noCapture(r)
			r.B.SIP, r.Unread["ua-a/out/sip.log"], r.Unread["ua-b/out/sip.log"] = nil, "missing or empty", "missing or empty"
		}}, "void void void void void"},
		{"the same, and a sip.log of ua-b that ends before the hold", []func(*Run){lateHold, func(r *Run) {
			noCapture(r)
			r.Unread["ua-a/out/sip.log"] = "missing or empty"
			i := slices.IndexFunc(r.B.SIP, func(l SIPLine) bool { return l.Method == "INVITE" && l.CSeq == m09Moved[0] })
			r.B.SIP = r.B.SIP[:i]
		}}, "void void void void void"},
		{"nowhere ua-a's 200", []func(*Run){noA, noCapture}, "void void void void void"},
		{"the same, ua-b deaf", []func(*Run){noA, noCapture, func(r *Run) { deaf(&r.B, 12*time.Second) }}, "void void void fail void"},
		{"the same, no ACK at ua-b", []func(*Run){noA, noCapture, func(r *Run) {
			deaf(&r.B, 12*time.Second)
			r.B.SIP = slices.DeleteFunc(r.B.SIP, func(l SIPLine) bool { return l.Method == "ACK" })
		}}, "void void void fail void"},
		{"no sip.log of ua-a, the hold not accepted", []func(*Run){noA, refuses}, "fail void holds holds holds"},
		{"no sip.log of ua-a, its first 200 not captured", []func(*Run){noA, func(r *Run) {
			i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
				return u.Dst == uaASIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200 OK"))
			})
			r.Bridge = slices.Delete(r.Bridge, i, i+1)
		}}, "void void holds void holds"},
		{"no sip.log of ua-a, an NG request", []func(*Run){noA, offer}, "void void fail holds holds"},
		{"no journal", []func(*Run){noJournal}, "void holds holds holds holds"},
		{"no journal, and no reason why", []func(*Run){func(r *Run) { r.Journals = nil }}, "void holds holds holds holds"},
		{"no journal, no answer for the resume", []func(*Run){noJournal, func(r *Run) { r.dropNG("answer") }}, "fail holds holds holds holds"},
		{"no capture", []func(*Run){noCapture}, "void void void void void"},
		{"no capture, the codec change answered", []func(*Run){noCapture, func(r *Run) { r.A.SIP[10].Start, r.A.SIP[10].Status = "SIP/2.0 200 OK", 200 }}, "void fail void void void"},
		{"a fragment lost, an NG request", []func(*Run){fragment, offer}, "void void fail void holds"},
		{"no BYE captured", []func(*Run){func(r *Run) { *r = without(*r, "BYE ") }}, "void void void holds holds"},
		{"no topology.json", []func(*Run){func(r *Run) { *r = noTopology(*r) }}, "void void void void void"},
	} {
		run := r
		run.A.SIP, run.B.SIP, run.Bridge = slices.Clone(r.A.SIP), slices.Clone(r.B.SIP), slices.Clone(r.Bridge)
		for _, edit := range tc.edits {
			edit(&run)
		}
		if obs, _ := M09(run); resultsOf(obs) != tc.want {
			t.Errorf("%s: got %s, want %s: %q", tc.name, resultsOf(obs), tc.want, obs)
		}
	}
}

// TestM09Apart: clocks that are not known to agree, or a stop by the driver,
// fail nothing that the UAs did right, and hide nothing else.
func TestM09Apart(t *testing.T) {
	t.Parallel()
	good, c := m09Run(t, 10*time.Second, 50)
	t0, _, _ := established(good.A.SIP)
	dated(&good, t0)
	good.Unread = map[string]string{"ua-a/out/recv.wav": "not judged", "ua-b/out/recv.wav": "not judged"}
	apart := lacking(lacking(good, clockRecords["ua-a"]), clockRecords["ua-b"])
	apart.Clock = 2 * anyClock
	stopped := func(d time.Duration) Run {
		r := stops(good, c.ID, "ua-b", "BYE sip:ua@10.77.0.21 SIP/2.0", d)
		r.B.Stopped, r.B.Exit = r.A.SIP[3].At.Add(d), "1"
		return r
	}
	unread := func(r Run) Run {
		r = lacking(r, "ua-b/stopped")
		r.B.Stopped = time.Time{}
		return r
	}
	none := func(*Run) {}
	deaf := func(u func(r *Run) *UA, from time.Duration) func(*Run) {
		return func(r *Run) {
			ps := &u(r).In
			*ps = slices.DeleteFunc(slices.Clone(*ps), func(p Packet) bool { return p.At.After(t0.Add(from)) && p.At.Before(t0.Add(from+time.Second)) })
		}
	}
	a, b := func(r *Run) *UA { return &r.A }, func(r *Run) *UA { return &r.B }
	for _, tc := range []struct {
		name string
		run  Run
		edit func(*Run)
		want string // the results of direction, refused, ng, media and block
	}{
		{"apart", apart, none, "void holds holds void holds"},
		{"apart, ua-b does not hear ua-a on hold", apart, deaf(b, 12*time.Second), "void holds holds fail holds"},
		{"apart, ua-a does not hear ua-b before the hold", apart, deaf(a, 4*time.Second), "void holds holds fail holds"},
		{"apart, ua-a does not hear ua-b after the resume", apart, deaf(a, 30*time.Second), "void holds holds fail holds"},
		{"stopped after the codec change", stopped(35 * time.Second), none, "void void void void holds"},
		{"the same, ua-a does not hear ua-b before the hold", stopped(35 * time.Second), deaf(a, 4*time.Second), "void void void fail holds"},
		{"stopped on hold", stopped(15 * time.Second), none, "void void void void holds"},
		{"the same, ua-b does not hear ua-a", stopped(15 * time.Second), deaf(b, 12*time.Second), "void void void fail holds"},
		{"stopped at 45 s, no answer for the resume", stopped(45 * time.Second), func(r *Run) { r.dropNG("answer") }, "fail void void void holds"},
		{"the same, a frame cut short", stopped(45 * time.Second), func(r *Run) {
			r.dropNG("answer")
			r.BridgeStats.Truncated = 1
		}, "void void void void holds"},
		{"stopped at 45 s, no request for the resume", stopped(45 * time.Second), func(r *Run) {
			r.dropNG("answer")
			r.dropNG("offer")
		}, "fail void void void holds"},
		{"stopped within a second of the resume, no answer for it", stopped(20500 * time.Millisecond), func(r *Run) { r.dropNG("answer") }, "void void void void holds"},
		{"stopped, the time not known", unread(stopped(35 * time.Second)), none, "void void void void holds"},
	} {
		r := tc.run
		tc.edit(&r)
		if tc.run.Clock > time.Hour {
			shift(&r, time.Hour, -time.Hour)
		}
		if obs, _ := M09(r); resultsOf(obs) != tc.want {
			t.Errorf("%s: got %s, want %s: %v", tc.name, resultsOf(obs), tc.want, obs)
		}
	}
}
