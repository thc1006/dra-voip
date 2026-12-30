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
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// m08Lines writes ua-a's and ua-b's sip.log of one of M08's calls that
// began at at: ua-a's INVITE, then code after 100 ms.
func m08Lines(at time.Time, name string, code int) (a, b []SIPLine) {
	line := func(ms int, sent bool, start, method string) SIPLine {
		var status int
		_, _ = fmt.Sscanf(start, "SIP/2.0 %d", &status)
		return SIPLine{At: at.Add(time.Duration(ms) * time.Millisecond), Sent: sent, Start: start, Status: status, CSeq: 1, Method: method}
	}
	const invite = "INVITE sip:ua-b@10.77.0.24 SIP/2.0"
	a = []SIPLine{line(0, true, invite, "INVITE"), line(100, false, fmt.Sprintf("SIP/2.0 %d x", code), "INVITE")}
	b = []SIPLine{line(5, false, invite, "INVITE")}
	if name != "timeout" {
		b = append(b, line(6, true, "SIP/2.0 180 Ringing", "INVITE"))
	}
	return a, b
}

// m01Between returns udps, m01's capture, without its media, its 200 at
// t0 and what comes from its BYE on at end.
func m01Between(udps []capture.UDP, t0, end time.Time) []capture.UDP {
	udps = slices.DeleteFunc(slices.Clone(udps), func(u capture.UDP) bool { return len(u.Payload) > 0 && u.Payload[0]>>6 == 2 })
	at := func(start string, dst netip.AddrPort) time.Time {
		return udps[slices.IndexFunc(udps, func(u capture.UDP) bool { return u.Dst == dst && bytes.HasPrefix(u.Payload, []byte(start)) })].At
	}
	answered, bye := at("SIP/2.0 200 OK", uaASIP), at("BYE ", kamSIP)
	for i, u := range udps {
		if u.At.Before(bye) {
			udps[i].At = u.At.Add(t0.Sub(answered))
		} else {
			udps[i].At = u.At.Add(end.Sub(bye))
		}
	}
	return udps
}

// bystander returns a run with m01's call as the bystander's, up for m08Length,
// without its media and no other call yet.
func bystander(t *testing.T) (BesideRun, call) {
	t.Helper()
	x, c := m01Run(t)
	x.A.SIP, x.B.SIP = ng13Logs(t)
	t0, _, _ := established(x.A.SIP)
	x.A.SIP = slices.DeleteFunc(x.A.SIP, func(l SIPLine) bool { return l.Method != "INVITE" || l.CSeq != 1 })
	x.A.SIP = append(x.A.SIP, SIPLine{At: t0.Add(m08Length), Sent: true, Start: "BYE sip:ua-b@10.77.0.22:5060 SIP/2.0", CSeq: 2, Method: "BYE"})
	x.Bridge = m01Between(x.Bridge, t0, t0.Add(m08Length))
	// m01 ran without gates, so its offer has no dra-* keys.
	x.Epochs = []v1alpha1.RelayEpoch{{}}
	x.Clock = time.Millisecond
	return BesideRun{Run: x, Backend: make([]ngstream.Direction, 2)}, c
}

// talking adds the media of the bystander's call to r.
func (r *BesideRun) talking() {
	c, _ := r.open(m08Length)
	t0, _, _ := established(r.A.SIP)
	scripted(&r.Run, t0, int(m08Length/time.Second))
	bridged(&r.Run, c.Legs)
}

// backend adds NG request cmd of call id at at, and RTPengine's reply 1 ms
// later, to r's backend capture.
func (r *BesideRun) backend(at time.Time, cmd, id, result, reason string) {
	sent, got := &r.Backend[0].Messages, &r.Backend[1].Messages
	cookie := fmt.Sprint("e-", len(*sent))
	*sent = append(*sent, ngstream.Message{At: at, Cookie: cookie, Value: map[string]any{"command": cmd, "call-id": id}})
	*got = append(*got, ngstream.Message{At: at.Add(time.Millisecond), Cookie: cookie, Value: map[string]any{"result": result, "error-reason": reason}})
}

// add puts u into r's bridge capture.
func (r *Run) add(u capture.UDP) {
	r.Bridge = append(r.Bridge, u)
	r.BridgeStats.Frames++
	r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
}

// sip adds a message of call id between ua-c's and ua-d's sides, on the
// transaction via, to r's bridge capture.
func (r *Run) sip(at time.Time, src, dst netip.AddrPort, start, id, cseq, via string) {
	m := sipua.Msg{Start: start, Hdrs: [][2]string{{"via", via}, {"call-id", id}, {"cseq", cseq},
		{"from", "<sip:ua-c@10.77.0.10>;tag=fc"}, {"to", "<sip:ua-d@10.77.0.10>"}}}
	r.add(capture.UDP{At: at, Src: src, Dst: dst, Payload: m.Bytes()})
}

