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
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	m14Up    = "SIP/2.0/UDP a;branch=z9hG4bKup"
	m14Down  = "SIP/2.0/UDP k;branch=z9hG4bKdown"
	m14Up2   = m14Up + "2"
	m14Down2 = m14Down + "2"
)

// pendingDelete adds the delete that Kamailio sends relay for the failed call
// m14 at at, which the gate and RTPengine accept.
func (r *BesideRun) pendingDelete(at time.Time, relay topology.Relay) {
	id := requestPrefix("m14", 1) + fmt.Sprintf("%d-d", relay.SetID)
	u := ngDatagram(0, kamNG, netip.AddrPortFrom(relay.IP, relay.NGPort), "command", "delete", "call-id", "m14", "from-tag", "f", "dra-request-id", id)
	u.At = at
	r.add(u)
	r.backend(at.Add(time.Millisecond), "delete", "m14", "ok", "")
	r.Journals[relay.Name] = append(r.Journals[relay.Name], journal.Record{Kind: journal.Reply, ID: id, Result: "ok"})
}

// m14Run returns a run of M14's variant name that holds, with the call m14
// from ua-c to ua-d 10 s after the bystander's answer.
func m14Run(t *testing.T, name string) BesideRun {
	t.Helper()
	r, c := bystander(t)
	t0, _, _ := established(r.A.SIP)
	start := t0.Add(10 * time.Second)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	kam, a := r.kamailio("ua-c")
	_, b := r.kamailio("ua-d")
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	e := BesideCall{Name: name, ID: "m14", A: UA{Name: "ua-c", Exit: "0"}, B: UA{Name: "ua-d", Exit: "0"}}
	var js []journal.Record
	ng := func(ms int, cmd, id string, kv ...string) {
		req := ngDatagram(ms, kamNG, gate, append([]string{"command", cmd, "call-id", "m14", "from-tag", "f", "to-tag", "t", "dra-request-id", id}, kv...)...)
		req.At = at(ms)
		reply := ngDatagram(ms, gate, kamNG, "result", "ok")
		reply.At = at(ms + 1)
		if m14Variants[name].held && cmd == "offer" {
			reply.At = at(ms + 750)
			req.At = at(ms + 1)
			r.Gate = append(r.Gate, req)
			req.At = at(ms)
			r.backend(at(ms+741), "offer", "m14", "ok", "")
		} else {
			r.backend(at(ms), cmd, "m14", "ok", "")
		}
		r.add(req)
		r.add(reply)
		js = append(js, journal.Record{Kind: journal.Request, ID: id}, journal.Record{Kind: journal.Reply, ID: id, Result: "ok"})
	}
	const uri = " sip:ua-b@10.77.0.24 SIP/2.0"
	final := func(ms int, cseq uint32, status int, via string) {
		s := fmt.Sprintf("SIP/2.0 %d x", status)
		r.sip(at(ms), kam, a, s, "m14", fmt.Sprintf("%d INVITE", cseq), via)
		r.sip(at(ms+2), a, kam, "ACK"+uri, "m14", fmt.Sprintf("%d ACK", cseq), via)
		e.A.SIP = append(e.A.SIP, SIPLine{At: at(ms), Start: s, Status: status, CSeq: cseq, Method: "INVITE"},
			SIPLine{At: at(ms + 2), Sent: true, Start: "ACK" + uri, CSeq: cseq, Method: "ACK"})
	}
	// callee is what ua-d does at ms: the INVITE cseq comes, and status goes
	// at done.
	callee := func(ms, done int, cseq uint32, status int, via string) {
		s, method := fmt.Sprintf("SIP/2.0 %d x", status), fmt.Sprintf("%d INVITE", cseq)
		r.sip(at(ms), kam, b, "INVITE"+uri, "m14", method, via)
		r.sip(at(done), b, kam, s, "m14", method, via)
		e.B.SIP = append(e.B.SIP, SIPLine{At: at(ms), Start: "INVITE" + uri, CSeq: cseq, Method: "INVITE"},
			SIPLine{At: at(done), Sent: true, Start: s, Status: status, CSeq: cseq, Method: "INVITE"})
	}
	prefix := requestPrefix("m14", 1)
	r.sip(at(0), a, kam, "INVITE"+uri, "m14", "1 INVITE", m14Up)
	ng(2, "offer", prefix+"1-o", "sdp", "v=o")
	if name == "retransmit" {
		r.sip(at(500), a, kam, "INVITE"+uri, "m14", "1 INVITE", m14Up)
	}
	if name == "cancel-in-offer" {
		r.sip(at(200), a, kam, "CANCEL"+uri, "m14", "1 CANCEL", m14Up)
	}
	switch name {
	case "cancel-in-offer":
		callee(760, 790, 1, 487, m14Down)
		r.sip(at(780), kam, b, "CANCEL"+uri, "m14", "1 CANCEL", m14Down)
		final(800, 1, 487, m14Up)
	case "crossing-cancel-first":
		r.sip(at(900), a, kam, "CANCEL"+uri, "m14", "1 CANCEL", m14Up)
		r.sip(at(901), kam, b, "CANCEL"+uri, "m14", "1 CANCEL", m14Down)
	}
	if name != "cancel-in-offer" {
		callee(760, 1000, 1, 200, m14Down)
		ng(1001, "answer", prefix+"1-t-a", "sdp", "v=a")
		final(1003, 1, 200, m14Up)
	}
	if name == "crossing-200-first" {
		r.sip(at(1004), a, kam, "CANCEL"+uri, "m14", "1 CANCEL", m14Up)
	}
	if name == "reinvite-cancel" {
		re := requestPrefix("m14", 2)
		r.sip(at(5000), a, kam, "INVITE"+uri, "m14", "2 INVITE", m14Up2)
		ng(5001, "offer", re+"c-ro", "sdp", "v=hold")
		callee(5003, 5502, 2, 487, m14Down2)
		r.sip(at(5500), a, kam, "CANCEL"+uri, "m14", "2 CANCEL", m14Up2)
		r.sip(at(5501), kam, b, "CANCEL"+uri, "m14", "2 CANCEL", m14Down2)
		ng(5503, "offer", re+"v1-xo", "sdp", "v=o")
		ng(5505, "answer", re+"v1-xa", "sdp", "v=a")
		final(5507, 2, 487, m14Up2)
	}
	if name != "cancel-in-offer" {
		r.sip(at(15000), a, kam, "BYE"+uri, "m14", "3 BYE", "SIP/2.0/UDP a;branch=z9hG4bKbye")
		ng(15001, "delete", requestPrefix("m14", 3)+"d")
	}
	r.Calls = []BesideCall{e}
	r.Journals = map[string][]journal.Record{c.Relay.Name: js, r.Topology.Relays[1].Name: nil}
	if name == "cancel-in-offer" {
		r.pendingDelete(at(900), c.Relay)
	}
	r.backend(at(20000), "query", c.ID, "ok", "")
	return r
}

