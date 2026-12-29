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

// Package m05 judges runs of case M05 of docs/cases/g2.md: a planned
// drain of relay R with calls in flight.
package m05

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// callNames are the calls of an M05 run; Call-IDs start "m05<name>-".
var callNames = []string{"c1", "c2", "c3", "c4", "c5", "n1"}

// sipPacket is a SIP message of a capture.
type sipPacket struct {
	at time.Time
	m  sipmsg.Message
}

// call is what the bridge capture shows of one call: its Call-IDs, one
// for each try in the order they were first seen, its SIP messages, and
// Kamailio's NG requests to each relay's gate, by relay. With a journal of
// R that was not read to its end, taken has the tries whose first offer R's gate
// answered ok.
type call struct {
	ids   []string
	sip   []sipPacket
	ng    map[string][]ngstream.Message
	taken []string
}

// answeredOK returns the tries of c whose first request to R, an offer,
// gate answered ok in udps.
func answeredOK(c call, udps []capture.UDP, gate netip.AddrPort) []string {
	var ids []string
	for _, id := range c.ids {
		i := slices.IndexFunc(c.ng["R"], func(m ngstream.Message) bool { return m.Value["call-id"] == id })
		if i >= 0 && c.ng["R"][i].Value["command"] == "offer" && slices.ContainsFunc(answers(udps, gate, c.ng["R"][i].Cookie), func(a ngstream.Message) bool {
			return a.Value["result"] == "ok"
		}) {
			ids = append(ids, id)
		}
	}
	return ids
}

// calls returns the calls of an M05 run by name, from udps, its captures of
// t's SIP and of the NG requests to gates, each relay's gate by relay. A SIP
// datagram that does not parse, or a datagram to a gate that is not an NG
// request, is an error.
func calls(udps []capture.UDP, t topology.Topology, gates map[string]netip.AddrPort) (map[string]call, error) {
	msgs, err := g0a.CallMessages(udps, t.SIPPort, func(id string) bool { return strings.HasPrefix(id, "m05") })
	if err != nil {
		return nil, err
	}
	byName := map[string]call{}
	for _, p := range msgs {
		m := p.Message()
		i := slices.IndexFunc(callNames, func(n string) bool { return strings.HasPrefix(m.CallID, "m05"+n+"-") })
		if i < 0 {
			continue
		}
		c := byName[callNames[i]]
		if !slices.Contains(c.ids, m.CallID) {
			c.ids = append(c.ids, m.CallID)
		}
		c.sip = append(c.sip, sipPacket{p.At(), m})
		byName[callNames[i]] = c
	}
	for name, c := range byName {
		c.ng = map[string][]ngstream.Message{}
		for relay, gate := range gates {
			for _, id := range c.ids {
				reqs, err := g2.KamailioRequests(udps, t.Kamailio.IP, gate, id)
				if err != nil {
					return nil, err
				}
				c.ng[relay] = append(c.ng[relay], reqs...)
			}
		}
		byName[name] = c
	}
	return byName, nil
}

// on returns the tries of c whose initial offer R accepted, by R's journal
// records or c.taken, with their SIP and NG messages. It has no Call-ID when R
// accepted none.
func (c call) on(records []journal.Record) call {
	r := call{ng: map[string][]ngstream.Message{}}
	for _, id := range c.ids {
		if g2.OfferedUnsealed(records, id) == nil || slices.Contains(c.taken, id) {
			r.ids = append(r.ids, id)
		}
	}
	for _, p := range c.sip {
		if slices.Contains(r.ids, p.m.CallID) {
			r.sip = append(r.sip, p)
		}
	}
	for relay, reqs := range c.ng {
		for _, m := range reqs {
			if id, _ := m.Value["call-id"].(string); slices.Contains(r.ids, id) {
				r.ng[relay] = append(r.ng[relay], m)
			}
		}
	}
	return r
}

// asked returns when a UA of c first sent, after td, what has Kamailio
// send R command: an INVITE for an offer, its 200 for an answer, and a BYE
// for a delete. It returns the zero time for never.
func (c call) asked(command string, td time.Time) time.Time {
	seen := map[string]bool{}
	for _, p := range c.sip {
		m := p.m
		var asks bool
		switch command {
		case "offer":
			asks = m.IsRequest && m.Method == "INVITE"
		case "answer":
			asks = !m.IsRequest && m.CSeqMethod == "INVITE" && m.Status/100 == 2
		case "delete":
			asks = m.IsRequest && m.Method == "BYE"
		}
		key := fmt.Sprint(m.CallID, m.CSeqNum)
		if asks && p.at.After(td) && !seen[key] {
			return p.at
		}
		seen[key] = seen[key] || asks
	}
	return time.Time{}
}