// m08Run returns a run of M08 that holds, and its bystander's call: M08's
// four calls from ua-c to ua-d, 10 s apart after its answer, each with its
// offer and its delete at the bystander's relay, its INVITE at both UAs'
// side and what its name needs. A query for each reaches RTPengine 41 s
// after the last delete.
func m08Run(t *testing.T) (BesideRun, call) {
	t.Helper()
	r, c := bystander(t)
	t0, _, _ := established(r.A.SIP)
	var js []journal.Record
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	for i, name := range []string{"ringing", "busy", "timeout", "early"} {
		at, id := t0.Add(time.Duration(i+1)*10*time.Second), "m08-"+name
		e := BesideCall{Name: name, ID: id, A: UA{Name: "ua-c", Exit: "0"}, B: UA{Name: "ua-d", Exit: "0"}}
		kam, a := r.kamailio("ua-c")
		_, b := r.kamailio("ua-d")
		sip := func(ms int, src, dst netip.AddrPort, start, method, via string) {
			r.sip(at.Add(time.Duration(ms)*time.Millisecond), src, dst, start, id, "1 "+method, via)
		}
		const invite = "INVITE sip:ua-b@10.77.0.24 SIP/2.0"
		up, down := "SIP/2.0/UDP a;branch=z9hG4bK1", "SIP/2.0/UDP k;branch=z9hG4bK2"
		sip(0, a, kam, invite, "INVITE", up)
		ng := func(ms int, cmd string, kv ...string) {
			u := ngDatagram(1000*i+ms, kamNG, gate, append([]string{"command", cmd, "call-id", id, "from-tag", "t" + name,
				"dra-claim-uid", "uid-1", "dra-relay-epoch", "ep-1"}, kv...)...)
			u.At = at.Add(time.Duration(ms) * time.Millisecond)
			r.add(u)
		}
		ng(3, "offer")
		del := requestPrefix(id, 1) + fmt.Sprintf("%d-d", c.Relay.SetID)
		ng(600, "delete", "dra-request-id", del)
		js = append(js, journal.Record{Kind: journal.Reply, ID: del, Result: "ok"})
		r.backend(at.Add(601*time.Millisecond), "delete", id, "ok", "")
		if name == "early" {
			sip(1, a, kam, "CANCEL sip:ua-b@10.77.0.24 SIP/2.0", "CANCEL", up)
		}
		sip(2, kam, a, "SIP/2.0 100 trying", "INVITE", up)
		sip(5, kam, b, invite, "INVITE", down)
		if name != "timeout" {
			sip(6, b, kam, "SIP/2.0 180 Ringing", "INVITE", down)
		}
		if name == "ringing" {
			sip(7, kam, a, "SIP/2.0 180 Ringing", "INVITE", up)
			sip(19, a, kam, "CANCEL sip:ua-b@10.77.0.24 SIP/2.0", "CANCEL", up)
		}
		if name == "ringing" || name == "early" {
			sip(20, kam, b, "CANCEL sip:ua-b@10.77.0.24 SIP/2.0", "CANCEL", down)
		}
		if name != "timeout" {
			sip(21, b, kam, fmt.Sprintf("SIP/2.0 %d x", m08Status[name]), "INVITE", down)
		}
		sip(100, kam, a, fmt.Sprintf("SIP/2.0 %d x", m08Status[name]), "INVITE", up)
		e.A.SIP, e.B.SIP = m08Lines(at, name, m08Status[name])
		r.Calls = append(r.Calls, e)
	}
	for _, e := range r.Calls {
		r.backend(t0.Add(82*time.Second), "query", e.ID, "error", "Unknown call-id")
	}
	r.backend(t0.Add(83*time.Second), "query", c.ID, "ok", "")
	r.Journals = map[string][]journal.Record{c.Relay.Name: js}
	return r, c
}

// edit changes the first datagram of r's bridge capture whose payload has
// each of has.
func (r *Run) edit(change func(u *capture.UDP), has ...string) {
	for i, u := range r.Bridge {
		if !slices.ContainsFunc(has, func(s string) bool { return !strings.Contains(string(u.Payload), s) }) {
			change(&r.Bridge[i])
			return
		}
	}
	panic(fmt.Sprintf("no datagram has %q", has))
}

// cut makes r's bridge capture lose a part of a frame.
func cut(r *BesideRun) { r.BridgeStats.Truncated = 1 }