func TestM14(t *testing.T) {
	t.Parallel()
	a, _ := ng13Logs(t)
	t0, _, _ := established(a)
	start := t0.Add(10 * time.Second)
	// at changes r's datagram that m14Run put ms after the call's start.
	at := func(r *BesideRun, ms int, change func(u *capture.UDP)) {
		i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
			return u.At.Equal(start.Add(time.Duration(ms)*time.Millisecond)) && strings.Contains(string(u.Payload), "m14")
		})
		change(&r.Bridge[i])
	}
	drop := func(u *capture.UDP) { u.Payload = nil }
	later := func(d time.Duration) func(*capture.UDP) { return func(u *capture.UDP) { u.At = u.At.Add(d) } }
	replace := func(from, to string) func(*capture.UDP) {
		return func(u *capture.UDP) { u.Payload = []byte(strings.Replace(string(u.Payload), from, to, 1)) }
	}
	other := func(r *BesideRun) netip.AddrPort {
		return netip.AddrPortFrom(r.Topology.Relays[1].IP, r.Topology.Relays[1].NGPort)
	}
	twoINVITEs := func(r *BesideRun) {
		r.sip(start.Add(770*time.Millisecond), kamSIP, netip.MustParseAddrPort("10.77.0.24:5060"), "INVITE sip:ua-b@10.77.0.24 SIP/2.0", "m14", "1 INVITE", m14Down2)
	}
	// offer is another offer of the first INVITE, to gate under cookie c<ms>.
	offer := func(r *BesideRun, ms int, gate netip.AddrPort) {
		u := ngDatagram(ms, kamNG, gate, "command", "offer", "call-id", "m14", "dra-request-id", requestPrefix("m14", 1)+"1-o")
		u.At = start.Add(time.Duration(ms) * time.Millisecond)
		r.add(u)
	}
	// failed makes Kamailio give the caller status in place of the 200, ms
	// after the call's start, and then delete the call.
	failed := func(r *BesideRun, ms, status int) {
		at(r, 1001, func(u *capture.UDP) { u.Dst = kamNG })
		at(r, 1003, func(u *capture.UDP) {
			replace("200", fmt.Sprint(status))(u)
			u.At = start.Add(time.Duration(ms) * time.Millisecond)
		})
		at(r, 15000, drop)
		at(r, 15001, func(u *capture.UDP) { u.Dst = kamNG })
		r.pendingDelete(start.Add(time.Duration(ms+100)*time.Millisecond), r.Topology.Relays[0])
		r.Calls[0].A.SIP[0].Status = status
	}
	// silent has the callee send no 200, so the caller gets status.
	silent := func(r *BesideRun, ms, status int) {
		at(r, 1000, drop)
		r.Calls[0].B.SIP = r.Calls[0].B.SIP[:1]
		failed(r, ms, status)
	}
	// answers makes RTPengine answer the first offer at engine and the gate
	// reply at gate, both counted from it.
	answers := func(r *BesideRun, engine, gate time.Duration) {
		reply := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return u.At.Equal(start.Add(752 * time.Millisecond)) })
		r.Backend[1].Messages[0].At, r.Bridge[reply].At = start.Add(engine), start.Add(gate)
	}
	// refused has no reply of the gate in 5 s, so Kamailio gives the caller
	// 503 and the callee nothing.
	refused := func(r *BesideRun) {
		answers(r, 742*time.Millisecond, 6*time.Second)
		at(r, 760, drop)
		silent(r, 5000, 503)
		r.Calls[0].B.SIP = nil
	}
	// late has the gate hold the first offer 6 s.
	late := func(r *BesideRun) {
		refused(r)
		r.Backend[0].Messages[0].At, r.Backend[1].Messages[0].At = start.Add(5990*time.Millisecond), start.Add(5991*time.Millisecond)
	}
	// unaccepted leaves nothing of the call at RTPengine and in the journal.
	unaccepted := func(r *BesideRun) {
		for i, d := range r.Backend {
			r.Backend[i].Messages = slices.DeleteFunc(slices.Clone(d.Messages), func(m ngstream.Message) bool { return ngString(m, "call-id") == "m14" })
		}
		r.Journals[r.Topology.Relays[0].Name] = nil
	}
	// stuck never ends the hold, so the gate reads nothing of the call.
	stuck := func(r *BesideRun) {
		unaccepted(r)
		r.edit(drop, "result", "c2 ")
	}
	otherTag := replace("8:from-tag1:f", "8:from-tag1:x")
	noReply := func(r *BesideRun) { r.edit(drop, "result", "c2 ") }
	// sent adds the gate's reply to the capture on its host.
	sent := func(r *BesideRun) {
		u := ngDatagram(2, r.Gate[0].Dst, kamNG, "result", "ok")
		u.At = start.Add(750 * time.Millisecond)
		r.Gate = append(r.Gate, u)
	}
	// pinged has the gate answer a ping that came s seconds after the offer.
	pinged := func(r *BesideRun, s int) {
		gate, came := r.Gate[0].Dst, start.Add(time.Duration(s)*time.Second)
		ping, pong := ngDatagram(9000, kamNG, gate, "command", "ping"), ngDatagram(9000, gate, kamNG, "result", "pong")
		ping.At, pong.At = came, came.Add(time.Millisecond)
		r.Gate = append(r.Gate, ping, pong)
		slices.SortStableFunc(r.Gate, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	}
	// restore puts result in the journal as the relay's reply to the answer
	// of the restore, or no reply if result is empty.
	restore := func(r *BesideRun, result string) {
		js := r.Journals[r.Topology.Relays[0].Name]
		i := slices.IndexFunc(js, func(j journal.Record) bool { return j.Kind == journal.Reply && strings.HasSuffix(j.ID, "-xa") })
		js[i].Result = result
		if result == "" {
			r.Journals[r.Topology.Relays[0].Name] = slices.Delete(js, i, i+1)
		}
	}
	noACK := func(r *BesideRun) {
		at(r, 15000, drop)
		at(r, 1005, drop)
	}
	noACKSent := func(r *BesideRun) { noACK(r); r.Calls[0].A.SIP = r.Calls[0].A.SIP[:1] }
	bye := SIPLine{Sent: true, Start: "BYE sip:ua-b@10.77.0.24 SIP/2.0", CSeq: 3, Method: "BYE"}
	const holds = "m14-placed holds, m14-sip holds, m14-ng holds"
	const noCall = "m14-precondition void"
	const void = "m14-placed void, m14-sip void, m14-ng void"
	for _, tc := range []struct {
		name, variant string
		edit          func(r *BesideRun)
		want          string
	}{
		{"as it should", "retransmit", func(*BesideRun) {}, holds},
		{"as it should", "cancel-in-offer", func(*BesideRun) {}, holds},
		{"as it should", "crossing-cancel-first", func(*BesideRun) {}, holds},
		{"as it should", "crossing-200-first", func(*BesideRun) {}, holds},
		{"as it should", "reinvite-cancel", func(*BesideRun) {}, holds},

		{"another variant's call", "retransmit", func(r *BesideRun) { r.Calls[0].Name = "crossing-200-first" }, noCall},
		{"two calls", "retransmit", func(r *BesideRun) { r.Calls = append(r.Calls, r.Calls[0]) }, noCall},
		{"no INVITE at the callee", "retransmit", func(r *BesideRun) { at(r, 760, drop) },
			"m14-placed fail, m14-sip holds, m14-ng holds"},
		{"the same, a gate capture not whole", "retransmit", func(r *BesideRun) { at(r, 760, drop); r.GateErr = errors.New("cut") },
			"m14-placed fail, m14-sip void, m14-ng void"},
		{"an offer not journaled, a frame cut short", "retransmit", func(r *BesideRun) { r.Journals[r.Topology.Relays[0].Name] = nil; cut(r) },
			"m14-placed fail, m14-sip void, m14-ng void"},
		{"the same, an NG request that cannot be read", "retransmit", func(r *BesideRun) {
			at(r, 760, drop)
			u := r.Gate[0]
			u.Src, u.Payload = kamNG, []byte("c77 d7:command5:offer7:call-id3:m14")
			r.add(u)
		}, "m14-placed void, m14-sip holds, m14-ng void"},
		{"no INVITE from the caller", "retransmit", func(r *BesideRun) { at(r, 0, drop); at(r, 500, drop) }, void},
		{"nothing of the call but its sip.log", "retransmit", func(r *BesideRun) {
			r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool { return strings.Contains(string(u.Payload), "m14") })
		}, void},
		{"no copy in the hold", "retransmit", func(r *BesideRun) { at(r, 500, later(300*time.Millisecond)) }, void},
		// The gate had sent RTPengine the offer, 740 ms after it came.
		{"a copy between the hold and the reply", "retransmit", func(r *BesideRun) { at(r, 500, later(245*time.Millisecond)) }, void},
		{"a reply after 1.2 s", "retransmit", func(r *BesideRun) { answers(r, 1190*time.Millisecond, 1200*time.Millisecond) }, void},
		{"the same, RTPengine's in time", "retransmit", func(r *BesideRun) { answers(r, 742*time.Millisecond, 1200*time.Millisecond) }, holds},
		{"a hold of 6 s", "retransmit", late, void},
		{"the same, a gate capture not whole", "retransmit", func(r *BesideRun) { late(r); r.Gate, r.GateErr = nil, errors.New("cut") }, void},
		{"the same, not journaled", "retransmit", func(r *BesideRun) {
			late(r)
			r.Journals[r.Topology.Relays[0].Name] = r.Journals[r.Topology.Relays[0].Name][4:]
		}, void},
		{"the same, no reply", "retransmit", func(r *BesideRun) { late(r); noReply(r) }, void},
		{"the same, a frame cut short", "retransmit", func(r *BesideRun) { late(r); noReply(r); cut(r) }, void},
		{"the same, no capture at the gate", "retransmit", func(r *BesideRun) { late(r); noReply(r); cut(r); r.Gate, r.GateErr = nil, errors.New("cut") }, void},
		// The gate had RTPengine's answer after 742 ms.
		{"a reply after 6 s", "retransmit", refused, "m14-placed fail, m14-sip fail, m14-ng holds"},
		{"no reply", "retransmit", func(r *BesideRun) { refused(r); noReply(r) }, "m14-placed fail, m14-sip fail, m14-ng holds"},
		{"no reply, nor RTPengine's", "retransmit", func(r *BesideRun) { refused(r); noReply(r); r.Backend[1].Messages[0].Cookie = "x" }, void},
		{"nothing sent on after the hold", "retransmit", func(r *BesideRun) { stuck(r); refused(r); pinged(r, 2) },
			"m14-placed fail, m14-sip fail, m14-ng holds"},
		{"the same, the gate's reply lost on the bridge", "retransmit", func(r *BesideRun) { stuck(r); refused(r); pinged(r, 2); sent(r) }, void},
		{"the same, a gate capture not whole", "retransmit", func(r *BesideRun) { stuck(r); refused(r); pinged(r, 2); r.GateErr = errors.New("cut") }, void},
		{"a ping answered only before the hold", "retransmit", func(r *BesideRun) { stuck(r); refused(r); pinged(r, -2) }, void},
		{"nothing sent on after the hold", "cancel-in-offer", func(r *BesideRun) {
			stuck(r)
			at(r, 760, drop)
			at(r, 780, drop)
			at(r, 790, drop)
			pinged(r, 2)
		}, "m14-placed fail, m14-sip fail, m14-ng fail"},
		{"a hold that never ended", "retransmit", func(r *BesideRun) { refused(r); stuck(r) }, void},
		{"the same", "cancel-in-offer", func(r *BesideRun) { stuck(r); at(r, 760, drop); at(r, 780, drop); at(r, 790, drop) }, void},
		{"the same, a delete of another from-tag", "retransmit", func(r *BesideRun) { refused(r); stuck(r); at(r, 5100, otherTag) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"the same, no delete", "retransmit", func(r *BesideRun) { refused(r); stuck(r); at(r, 5100, func(u *capture.UDP) { u.Dst = kamNG }) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"a hold of 6 s, a delete that the gate did not accept", "retransmit", func(r *BesideRun) {
			late(r)
			r.Journals[r.Topology.Relays[0].Name] = r.Journals[r.Topology.Relays[0].Name][:4]
		}, "m14-placed void, m14-sip void, m14-ng fail"},
		{"the same, no delete at RTPengine", "retransmit", func(r *BesideRun) {
			late(r)
			for i := range r.Backend {
				r.Backend[i].Messages = r.Backend[i].Messages[:1]
			}
			r.Journals[r.Topology.Relays[0].Name] = r.Journals[r.Topology.Relays[0].Name][:4]
		}, "m14-placed void, m14-sip void, m14-ng fail"},
		{"an offer lost by the gate, a delete that it did not journal", "retransmit", func(r *BesideRun) {
			refused(r)
			stuck(r)
			r.backend(start.Add(5101*time.Millisecond), "delete", "m14", "ok", "")
		}, "m14-placed void, m14-sip void, m14-ng fail"},
		{"an offer that the gate refused, and no delete accepted", "retransmit", func(r *BesideRun) {
			refused(r)
			r.edit(func(u *capture.UDP) { u.At = start.Add(752 * time.Millisecond) }, "result", "c2 ")
			unaccepted(r)
		}, "m14-placed fail, m14-sip fail, m14-ng fail"},
		{"no 200 of the callee, and no delete accepted", "crossing-cancel-first", func(r *BesideRun) { silent(r, 30760, 408); unaccepted(r) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"a reply lost on its way", "retransmit", func(r *BesideRun) { refused(r); noReply(r); sent(r) }, void},
		{"the same, a frame cut short", "retransmit", func(r *BesideRun) { refused(r); noReply(r); sent(r); cut(r) },
			"m14-placed void, m14-sip fail, m14-ng void"},
		{"the same, nor RTPengine's reply", "retransmit", func(r *BesideRun) {
			refused(r)
			noReply(r)
			sent(r)
			cut(r)
			r.Backend[1].Messages[0].Cookie = "x"
		}, "m14-placed void, m14-sip fail, m14-ng void"},
		// RTPengine took the rest of the 750 ms.
		{"a hold of 0.6 s", "retransmit", func(r *BesideRun) { r.Backend[0].Messages[0].At = start.Add(603 * time.Millisecond) }, void},
		{"the same, no reply", "retransmit", func(r *BesideRun) {
			refused(r)
			noReply(r)
			r.Backend[0].Messages[0].At = start.Add(603 * time.Millisecond)
		}, void},
		{"no offer at the gate", "retransmit", func(r *BesideRun) { r.Gate = nil }, void},
		{"a gate capture not whole", "retransmit", func(r *BesideRun) { r.GateErr = errors.New("gate.pcap ends inside a record") }, void},
		{"no request to RTPengine", "retransmit", func(r *BesideRun) { r.Backend[0].Messages[0].Value["call-id"] = "x" }, void},
		{"the CANCEL before the offer", "cancel-in-offer", func(r *BesideRun) { at(r, 200, later(-199*time.Millisecond)) }, void},
		{"the same, no final response", "cancel-in-offer", func(r *BesideRun) {
			at(r, 200, later(-199*time.Millisecond))
			at(r, 800, drop)
			r.Calls[0].A.SIP = nil
		}, void},
		{"the 200 first", "crossing-cancel-first", func(r *BesideRun) { at(r, 900, later(200*time.Millisecond)) }, void},
		{"the CANCEL first", "crossing-200-first", func(r *BesideRun) { at(r, 1004, later(-10*time.Millisecond)) }, void},
		{"no CANCEL of the re-INVITE", "reinvite-cancel", func(r *BesideRun) { at(r, 5500, drop) }, void},
		{"the call on the other relay", "retransmit", func(r *BesideRun) { at(r, 2, func(u *capture.UDP) { u.Dst = other(r) }) }, void},
		{"a frame cut short", "retransmit", cut, "m14-placed void, m14-sip void, m14-ng void"},

		{"the INVITE sent to the callee again", "retransmit", func(r *BesideRun) {
			r.sip(start.Add(900*time.Millisecond), kamSIP, netip.MustParseAddrPort("10.77.0.24:5060"), "INVITE sip:ua-b@10.77.0.24 SIP/2.0", "m14", "1 INVITE", m14Down)
		}, holds},
		{"a second offer to the relay", "retransmit", func(r *BesideRun) {
			offer(r, 501, netip.AddrPortFrom(r.Topology.Relays[0].IP, r.Topology.Relays[0].NGPort))
		},
			"m14-placed fail, m14-sip holds, m14-ng holds"},
		{"a second offer to the other relay", "retransmit", func(r *BesideRun) { offer(r, 501, other(r)) },
			"m14-placed fail, m14-sip holds, m14-ng void"},
		{"the offer journaled twice", "retransmit", func(r *BesideRun) {
			r.Journals[r.Topology.Relays[1].Name] = r.Journals[r.Topology.Relays[0].Name][:1]
		}, "m14-placed fail, m14-sip holds, m14-ng holds"},
		{"two INVITEs at the callee", "retransmit", twoINVITEs, "m14-placed fail, m14-sip holds, m14-ng holds"},
		// What is wrong with any call fails, whatever else is missing.
		{"two INVITEs at the callee, no copy in the hold", "retransmit", func(r *BesideRun) { twoINVITEs(r); at(r, 500, later(300*time.Millisecond)) },
			"m14-placed fail, m14-sip void, m14-ng void"},
		{"two INVITEs at the callee, a frame cut short", "retransmit", func(r *BesideRun) { twoINVITEs(r); cut(r) },
			"m14-placed fail, m14-sip void, m14-ng void"},
		{"a 486, a gate capture not whole", "retransmit", func(r *BesideRun) { failed(r, 1003, 486); r.GateErr = errors.New("cut") },
			"m14-placed void, m14-sip fail, m14-ng void"},
		{"a 486, no offer at the gate", "retransmit", func(r *BesideRun) { failed(r, 1003, 486); r.Gate = nil },
			"m14-placed void, m14-sip fail, m14-ng void"},
		{"a 486, no copy in the hold", "retransmit", func(r *BesideRun) { failed(r, 1003, 486); at(r, 500, later(300*time.Millisecond)) }, void},
		{"a delete before the BYE, no copy in the hold", "retransmit", func(r *BesideRun) {
			at(r, 15001, later(-10*time.Second))
			at(r, 500, later(300*time.Millisecond))
		}, "m14-placed void, m14-sip void, m14-ng fail"},
		{"a delete before the BYE, a frame cut short", "crossing-cancel-first", func(r *BesideRun) { at(r, 15001, later(-10*time.Second)); cut(r) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"no journals", "retransmit", func(r *BesideRun) { r.Journals = nil }, "m14-placed void, m14-sip holds, m14-ng void"},
		{"no delete after the BYE, a frame cut short", "retransmit", func(r *BesideRun) { at(r, 15001, func(u *capture.UDP) { u.Dst = kamNG }); cut(r) },
			"m14-placed void, m14-sip void, m14-ng void"},

		{"no sip.log of the caller", "reinvite-cancel", func(r *BesideRun) { r.Calls[0].A.SIP = nil }, holds},
		{"a 486", "retransmit", func(r *BesideRun) { failed(r, 1003, 486) }, "m14-placed holds, m14-sip fail, m14-ng holds"},
		{"the first INVITE refused", "reinvite-cancel", func(r *BesideRun) { failed(r, 1003, 487) },
			"m14-placed holds, m14-sip fail, m14-ng holds"},
		{"the CANCEL on another branch", "crossing-cancel-first", func(r *BesideRun) { at(r, 901, replace("down", "x")) },
			"m14-placed holds, m14-sip fail, m14-ng holds"},
		{"the re-INVITE's CANCEL on the INVITE's branch", "reinvite-cancel", func(r *BesideRun) { at(r, 5501, replace("down2", "down")) },
			"m14-placed holds, m14-sip fail, m14-ng holds"},
		{"a CANCEL after the 200 at the callee", "crossing-200-first", func(r *BesideRun) {
			r.sip(start.Add(1005*time.Millisecond), kamSIP, netip.MustParseAddrPort("10.77.0.24:5060"), "CANCEL sip:ua-b@10.77.0.24 SIP/2.0", "m14", "1 CANCEL", m14Down)
		}, "m14-placed holds, m14-sip fail, m14-ng holds"},
		{"a CANCEL of the first INVITE too", "reinvite-cancel", func(r *BesideRun) {
			r.sip(start.Add(5502*time.Millisecond), kamSIP, netip.MustParseAddrPort("10.77.0.24:5060"), "CANCEL sip:ua-b@10.77.0.24 SIP/2.0", "m14", "1 CANCEL", m14Down)
		}, "m14-placed holds, m14-sip fail, m14-ng holds"},

		{"no pending delete", "cancel-in-offer", func(r *BesideRun) { at(r, 900, func(u *capture.UDP) { u.Dst = kamNG }) },
			"m14-placed holds, m14-sip holds, m14-ng fail"},
		{"a delete before the BYE", "crossing-cancel-first", func(r *BesideRun) { at(r, 15001, later(-10*time.Second)) },
			"m14-placed holds, m14-sip holds, m14-ng fail"},
		{"a delete without a BYE", "retransmit", func(r *BesideRun) { at(r, 15000, drop) }, "m14-placed holds, m14-sip holds, m14-ng fail"},
		{"the same, a frame cut short", "retransmit", func(r *BesideRun) { at(r, 15000, drop); cut(r) }, "m14-placed void, m14-sip void, m14-ng fail"},
		{"the same, a BYE in the caller's sip.log", "retransmit", func(r *BesideRun) {
			at(r, 15000, drop)
			cut(r)
			r.Calls[0].A.SIP = append(r.Calls[0].A.SIP, bye)
		}, void},
		{"the same, a BYE that the callee got", "retransmit", func(r *BesideRun) {
			at(r, 15000, drop)
			cut(r)
			got := bye
			got.Sent = false
			r.Calls[0].B.SIP = append(r.Calls[0].B.SIP, got)
		}, "m14-placed void, m14-sip void, m14-ng fail"},
		{"the same, the callee stopped", "retransmit", func(r *BesideRun) { at(r, 15000, drop); cut(r); r.Calls[0].B.Exit = "" }, void},
		{"the same, lines missing in a sip.log", "retransmit", func(r *BesideRun) { at(r, 15000, drop); cut(r); r.Calls[0].B.SIP[0].Missing = 1 }, void},
		{"the same, a sip.log not read", "retransmit", func(r *BesideRun) { at(r, 15000, drop); cut(r); r.Calls[0].Unread = []string{"sip.log: cut"} }, void},
		{"the same, no sip.log of the callee", "retransmit", func(r *BesideRun) { at(r, 15000, drop); cut(r); r.Calls[0].B.SIP = nil }, void},
		{"a delete of one branch without a BYE", "retransmit", func(r *BesideRun) {
			at(r, 15000, drop)
			at(r, 15001, replace("d7:command", "d10:via-branch1:b7:command"))
		}, "m14-placed holds, m14-sip holds, m14-ng void"},
		{"a delete 14 s after the 200, without a BYE or an ACK", "retransmit", noACKSent, "m14-placed holds, m14-sip holds, m14-ng fail"},
		{"the same after a minute", "retransmit", func(r *BesideRun) { noACKSent(r); at(r, 15001, later(46*time.Second)) },
			"m14-placed holds, m14-sip holds, m14-ng void"},
		{"the same, the ACK of a later INVITE", "retransmit", func(r *BesideRun) {
			at(r, 15000, drop)
			at(r, 1005, replace("1 ACK", "2 ACK"))
			at(r, 15001, later(46*time.Second))
		}, "m14-placed holds, m14-sip holds, m14-ng void"},
		{"the same, the ACK in the caller's sip.log", "retransmit", func(r *BesideRun) { noACK(r); at(r, 15001, later(46*time.Second)) },
			"m14-placed holds, m14-sip holds, m14-ng void"},
		{"the same, a frame cut short", "retransmit", func(r *BesideRun) { noACK(r); at(r, 15001, later(46*time.Second)); cut(r) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"a delete after a minute without a BYE", "retransmit", func(r *BesideRun) { at(r, 15000, drop); at(r, 15001, later(46*time.Second)) },
			"m14-placed holds, m14-sip holds, m14-ng fail"},
		{"the callee's BYE before the caller's", "retransmit", func(r *BesideRun) {
			r.sip(start.Add(14990*time.Millisecond), netip.MustParseAddrPort("10.77.0.24:5060"), kamSIP, "BYE sip:ua-c@10.77.0.10 SIP/2.0", "m14", "1 BYE", m14Down2)
			at(r, 15001, later(-6*time.Millisecond))
		}, holds},
		{"neither a BYE nor a delete", "retransmit", func(r *BesideRun) { at(r, 15000, drop); at(r, 15001, func(u *capture.UDP) { u.Dst = kamNG }) },
			"m14-placed holds, m14-sip holds, m14-ng void"},
		{"the callee's BYE", "retransmit", func(r *BesideRun) {
			at(r, 15000, func(u *capture.UDP) { u.Src = netip.MustParseAddrPort("10.77.0.24:5060") })
		}, "m14-placed holds, m14-sip holds, m14-ng void"},
		{"no restore", "reinvite-cancel", func(r *BesideRun) { at(r, 5503, func(u *capture.UDP) { u.Dst = kamNG }) },
			"m14-placed holds, m14-sip holds, m14-ng fail"},
		{"an error reply to the restore", "reinvite-cancel", func(r *BesideRun) { restore(r, "error") },
			"m14-placed holds, m14-sip holds, m14-ng fail"},
		{"the same, a frame cut short", "reinvite-cancel", func(r *BesideRun) { restore(r, "error"); cut(r) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"no reply to the restore", "reinvite-cancel", func(r *BesideRun) { restore(r, ""); r.edit(drop, "result", "c5505 ") },
			"m14-placed holds, m14-sip holds, m14-ng fail"},
		{"the same, a frame cut short", "reinvite-cancel", func(r *BesideRun) { restore(r, ""); r.edit(drop, "result", "c5505 "); cut(r) }, void},
		{"no reply to the restore in the capture, and no journal", "reinvite-cancel", func(r *BesideRun) {
			r.edit(drop, "result", "c5505 ")
			delete(r.Journals, r.Topology.Relays[0].Name)
		}, "m14-placed void, m14-sip holds, m14-ng void"},
		{"a reply to the restore in the capture only", "reinvite-cancel", func(r *BesideRun) { restore(r, "") }, holds},
		{"a delete of another call", "retransmit", func(r *BesideRun) { at(r, 15001, replace("3:m14", "3:x14")) },
			"m14-placed holds, m14-sip holds, m14-ng fail"},

		// A callee that did not do its part.
		{"no 200 of the callee", "retransmit", func(r *BesideRun) { silent(r, 30760, 408) }, void},
		{"the same, a frame cut short", "retransmit", func(r *BesideRun) { silent(r, 30760, 408); cut(r) }, void},
		{"the same, no delete", "retransmit", func(r *BesideRun) { silent(r, 30760, 408); at(r, 30860, func(u *capture.UDP) { u.Dst = kamNG }) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"a 500 of the callee", "retransmit", func(r *BesideRun) {
			silent(r, 1003, 500)
			at(r, 760, func(u *capture.UDP) {
				r.sip(start.Add(time.Second), u.Dst, u.Src, "SIP/2.0 500 x", "m14", "1 INVITE", m14Down)
			})
		}, void},
		{"a 408 after the callee's 200", "retransmit", func(r *BesideRun) { failed(r, 1003, 408) },
			"m14-placed holds, m14-sip fail, m14-ng holds"},
		{"a 408 without an INVITE at the callee", "retransmit", func(r *BesideRun) {
			at(r, 760, drop)
			silent(r, 30760, 408)
		}, "m14-placed fail, m14-sip fail, m14-ng holds"},
		{"no response of the callee", "cancel-in-offer", func(r *BesideRun) { at(r, 790, drop) }, void},
		{"the same, a delete of another from-tag", "cancel-in-offer", func(r *BesideRun) { at(r, 790, drop); at(r, 900, otherTag) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"no response to the re-INVITE", "reinvite-cancel", func(r *BesideRun) { at(r, 5502, drop) }, void},
		{"the same, a delete before the BYE", "reinvite-cancel", func(r *BesideRun) { at(r, 5502, drop); at(r, 15001, later(-5*time.Second)) },
			"m14-placed void, m14-sip void, m14-ng fail"},
		{"the same, no restore", "reinvite-cancel", func(r *BesideRun) { at(r, 5502, drop); at(r, 5503, func(u *capture.UDP) { u.Dst = kamNG }) }, void},
		{"the driver stopped the caller, whose BYE is its own", "retransmit", func(r *BesideRun) { r.Calls[0].A.Stopped = start.Add(14900 * time.Millisecond) }, void},
		{"the same before the callee got the INVITE", "retransmit", func(r *BesideRun) { r.Calls[0].A.Stopped = start.Add(500 * time.Millisecond) }, void},
		{"the CANCEL on another transaction before a stop", "crossing-cancel-first", func(r *BesideRun) {
			r.edit(replace("branch=", "branch=x"), "CANCEL ", m14Down)
			r.Calls[0].B.Stopped = start.Add(10 * time.Second)
		}, "m14-placed void, m14-sip fail, m14-ng void"},
		{"a delete before a BYE, then a stop", "retransmit", func(r *BesideRun) {
			at(r, 15001, later(-10*time.Second))
			r.Calls[0].A.Stopped, r.Calls[0].A.Exit = start.Add(10*time.Second), "1"
		}, "m14-placed void, m14-sip void, m14-ng fail"},
		{"the same, a frame cut short", "retransmit", func(r *BesideRun) {
			at(r, 15001, later(-10*time.Second))
			r.Calls[0].A.Stopped, r.Calls[0].A.Exit = start.Add(10*time.Second), "1"
			cut(r)
		}, void},
		{"a wrong restore, then a stop", "reinvite-cancel", func(r *BesideRun) {
			at(r, 5503, otherTag)
			r.Calls[0].A.Stopped = start.Add(10 * time.Second)
		}, "m14-placed void, m14-sip void, m14-ng fail"},
		{"no restore before a stop", "reinvite-cancel", func(r *BesideRun) {
			at(r, 5503, func(u *capture.UDP) { u.Dst = kamNG })
			r.Calls[0].A.Stopped = start.Add(10 * time.Second)
		}, void},
		{"the caller stopped 3 minutes after the INVITE", "retransmit", func(r *BesideRun) {
			at(r, 15001, later(3*time.Minute))
			at(r, 15000, later(3*time.Minute))
			r.Calls[0].A.Stopped = start.Add(3 * time.Minute)
		}, "m14-placed holds, m14-sip void, m14-ng void"},
		{"a stop after the call's end", "retransmit", func(r *BesideRun) { r.Calls[0].B.Stopped = start.Add(3 * time.Minute) }, "m14-placed holds, m14-sip void, m14-ng holds"},
		{"no 200 to the first INVITE", "reinvite-cancel", func(r *BesideRun) { at(r, 1000, drop) }, void},
	} {
		r := m14Run(t, tc.variant)
		tc.edit(&r)
		// TestM14Others has the fourth.
		if obs, _ := M14(r, tc.variant); kinds(obs[:min(3, len(obs))]) != tc.want {
			t.Errorf("%s, %s: got %s, want %s: %v", tc.variant, tc.name, kinds(obs), tc.want, obs)
		}
	}
	if obs, _ := M14(m14Run(t, "retransmit"), "retry"); kinds(obs) != noCall {
		t.Errorf("an unknown variant: got %s", kinds(obs))
	}
}

func TestM14Others(t *testing.T) {
	t.Parallel()
	none := func(*BesideRun) {}
	for _, tc := range []struct {
		name, variant string
		edit          func(r *BesideRun)
		want          string // the result of m14-others, or its start
	}{
		{"as it should", "retransmit", none, "m14-others holds"},
		{"as it should", "cancel-in-offer", none, "m14-others holds"},
		{"as it should", "crossing-cancel-first", none, "m14-others holds"},
		{"as it should", "crossing-200-first", none, "m14-others holds"},
		{"as it should", "reinvite-cancel", none, "m14-others holds"},
		{"the call not as its variant says", "retransmit", func(r *BesideRun) { r.Gate = nil }, "m14-others holds"},
		{"a frame cut short", "retransmit", cut, "m14-others void: the bridge capture has 1 frames cut short"},
		{"the bystander queried before the call's end only", "retransmit", func(r *BesideRun) {
			t0, _, _ := established(r.A.SIP)
			for i := range r.Backend[0].Messages {
				if m := &r.Backend[0].Messages[i]; ngString(*m, "command") == "query" {
					m.At = t0.Add(9 * time.Second)
				}
			}
		}, "m14-others void: no query after the other calls' last request found the bystander's call"},
		{"the bystander's call ended early", "retransmit", func(r *BesideRun) {
			t0, _, _ := established(r.A.SIP)
			r.A.SIP[len(r.A.SIP)-1].At = t0.Add(m14Length - time.Second)
		}, "m14-others fail: ua-a: the BYE at"},
		{"the bystander stopped", "retransmit", func(r *BesideRun) {
			_, c := bystander(t)
			at := r.A.SIP[3].At.Add(30 * time.Second)
			r.Run = stops(r.Run, c.ID, "ua-b", "BYE sip:ua@10.77.0.21 SIP/2.0", 30*time.Second)
			r.B.Stopped = at
		}, "m14-others void: the driver stopped ua-b at "},
		{"a delete of another call", "retransmit", func(r *BesideRun) {
			r.edit(func(u *capture.UDP) { u.Payload = []byte(strings.Replace(string(u.Payload), "3:m14", "3:x14", 1)) }, "6:delete", "3:m14")
		}, "m14-others fail: a delete of call x14 at"},
	} {
		t.Run(tc.variant+", "+tc.name, func(t *testing.T) {
			t.Parallel()
			r := m14Run(t, tc.variant)
			r.talking()
			tc.edit(&r)
			obs, _ := M14(r, tc.variant)
			if got := said(obs); len(got) != 4 || !strings.HasPrefix(got[3], tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