// answers returns what gate sent under cookie in udps, once for each copy.
func answers(udps []capture.UDP, gate netip.AddrPort, cookie string) []ngstream.Message {
	var out []ngstream.Message
	for _, u := range udps {
		if c, d, ok := gatefault.Datagram(u.Payload); ok && u.Src == gate && c == cookie {
			out = append(out, ngstream.Message{At: u.At, Cookie: cookie, Value: d})
		}
	}
	return out
}

// owed returns the tries of c that R's drain had to wait for: R or its
// RTPengine answered one ok, or its outcome is unknown: by R's journal, or
// as RTPengine got the offer and did not answer it, in a whole capture. An
// ok to a delete is none, as the gate answers that for a call it never took.
func owed(c call, l gatefault.Late, gate netip.AddrPort) []string {
	ok := func(m ngstream.Message) bool { return m.Value["result"] == "ok" }
	var ids []string
	for _, id := range c.ids {
		backend := backendOf(l.Backend, []string{id})
		unanswered := func(m ngstream.Message) bool {
			return m.Value["command"] == "offer" && !slices.ContainsFunc(backend, func(a ngstream.Message) bool { return a.Cookie == m.Cookie && a.Value["command"] == nil })
		}
		if slices.ContainsFunc(l.Journal, func(r journal.Record) bool {
			return r.CallID == id && (r.Kind == journal.Unknown || r.Result == "ok")
		}) || slices.ContainsFunc(backend, ok) || l.BackendErr == nil && slices.ContainsFunc(backend, unanswered) || slices.ContainsFunc(c.ng["R"], func(m ngstream.Message) bool {
			return m.Value["call-id"] == id && m.Value["command"] != "delete" && slices.ContainsFunc(answers(l.Gate, gate, m.Cookie), ok)
		}) {
			ids = append(ids, id)
		}
	}
	return ids
}

// errUnseen is what unseen returns.
var errUnseen = errors.New("that R's journal has")

// unseen returns an error that names the requests of the run's calls that
// R's journal records have but not udps, what Kamailio at kamailio sent
// R's gate, or nil: the capture missed those, whole as it may look. The
// gate's own deletes have no request ID.
func unseen(udps []capture.UDP, kamailio netip.Addr, gate netip.AddrPort, records []journal.Record) error {
	var missed []string
	for _, r := range records {
		if r.Kind != journal.Request || r.ID == "" || !strings.HasPrefix(r.CallID, "m05") {
			continue
		}
		reqs, err := g2.KamailioRequests(udps, kamailio, gate, r.CallID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(reqs, func(m ngstream.Message) bool { return m.Value["dra-request-id"] == r.ID }) {
			missed = append(missed, r.ID+" of "+r.CallID)
		}
	}
	if len(missed) == 0 {
		return nil
	}
	return fmt.Errorf("lacks %d requests %w: %s", len(missed), errUnseen, strings.Join(missed, ", "))
}

// accepted returns the Call-IDs of the tries of call name that R's journal
// or its gate's connections to RTPengine have, which the bridge capture
// may lack.
func accepted(l gatefault.Late, name string) []string {
	var ids []string
	add := func(id any) {
		if s, ok := id.(string); ok && strings.HasPrefix(s, "m05"+name+"-") && !slices.Contains(ids, s) {
			ids = append(ids, s)
		}
	}
	for _, r := range l.Journal {
		add(r.CallID)
	}
	for _, d := range l.Backend {
		for _, m := range d.Messages {
			add(m.Value["call-id"])
			calls, _ := m.Value["calls"].([]any)
			for _, id := range calls {
				add(id)
			}
		}
	}
	return ids
}

// backendOf returns the messages of dirs, a gate's connections to
// RTPengine, that name one of the Call-IDs ids, as call-id or in a list
// of calls, and the other messages under their cookies, such as
// RTPengine's replies, in the order they were captured.
func backendOf(dirs []ngstream.Direction, ids []string) []ngstream.Message {
	cookies := map[string]bool{}
	for _, d := range dirs {
		for _, m := range d.Messages {
			calls, _ := m.Value["calls"].([]any)
			if slices.ContainsFunc(ids, func(id string) bool { return m.Value["call-id"] == id || slices.Contains(calls, any(id)) }) {
				cookies[m.Cookie] = true
			}
		}
	}
	var out []ngstream.Message
	for _, d := range dirs {
		for _, m := range d.Messages {
			if cookies[m.Cookie] {
				out = append(out, m)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b ngstream.Message) int { return a.At.Compare(b.At) })
	return out
}