func TestM08SIP(t *testing.T) {
	t.Parallel()
	replace := func(from, to string) func(*capture.UDP) {
		return func(u *capture.UDP) { u.Payload = []byte(strings.Replace(string(u.Payload), from, to, 1)) }
	}
	drop := func(u *capture.UDP) { u.Payload = nil }
	no486 := func(r *BesideRun) { r.Calls[1].A.SIP = r.Calls[1].A.SIP[:1] }
	// ringingLog has ringing's caller get a 408, and the 180 by its sip.log
	// alone.
	ringingLog := func(r *BesideRun) {
		r.edit(drop, "SIP/2.0 180", "m08-ringing", "z9hG4bK1")
		r.Calls[0].A.SIP[1].Status = 408
		r.Calls[0].A.SIP = append(r.Calls[0].A.SIP, SIPLine{Start: "SIP/2.0 180 Ringing", Status: 180, CSeq: 1, Method: "INVITE"})
		cut(r)
	}
	for _, tc := range []struct {
		name string
		edit func(r *BesideRun)
		want string // in the result
	}{
		{"as it should", func(*BesideRun) {}, "m08-sip holds"},
		{"ringing got a 486", func(r *BesideRun) { r.Calls[0].A.SIP[1].Status = 486 }, "m08-sip fail: ringing: ua-c got 486 to INVITE 1, want 487"},
		{"the 486 only in the capture", no486, "m08-sip holds"},
		{"busy got no response", func(r *BesideRun) { no486(r); r.edit(drop, "SIP/2.0 486", "z9hG4bK1") }, "m08-sip fail: busy: ua-c got no final response to INVITE 1, want 486"},
		{"the same, a frame cut short", func(r *BesideRun) { no486(r); r.edit(drop, "SIP/2.0 486", "z9hG4bK1"); cut(r) }, "m08-sip void: the bridge capture has 1 frames cut short; busy: ua-c got no final"},
		{"no 180 of ringing's callee", func(r *BesideRun) { r.edit(drop, "SIP/2.0 180", "m08-ringing", "z9hG4bK2") },
			"m08-sip void: ringing: ua-d sent no 180 to INVITE 1"},
		{"the 180 did not reach ringing's caller", func(r *BesideRun) {
			r.edit(drop, "SIP/2.0 180", "m08-ringing", "z9hG4bK1")
			r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK1")
			r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK2")
			r.Calls[0].A.SIP[1].Status = 408
		}, "m08-sip fail: ringing: ua-c got 408 to INVITE 1, want 487"},
		{"no CANCEL of ringing's caller", func(r *BesideRun) {
			r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK1")
			r.Calls[0].A.SIP[1].Status = 408
		}, "m08-sip void: ringing: no CANCEL from ua-c after the 180"},
		{"the same, the 180 in its sip.log alone", func(r *BesideRun) {
			ringingLog(r)
			r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK1")
		}, "m08-sip void: the bridge capture has 1 frames cut short; ringing: no CANCEL from ua-c after the 180"},
		{"a 408, the 180 and the CANCEL in its sip.log alone", func(r *BesideRun) {
			ringingLog(r)
			r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK1")
			r.Calls[0].A.SIP = append(r.Calls[0].A.SIP, SIPLine{Sent: true, Start: "CANCEL sip:ua-b@10.77.0.24 SIP/2.0", CSeq: 1, Method: "CANCEL"})
		}, "m08-sip fail: ringing: ua-c got 408 to INVITE 1, want 487; the bridge capture has"},
		{"the same, and a 486 that the callee did not send", func(r *BesideRun) {
			r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK1")
			r.Calls[0].A.SIP[1].Status = 486
		}, "m08-sip fail: ringing: ua-c got 486 to INVITE 1, want 487"},
		{"no 487 of ringing's callee", func(r *BesideRun) { r.edit(drop, "SIP/2.0 487", "m08-ringing", "z9hG4bK2") },
			"m08-sip void: ringing: ua-d sent no final response to INVITE 1 after its CANCEL"},
		{"no 486 of busy's callee", func(r *BesideRun) {
			r.edit(drop, "SIP/2.0 486", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
		}, "m08-sip void: busy: ua-d sent no 486 to INVITE 1"},
		{"the same, by its sip.log alone", func(r *BesideRun) {
			r.edit(drop, "SIP/2.0 486", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
			cut(r)
		}, "m08-sip void: the bridge capture has 1 frames cut short; busy: ua-d sent no 486 to INVITE 1"},
		{"the same, lines missing in it", func(r *BesideRun) {
			r.edit(drop, "SIP/2.0 486", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
			r.Calls[1].B.SIP[0].Missing = 1
			cut(r)
		}, "m08-sip fail: busy: ua-c got 408 to INVITE 1, want 486"},
		{"a 500 of busy's callee", func(r *BesideRun) {
			r.edit(replace("486", "500"), "SIP/2.0 486", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 500
		}, "m08-sip void: busy: ua-d sent no 486 to INVITE 1"},
		{"no 486 of busy's callee, and a 500 to its caller", func(r *BesideRun) {
			r.edit(drop, "SIP/2.0 486", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 500
		}, "m08-sip fail: busy: ua-c got 500 to INVITE 1, want 486"},
		{"a 408 after the callee's 486", func(r *BesideRun) { r.Calls[1].A.SIP[1].Status = 408 }, "m08-sip fail: busy: ua-c got 408 to INVITE 1, want 486"},
		{"the same, the 486 in its sip.log alone", func(r *BesideRun) {
			r.edit(drop, "SIP/2.0 486", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
			r.Calls[1].B.SIP = append(r.Calls[1].B.SIP, SIPLine{Sent: true, Start: "SIP/2.0 486 x", Status: 486, CSeq: 1, Method: "INVITE"})
			cut(r)
		}, "m08-sip fail: busy: ua-c got 408 to INVITE 1, want 486; the bridge capture has"},
		{"busy's callee got no INVITE", func(r *BesideRun) {
			r.edit(drop, "INVITE ", "m08-busy", "z9hG4bK2")
			r.edit(drop, "SIP/2.0 486", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
		}, "m08-sip fail: busy: no INVITE reached ua-d; busy: ua-c got 408 to INVITE 1, want 486"},
		{"no response of early's callee", func(r *BesideRun) {
			r.edit(drop, "SIP/2.0 180", "m08-early")
			r.edit(drop, "SIP/2.0 487", "m08-early", "z9hG4bK2")
		}, "m08-sip void: early: ua-d sent no response to INVITE 1"},
		{"no sip.log of ua-c", func(r *BesideRun) { no486(r); r.Calls[1].Unread = []string{"sip.log: missing"} }, "m08-sip void: busy: sip.log: missing"},
		{"the callee stopped", func(r *BesideRun) { r.Calls[1].B.Exit = "" }, `m08-sip void: busy: ua-d's sipua exited with ""`},
		{"ringing got a 486, a frame cut short", func(r *BesideRun) { r.Calls[0].A.SIP[1].Status = 486; cut(r) }, "m08-sip fail: ringing: ua-c got 486 to INVITE 1, want 487; the bridge capture has"},
		{"no CANCEL at the callee", func(r *BesideRun) { r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK2") }, "m08-sip fail: ringing: no CANCEL reached ua-d"},
		{"the same, a frame cut short", func(r *BesideRun) { r.edit(drop, "CANCEL ", "m08-ringing", "z9hG4bK2"); cut(r) },
			"m08-sip void: the bridge capture has 1 frames cut short; ringing: no CANCEL reached"},
		{"a CANCEL of another branch", func(r *BesideRun) { r.edit(replace("z9hG4bK2", "z9hG4bK3"), "CANCEL ", "m08-early", "z9hG4bK2") },
			"m08-sip fail: early: the CANCEL to ua-d has Via"},
		{"the same, which the callee did not answer", func(r *BesideRun) {
			r.edit(replace("z9hG4bK2", "z9hG4bK3"), "CANCEL ", "m08-early", "z9hG4bK2")
			r.edit(drop, "SIP/2.0 487", "m08-early", "z9hG4bK2")
			r.Calls[3].A.SIP[1].Status = 408
		}, "m08-sip fail: early: ua-c got 408 to INVITE 1, want 487"},
		{"an early CANCEL after the 100", func(r *BesideRun) {
			r.edit(func(u *capture.UDP) { u.At = u.At.Add(3 * time.Millisecond) }, "CANCEL ", "m08-early", "z9hG4bK1")
		}, "m08-sip void: early: no CANCEL before Kamailio's first response"},
		{"no early CANCEL", func(r *BesideRun) { r.edit(drop, "CANCEL ", "m08-early", "z9hG4bK1") }, "m08-sip void: early: no CANCEL before"},
		{"timeout's callee answered", func(r *BesideRun) {
			r.add(sipDatagram(0, netip.MustParseAddrPort("10.77.0.24:5060"), kamSIP, "SIP/2.0 180 Ringing", "1 INVITE", ""))
			r.edit(replace("m13", "m08-timeout"), "180 Ringing", "m13")
		}, `m08-sip void: timeout: ua-d answered 180`},
		{"timeout's callee got no INVITE", func(r *BesideRun) { r.edit(drop, "INVITE ", "m08-timeout", "z9hG4bK2") },
			"m08-sip fail: timeout: no INVITE reached ua-d"},
		{"busy on the other relay", func(r *BesideRun) {
			r.edit(func(u *capture.UDP) {
				u.Dst = netip.AddrPortFrom(r.Topology.Relays[1].IP, r.Topology.Relays[1].NGPort)
			}, "command", "m08-busy")
		}, "m08-delete void: busy: its offer went to [relay-2], the bystander's to relay-1"},
		{"ringing began before the bystander's answer", func(r *BesideRun) {
			r.edit(func(u *capture.UDP) { u.At = u.At.Add(-11 * time.Second) }, "INVITE ", "m08-ringing", "z9hG4bK1")
		}, "m08-sip void: ringing: its INVITE came before the bystander's call stood"},
		{"no early call", func(r *BesideRun) { r.Calls = r.Calls[:3] }, "m08-sip void: the run has 0 calls early, want one"},
		{"two busy calls", func(r *BesideRun) { r.Calls = append(r.Calls, r.Calls[1]) }, "m08-sip void: the run has 2 calls busy, want one"},
		{"a frame cut short", cut, "m08-sip void: the bridge capture has 1 frames cut short"},
		{"no sip.log of ua-a", func(r *BesideRun) { r.A.SIP = nil }, "m08-sip holds"},
		{"nowhere the bystander's 200", func(r *BesideRun) {
			r.A.SIP, r.B.SIP = nil, nil
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool {
				return u.Dst == uaASIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 200"))
			})
		}, "m08-sip void: ringing: it is not known when the bystander's call stood"},
	} {
		r, _ := m08Run(t)
		tc.edit(&r)
		obs, _ := M08(r)
		if got := said(obs); !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, tc.want) }) {
			t.Errorf("%s: got %q, want %q in it", tc.name, got, tc.want)
		}
	}
}

func TestM08Deletes(t *testing.T) {
	t.Parallel()
	replace := func(from, to string) func(*capture.UDP) {
		return func(u *capture.UDP) { u.Payload = []byte(strings.Replace(string(u.Payload), from, to, 1)) }
	}
	// Backend holds a delete and its reply for each call, then a query and
	// its reply for each.
	reply := func(r *BesideRun, i int) *ngstream.Message { return &r.Backend[1].Messages[i] }
	for _, tc := range []struct {
		name         string
		edit         func(r *BesideRun)
		delete, gone string // the result of each, or its start
	}{
		{"as it should", func(*BesideRun) {}, "m08-delete holds", "m08-gone holds"},
		{"no delete", func(r *BesideRun) { r.edit(func(u *capture.UDP) { u.Dst = kamNG }, "6:delete", "m08-busy") },
			"m08-delete fail: busy: Kamailio sent no delete", "m08-gone holds"},
		{"the same, a frame cut short", func(r *BesideRun) { r.edit(func(u *capture.UDP) { u.Dst = kamNG }, "6:delete", "m08-busy"); cut(r) },
			"m08-delete void: the bridge capture has 1 frames cut short; busy: Kamailio sent no delete", "m08-gone holds"},
		{"a delete of one branch, a frame cut short", func(r *BesideRun) {
			r.edit(replace("d7:command", "d10:via-branch1:b7:command"), "6:delete", "m08-early")
			cut(r)
		}, `m08-delete fail: early: the delete has via-branch "b", so it may leave the call's other branches; the bridge capture has`, "m08-gone holds"},
		{"no offer", func(r *BesideRun) { r.edit(func(u *capture.UDP) { u.Dst = kamNG }, "5:offer", "m08-busy") },
			"m08-delete fail: busy: no relay got an offer", "m08-gone void: busy: it is not known to have been on"},
		{"no journal", func(r *BesideRun) { r.Journals = nil }, "m08-delete void: ringing: no journal of relay-1", "m08-gone holds"},
		{"a delete of another set", func(r *BesideRun) {
			r.edit(replace(fmt.Sprintf("%d-d", r.Topology.Relays[0].SetID), "9-d"), "6:delete", "m08-busy")
		}, "m08-delete fail: busy: a delete has request ID", "m08-gone holds"},
		{"a delete of another from-tag", func(r *BesideRun) { r.edit(replace("tbusy", "tbusx"), "6:delete", "m08-busy") },
			`m08-delete fail: busy: the delete has from-tag "tbusx", the offer "tbusy"`, "m08-gone holds"},
		{"a delete of another epoch", func(r *BesideRun) { r.edit(replace("ep-1", "ep-2"), "6:delete", "m08-busy") },
			`m08-delete fail: busy: the delete has dra-relay-epoch "ep-2"`, "m08-gone holds"},
		{"a delete of one branch", func(r *BesideRun) {
			r.edit(replace("d7:command", "d10:via-branch1:b7:command"), "6:delete", "m08-early")
		},
			`m08-delete fail: early: the delete has via-branch "b"`, "m08-gone holds"},
		{"a delete with a to-tag", func(r *BesideRun) {
			r.edit(replace("d7:command", "d6:to-tag1:b7:command"), "6:delete", "m08-early")
		},
			`m08-delete fail: early: the delete has to-tag "b"`, "m08-gone holds"},
		{"no final response captured", func(r *BesideRun) {
			r.edit(func(u *capture.UDP) { u.Dst = kamNG }, "SIP/2.0 486", "m08-busy", "z9hG4bK1")
		}, "m08-delete void: busy: the bridge capture has no 486 to count the delete from", "m08-gone holds"},
		{"a late delete", func(r *BesideRun) {
			r.edit(func(u *capture.UDP) { u.At = u.At.Add(5 * time.Second) }, "6:delete", "m08-timeout")
		}, "m08-delete fail: timeout: the delete came 5.5s after the final response, want at most 5s", "m08-gone holds"},
		{"a delete of another epoch, a callee that sent no 486", func(r *BesideRun) {
			r.edit(replace("ep-1", "ep-2"), "6:delete", "m08-busy")
			r.edit(func(u *capture.UDP) { u.Payload = nil }, "SIP/2.0 486", "m08-busy", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
			r.edit(replace("486", "408"), "SIP/2.0 486", "m08-busy", "z9hG4bK1")
		}, `m08-delete fail: busy: the delete has dra-relay-epoch "ep-2", the offer "ep-1"; busy: ua-d sent no 486`, "m08-gone void: busy: ua-d sent no 486"},
		{"no delete, a callee that sent no 486, a frame cut short", func(r *BesideRun) {
			r.edit(func(u *capture.UDP) { u.Dst = kamNG }, "6:delete", "m08-busy")
			r.edit(func(u *capture.UDP) { u.Payload = nil }, "SIP/2.0 486", "m08-busy", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
			cut(r)
		}, "m08-delete void: the bridge capture has 1 frames cut short; busy: ua-d sent no 486", "m08-gone void: busy: ua-d sent no 486"},
		{"a session left, a callee that sent no 486", func(r *BesideRun) {
			reply(r, 5).Value["result"] = "ok"
			r.edit(func(u *capture.UDP) { u.Payload = nil }, "SIP/2.0 486", "m08-busy", "z9hG4bK2")
			r.Calls[1].A.SIP[1].Status = 408
		}, "m08-delete void: busy: ua-d sent no 486", "m08-gone fail: busy: queried 1m1.398s after the delete's ok, RTPengine still had the session; busy: ua-d sent no 486"},
		{"no reply in the journal", func(r *BesideRun) {
			for _, js := range r.Journals {
				js[0].Result = "error"
			}
		}, "m08-delete fail: ringing: the relay's journal has no ok reply to the delete", "m08-gone holds"},
		{"RTPengine refused the delete", func(r *BesideRun) { reply(r, 0).Value["result"] = "error" },
			"m08-delete fail: ringing: RTPengine did not accept the delete", "m08-gone void: ringing: no delete that RTPengine accepted to count from"},
		{"an offer to the other relay too", func(r *BesideRun) {
			u := ngDatagram(99, kamNG, netip.AddrPortFrom(r.Topology.Relays[1].IP, r.Topology.Relays[1].NGPort), "command", "offer", "call-id", "m08-busy")
			u.At = r.Bridge[len(r.Bridge)-1].At
			r.add(u)
		}, "m08-delete void: busy: its offer went to [relay-1 relay-2]", "m08-gone holds"},
		{"no backend capture", func(r *BesideRun) { r.Backend, r.BackendErr = nil, errors.New("cut") },
			"m08-delete void: ringing: RTPengine did not accept the delete; ringing: the capture of the gate's connection to RTPengine: cut", "m08-gone void: ringing: the capture of the gate's"},
		{"a session left", func(r *BesideRun) { reply(r, 5).Value["result"] = "ok" }, "m08-delete holds",
			"m08-gone fail: busy: queried 1m1.398s after the delete's ok, RTPengine still had the session"},
		{"the same, a backend capture cut later", func(r *BesideRun) { reply(r, 5).Value["result"] = "ok"; r.BackendErr = errors.New("cut") },
			"m08-delete void: ringing: the capture of", "m08-gone fail: busy: queried 1m1.398s after the delete's ok, RTPengine still had the session; ringing: the capture of"},
		{"queried too soon", func(r *BesideRun) {
			r.Backend[0].Messages[7].At = r.Backend[1].Messages[3].At.Add(goneAfter - time.Millisecond)
		}, "m08-delete holds", "m08-gone void: early: queried 39.999s after the delete's ok, want at least 40s"},
		{"found too soon", func(r *BesideRun) {
			r.Backend[0].Messages[7].At = r.Backend[1].Messages[3].At.Add(goneAfter - time.Millisecond)
			reply(r, 7).Value["result"] = "ok"
		}, "m08-delete holds", "m08-gone void: early: queried 39.999s after"},
		{"found too soon, gone later", func(r *BesideRun) {
			at := r.Backend[1].Messages[3].At.Add(time.Second)
			r.backend(at, "query", "m08-early", "ok", "")
			for i, d := range r.Backend {
				last := len(d.Messages) - 1
				r.Backend[i].Messages = slices.Insert(d.Messages[:last:last], 4, d.Messages[last])
			}
		}, "m08-delete holds", "m08-gone holds"},
		{"no query", func(r *BesideRun) { r.Backend[0].Messages = slices.Delete(r.Backend[0].Messages, 7, 8) }, "m08-delete holds", "m08-gone void: early: no query reached RTPengine"},
		{"no reply to a query", func(r *BesideRun) { r.Backend[1].Messages = slices.Delete(r.Backend[1].Messages, 7, 8) }, "m08-delete holds", "m08-gone void: early: queried"},
		{"another error", func(r *BesideRun) { reply(r, 7).Value["error-reason"] = "x" }, "m08-delete holds", "m08-gone void: early: queried"},
	} {
		r, _ := m08Run(t)
		tc.edit(&r)
		obs, notes := M08(r)
		if got := said(obs); len(got) != 4 || !strings.HasPrefix(got[1], tc.delete) || !strings.HasPrefix(got[2], tc.gone) {
			t.Errorf("%s: got %q, want %q and %q", tc.name, got, tc.delete, tc.gone)
		}
		if tc.name == "as it should" && (len(notes) < 4 || notes[3] != "early: queried 41.398s after the delete's ok") {
			t.Errorf("notes %q, want when each of the four calls was queried", notes)
		}
	}
}

// said writes each of obs as its kind, its result and, after a colon, its
// reasons without their categories.
func said(obs []g1.Observation) []string {
	var out []string
	for _, o := range obs {
		s := o.Kind + " " + string(o.Result)
		for i, reason := range o.Reasons {
			_, why, _ := strings.Cut(string(reason), o.Kind+": ")
			s += []string{": ", "; "}[min(i, 1)] + why
		}
		out = append(out, s)
	}
	return out
}

// relayAhead moves the times of r's backend capture by d, which the run does
// not show.
func (r *BesideRun) relayAhead(d time.Duration) {
	for _, dir := range r.Backend {
		for i := range dir.Messages {
			dir.Messages[i].At = dir.Messages[i].At.Add(d)
		}
	}
	r.RelayClock, r.Unread = anyClock, maps.Clone(r.Unread)
	if r.Unread == nil {
		r.Unread = map[string]string{}
	}
	r.Unread[relayClock] = "missing or empty"
}

// TestBesideUnclocked: ua-a's clock, an hour ahead and not known to be, says
// nothing of what the bridge capture shows alone.
func TestBesideUnclocked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(r *BesideRun)
		want []string // the start of each row
	}{
		{"as it should", func(*BesideRun) {},
			[]string{"m08-sip holds", "m08-delete holds", "m08-gone holds", "m08-others void: ua-a/relay-1/ua-b: ua-b/out/recv.wav: not judged; "}},
		{"no 200 to the bystander captured", func(r *BesideRun) { r.Run = without(r.Run, "SIP/2.0 200 ") },
			[]string{"m08-sip void: ringing: it is not known when the bystander's call stood", "m08-delete void", "m08-gone void", "m08-others void"}},
	} {
		r, _ := m08Run(t)
		r.talking()
		for _, name := range []string{clockRecords["ua-a"], clockRecords["ua-b"]} {
			r.Run = lacking(r.Run, name)
		}
		r.Unread["ua-a/out/recv.wav"], r.Unread["ua-b/out/recv.wav"] = "not judged", "not judged"
		r.Clock = 2 * anyClock
		for i := range r.A.SIP {
			r.A.SIP[i].At = r.A.SIP[i].At.Add(time.Hour)
		}
		for _, ps := range [][]Packet{r.A.Out, r.A.In} {
			for i := range ps {
				ps[i].At = ps[i].At.Add(time.Hour)
			}
		}
		tc.edit(&r)
		obs, _ := M08(r)
		got := said(obs)
		for i, want := range tc.want {
			if !strings.HasPrefix(got[i], want) {
				t.Errorf("%s: got %q, want %q", tc.name, got[i], want)
			}
		}
	}
}

// stopCall has the driver stop UA c or d of r's call i d after its INVITE. The
// UA then sends start, and Kamailio answers ua-c with status.
func (r *BesideRun) stopCall(i int, ua string, d time.Duration, start string, status int) {
	r.Calls = slices.Clone(r.Calls)
	e := &r.Calls[i]
	kam, a := r.kamailio("ua-c")
	_, b := r.kamailio("ua-d")
	inv, _ := firstSIP(r.Bridge, a, kam, e.ID, requestOf("INVITE"))
	at := inv.At.Add(d)
	u, from := &e.A, a
	if ua == "ua-d" {
		u, from = &e.B, b
	}
	u.Stopped, u.Exit = at, "1"
	method, _, _ := strings.Cut(start, " ")
	if method == "SIP/2.0" {
		method = "INVITE"
	}
	r.sip(at.Add(time.Millisecond), from, kam, start, e.ID, "1 "+method, "SIP/2.0/UDP a;branch=z9hG4bKstop")
	end := fmt.Sprintf("SIP/2.0 %d x", status)
	r.sip(at.Add(2*time.Millisecond), kam, a, end, e.ID, "1 INVITE", "SIP/2.0/UDP a;branch=z9hG4bK1")
	e.A.SIP = append(e.A.SIP, SIPLine{At: at.Add(2 * time.Millisecond), Start: end, Status: status, CSeq: 1, Method: "INVITE"})
}

// unended takes the final response of r's call i from its caller.
func (r *BesideRun) unended(i int) {
	r.Calls = slices.Clone(r.Calls)
	e := &r.Calls[i]
	e.A.SIP = slices.DeleteFunc(slices.Clone(e.A.SIP), func(l SIPLine) bool { return l.Status >= 200 })
	_, a := r.kamailio("ua-c")
	r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool {
		m, err := sipmsg.Parse(u.Payload)
		return err == nil && u.Dst == a && m.CallID == e.ID && m.Status >= 200
	})
}

// TestM08Stopped: what the driver's stop of a UA causes fails nothing, and
// hides nothing from before it.
func TestM08Stopped(t *testing.T) {
	t.Parallel()
	const cancel = "CANCEL sip:ua-b@10.77.0.24 SIP/2.0"
	const ringing, busy, timeout = 0, 1, 2
	wrongFinal := func(r *BesideRun) {
		r.edit(func(u *capture.UDP) {
			u.Payload = bytes.Replace(u.Payload, []byte("SIP/2.0 487"), []byte("SIP/2.0 486"), 1)
		}, "SIP/2.0 487", "m08-ringing", "=z9hG4bK1")
		r.Calls = slices.Clone(r.Calls)
		e := &r.Calls[ringing]
		e.A.SIP = slices.Clone(e.A.SIP)
		for i, l := range e.A.SIP {
			if l.Status == 487 {
				e.A.SIP[i].Start, e.A.SIP[i].Status = "SIP/2.0 486 x", 486
			}
		}
	}
	otherVia := func(r *BesideRun) {
		r.edit(func(u *capture.UDP) {
			u.Payload = bytes.Replace(u.Payload, []byte("=z9hG4bK2"), []byte("=z9hG4bK3"), 1)
		}, "CANCEL ", "m08-ringing", "=z9hG4bK2")
	}
	for _, tc := range []struct {
		name string
		edit func(r *BesideRun, c call)
		want []string // the start of each row
	}{
		{"timeout has no 408 after 3 minutes", func(r *BesideRun, _ call) {
			r.unended(timeout)
			r.stopCall(timeout, "ua-c", 3*time.Minute, cancel, 487)
		}, []string{"m08-sip fail: timeout: ua-c got no final response to INVITE 1, want 408; timeout: ua-c's sipua exited", "m08-delete void: timeout: the bridge capture has no 408"}},
		{"the same, stopped after 10 s", func(r *BesideRun, _ call) {
			r.unended(timeout)
			r.stopCall(timeout, "ua-c", 10*time.Second, cancel, 487)
		}, []string{"m08-sip void: timeout: the driver stopped ua-c at ", "m08-delete void", "m08-gone void"}},
		{"the same, ua-c stopped again after 3 minutes", func(r *BesideRun, _ call) {
			r.unended(timeout)
			r.stopCall(timeout, "ua-d", 10*time.Second, "SIP/2.0 480 x", 480)
			r.Calls[timeout].A.Stopped = r.Calls[timeout].B.Stopped.Add(3 * time.Minute)
		}, []string{"m08-sip void: timeout: the driver stopped ua-d at ", "m08-delete void", "m08-gone void"}},
		{"stopped between its 486 and the delete", func(r *BesideRun, _ call) { r.stopCall(busy, "ua-c", 300*time.Millisecond, cancel, 487) },
			[]string{"m08-sip void: busy: the driver stopped ua-c at ", "m08-delete void", "m08-gone void"}},
		{"a wrong response, stopped after 10 s", func(r *BesideRun, _ call) {
			wrongFinal(r)
			r.stopCall(ringing, "ua-d", 10*time.Second, "SIP/2.0 480 x", 480)
		}, []string{"m08-sip fail: ringing: ua-c got 486 to INVITE 1, want 487; ringing: the driver stopped ua-d at ", "m08-delete void", "m08-gone void"}},
		{"the CANCEL on another transaction, stopped after 10 s", func(r *BesideRun, _ call) {
			otherVia(r)
			r.stopCall(ringing, "ua-d", 10*time.Second, "SIP/2.0 480 x", 480)
		}, []string{"m08-sip fail: ringing: the CANCEL to ua-d has Via ", "m08-delete void", "m08-gone void"}},
		{"a wrong response, the time of the stop not known", func(r *BesideRun, _ call) {
			wrongFinal(r)
			r.Calls[ringing].Unread = []string{"ua-c/stopped: missing or empty"}
		}, []string{"m08-sip void: ringing: ua-c/stopped: missing or empty", "m08-delete void", "m08-gone void"}},
		{"ua-c died before its CANCEL", func(r *BesideRun, _ call) {
			r.unended(ringing)
			r.edit(func(u *capture.UDP) { u.Payload = []byte("x") }, "CANCEL ", "m08-ringing")
			r.stopCall(ringing, "ua-d", 3*time.Minute, "SIP/2.0 480 x", 480)
		}, []string{"m08-sip void: ringing: no CANCEL from ua-c after the 180", "m08-delete void", "m08-gone void"}},
		{"a good call whose callee goes on", func(r *BesideRun, _ call) { r.stopCall(busy, "ua-d", 3*time.Minute, "SIP/2.0 480 x", 480) },
			[]string{"m08-sip void: busy: ua-d's sipua exited with \"1\", want 0; busy: the driver stopped ua-d at ", "m08-delete holds", "m08-gone holds"}},
		{"a stop with no readable time", func(r *BesideRun, _ call) {
			r.Calls = slices.Clone(r.Calls)
			r.Calls[busy].Unread = []string{"ua-c/stopped: missing or empty"}
		}, []string{"m08-sip void: busy: ua-c/stopped: missing or empty", "m08-delete void", "m08-gone void", "m08-others holds"}},
		{"the bystander stopped", func(r *BesideRun, c call) {
			r.Run = stops(r.Run, c.ID, "ua-b", "BYE sip:ua@10.77.0.21 SIP/2.0", 100*time.Second)
			r.B.Stopped = r.A.SIP[3].At.Add(100 * time.Second)
		}, []string{"m08-sip void: the driver stopped ua-b at ", "m08-delete void", "m08-gone holds", "m08-others void: the driver stopped ua-b at "}},
		{"the same, its session gone before", func(r *BesideRun, c call) {
			r.Backend[1].Messages[8].Value = map[string]any{"result": "error", "error-reason": "Unknown call-id"}
			r.Run = stops(r.Run, c.ID, "ua-b", "BYE sip:ua@10.77.0.21 SIP/2.0", 100*time.Second)
			r.B.Stopped = r.A.SIP[3].At.Add(100 * time.Second)
		}, []string{"m08-sip void", "m08-delete void", "m08-gone holds", "m08-others fail: RTPengine did not have the bystander's call at"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, c := m08Run(t)
			r.talking()
			r.Unread = map[string]string{"ua-a/out/recv.wav": "not judged", "ua-b/out/recv.wav": "not judged"}
			if strings.HasSuffix(tc.want[len(tc.want)-1], "holds") {
				r.Unread = nil
			}
			tc.edit(&r, c)
			obs, _ := M08(r)
			got := said(obs)
			for i, want := range tc.want {
				if !strings.HasPrefix(got[i], want) {
					t.Errorf("got %q, want %q", got[i], want)
				}
			}
		})
	}
}

func TestM08Others(t *testing.T) {
	t.Parallel()
	a, _ := ng13Logs(t)
	t0, _, _ := established(a)
	// del adds a delete of call id at relay i's gate, at after t0.
	del := func(r *BesideRun, id string, i int, at time.Duration) {
		relay := r.Topology.Relays[i]
		u := ngDatagram(99999, kamNG, netip.AddrPortFrom(relay.IP, relay.NGPort), "command", "delete", "call-id", id)
		u.At = t0.Add(at)
		r.add(u)
	}
	noBYE := func(r *BesideRun) { r.Run = without(r.Run, "BYE ") }
	for _, tc := range []struct {
		name string
		edit func(r *BesideRun, c call)
		want string // the result of m08-others, or its start
	}{
		{"as it should", func(*BesideRun, call) {}, "m08-others holds"},
		{"a delete of an unknown call", func(r *BesideRun, _ call) { del(r, "x", 0, time.Second) }, "m08-others fail: a delete of call x at"},
		{"one, and a call without its ID", func(r *BesideRun, _ call) {
			del(r, "x", 0, time.Second)
			r.Calls = slices.Clone(r.Calls)
			r.Calls[1].ID = ""
		}, "m08-others void: a delete of call m08-busy at"},
		{"one, and no INVITE of the bystander captured", func(r *BesideRun, _ call) {
			del(r, "x", 0, time.Second)
			r.Run = without(r.Run, "INVITE ")
		}, "m08-others void: the bridge capture: no INVITE of ua-a that starts a call; a delete of call"},
		{"one, and a datagram to the gate that is no NG request", func(r *BesideRun, c call) {
			del(r, "x", 0, time.Second)
			r.add(capture.UDP{At: t0.Add(2 * time.Second), Src: kamNG, Dst: netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort), Payload: []byte("c9 x")})
		}, "m08-others fail: a delete of call x at"},
		{"one at the other relay", func(r *BesideRun, _ call) { del(r, "x", 1, time.Second) }, "m08-others fail: a delete of call x at"},
		{"a delete of the bystander's call before its BYE", func(r *BesideRun, c call) {
			bye, _ := firstSIP(r.Bridge, uaASIP, kamSIP, c.ID, requestOf("BYE"))
			del(r, c.ID, 0, bye.At.Sub(t0)-time.Second)
		}, "m08-others fail: a delete of call"},
		{"a delete of the bystander's call, then a 408 after its planned end", func(r *BesideRun, c call) {
			r.Run = silentCallee(r.Run, c)
			r.A.SIP[1].At = t0.Add(m08Length + 5*time.Second)
			r.Bridge[len(r.Bridge)-1].At = r.A.SIP[1].At
			del(r, c.ID, 0, 30*time.Second)
		}, "m08-others fail: a delete of call"},
		{"the bystander's session gone", func(r *BesideRun, _ call) {
			r.Backend[1].Messages[8].Value = map[string]any{"result": "error", "error-reason": "Unknown call-id"}
		}, "m08-others fail: RTPengine did not have the bystander's call at"},
		{"the bystander queried first", func(r *BesideRun, _ call) { r.Backend[0].Messages[8].At = t0.Add(81 * time.Second) },
			"m08-others void: no query after the other calls' last request found the bystander's call"},
		{"the bystander's query unanswered", func(r *BesideRun, _ call) { r.Backend[1].Messages = r.Backend[1].Messages[:8] },
			"m08-others void: no query after the other calls' last request found the bystander's call"},
		{"no backend capture", func(r *BesideRun, _ call) { r.Backend, r.BackendErr = nil, errors.New("cut") },
			"m08-others void: the capture of the gate's connection to RTPengine: cut"},
		{"the bystander queried again after its BYE", func(r *BesideRun, c call) {
			r.backend(t0.Add(5*time.Minute), "query", c.ID, "error", "Unknown call-id")
		}, "m08-others holds"},
		{"only the bystander's queries at RTPengine", func(r *BesideRun, c call) {
			r.Backend[0].Messages = slices.DeleteFunc(r.Backend[0].Messages, func(m ngstream.Message) bool { return ngString(m, "call-id") != c.ID })
		}, "m08-others void: no query after the other calls' last request found the bystander's call"},
		{"no BYE in ua-a's sip.log", func(r *BesideRun, _ call) { r.A.SIP = r.A.SIP[:len(r.A.SIP)-1] }, "m08-others holds"},
		{"no BYE captured", func(r *BesideRun, _ call) { noBYE(r) }, "m08-others void: the bridge capture has no BYE from ua-a"},
		{"no BYE at all", func(r *BesideRun, _ call) { noBYE(r); r.A.SIP = r.A.SIP[:len(r.A.SIP)-1] }, "m08-others void: it is not known when ua-a sent its BYE"},
		{"a delete of an unknown call, no BYE at all", func(r *BesideRun, _ call) {
			del(r, "x", 0, time.Second)
			noBYE(r)
			r.A.SIP = r.A.SIP[:len(r.A.SIP)-1]
		}, "m08-others fail: a delete of call x at 04:00:01.050; it is not known when"},
		{"the same, but the run lacks the early call", func(r *BesideRun, _ call) { del(r, "x", 0, time.Second); r.Calls = r.Calls[:3] },
			"m08-others void: a delete of call "},
		{"the session gone, a backend capture cut later", func(r *BesideRun, _ call) {
			r.Backend[1].Messages[8].Value = map[string]any{"result": "error", "error-reason": "Unknown call-id"}
			r.BackendErr = errors.New("cut")
		}, "m08-others fail: RTPengine did not have the bystander's call at 04:01:23.050; the capture of"},
		{"the bystander refused", func(r *BesideRun, _ call) { r.A.SIP[3].Status = 503 }, "m08-others fail: ua-a got 503 to its INVITE"},
		{"ua-b ended the bystander's call", func(r *BesideRun, _ call) {
			r.A.SIP = slices.Insert(r.A.SIP, len(r.A.SIP)-1, SIPLine{At: t0.Add(time.Minute), Start: "BYE", CSeq: 1, Method: "BYE"})
		}, `m08-others fail: ua-a: "BYE" (1 BYE) came first`},
		{"the bystander's call ended early", func(r *BesideRun, _ call) {
			r.Run = byeAfter(r.Run, time.Minute)
			r.A.SIP, r.Unread = nil, map[string]string{"ua-a/out/sip.log": "missing or empty"}
		}, "m08-others fail: in the bridge capture, the BYE at"},
		{"the same, by its sip.log alone", func(r *BesideRun, _ call) { r.A.SIP[len(r.A.SIP)-1].At = t0.Add(m08Length - time.Second) },
			"m08-others fail: ua-a: the BYE at"},
		{"the bystander not heard for a second", func(r *BesideRun, _ call) {
			r.B.In = slices.DeleteFunc(r.B.In, func(p Packet) bool { return p.At.After(t0.Add(20*time.Second)) && p.At.Before(t0.Add(21*time.Second)) })
		}, "m08-others fail: ua-a/relay-1/ua-b: no packet for"},
		{"RTPengine's clock an hour ahead, and not known", func(r *BesideRun, _ call) { r.relayAhead(time.Hour) }, "m08-others holds"},
		{"the same, the bystander's session gone", func(r *BesideRun, _ call) {
			r.Backend[1].Messages[8].Value = map[string]any{"result": "error", "error-reason": "Unknown call-id"}
			r.relayAhead(time.Hour)
		}, "m08-others fail: RTPengine did not have the bystander's call at"},
		{"the same after a delete", func(r *BesideRun, c call) {
			q := slices.IndexFunc(r.Backend[0].Messages, func(m ngstream.Message) bool { return ngString(m, "call-id") == c.ID })
			r.Backend[1].Messages[q].Value = map[string]any{"result": "error", "error-reason": "Unknown call-id"}
			r.backend(t0.Add(70*time.Second), "delete", c.ID, "ok", "")
			r.relayAhead(time.Hour)
		}, "m08-others void: no query after the other calls' last request found the bystander's call; clock/probe-worker-a.txt: "},
		{"the same, the clock an hour behind", func(r *BesideRun, c call) {
			q := slices.IndexFunc(r.Backend[0].Messages, func(m ngstream.Message) bool { return ngString(m, "call-id") == c.ID })
			r.Backend[1].Messages[q].Value = map[string]any{"result": "error", "error-reason": "Unknown call-id"}
			r.backend(t0.Add(70*time.Second), "delete", c.ID, "ok", "")
			r.relayAhead(-time.Hour)
		}, "m08-others void: no query after the other calls' last request found the bystander's call; clock/probe-worker-a.txt: "},
		{"the same after a delete, and the clock known", func(r *BesideRun, c call) {
			q := slices.IndexFunc(r.Backend[0].Messages, func(m ngstream.Message) bool { return ngString(m, "call-id") == c.ID })
			r.Backend[1].Messages[q].Value = map[string]any{"result": "error", "error-reason": "Unknown call-id"}
			r.backend(t0.Add(70*time.Second), "delete", c.ID, "ok", "")
		}, "m08-others fail: RTPengine did not have the bystander's call at"},
		{"no RelayEpoch at the end", func(r *BesideRun, _ call) { r.Epochs = nil }, "m08-others fail: no RelayEpoch has"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, c := m08Run(t)
			r.talking()
			// To judge the tones in each row takes minutes with -race.
			if tc.want != "m08-others holds" {
				r.Unread = map[string]string{"ua-a/out/recv.wav": "not judged", "ua-b/out/recv.wav": "not judged"}
			}
			tc.edit(&r, c)
			obs, _ := M08(r)
			if got := said(obs); len(got) != 4 || !strings.HasPrefix(got[3], tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
