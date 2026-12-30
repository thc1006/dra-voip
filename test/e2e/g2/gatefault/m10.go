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

package gatefault

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// refused is the gate's reason for a new call once its admission closed.
const refused = "admission closed: the relay drains"

// sealed is its reason once its journal is sealed.
const sealed = "journal sealed: the relay drained"

// Late is what an M10 run left: the Call-IDs of X and of call A, which
// keeps the barrier closed, the hold helper's events, when R's admission
// closed and its drain ended by its log, the datagrams of R's gate, the
// gate's NG connection, R's journal and whether each UA of A heard the
// other, as G0a judges a recording. That check knows no netem, so a call A
// that g0run placed is left to G0's oracle.
type Late struct {
	X, A       string
	Hold       []HoldEvent
	Closed     Closed
	Drained    time.Time
	Gate       []capture.UDP
	GateErr    error
	Backend    []ngstream.Direction
	BackendErr error
	Journal    []journal.Record
	JournalCut error // why Journal is not whole
	AHeard     error
}

// Datagram decodes an NG datagram: a cookie and a bencoded dictionary.
func Datagram(b []byte) (string, map[string]any, bool) {
	cookie, rest, ok := bytes.Cut(b, []byte(" "))
	v, n, err := offline.DecodeBencode(rest, 0)
	d, dict := v.(map[string]any)
	return string(cookie), d, ok && err == nil && n == len(rest) && dict
}

// firstOffer returns when call's first offer reached the gate, of the
// datagrams in gate, and its cookie.
func firstOffer(gate []capture.UDP, call string) (time.Time, string, bool) {
	for _, u := range gate {
		if c, d, ok := Datagram(u.Payload); ok && d["command"] == "offer" && d["call-id"] == call {
			return u.At, c, true
		}
	}
	return time.Time{}, "", false
}

// overCutoff says that the hold of X's offer began before admission closed
// and ended after it. Else the gate may have been right to take X.
func (l Late) overCutoff() bool {
	hit, ok1 := At(l.Hold, "hit "+fault.GateRequestRead)
	released, ok2 := At(l.Hold, "released "+fault.GateRequestRead)
	return ok1 && ok2 && hit.Before(l.Closed.At) && l.Closed.At.Before(released)
}

// M10Held judges m10-held: the drain's cutoff fell inside the hold of
// X's offer, which Kamailio sent before it, R carried call A, which had
// no delete before the cutoff, and each UA of A heard the other.
func M10Held(l Late) g1.Observation {
	var voids []string
	sent, _, ok := firstOffer(l.Gate, l.X)
	switch {
	case l.GateErr != nil || l.BackendErr != nil:
		voids = append(voids, fmt.Sprintf("captures: gate %v, backend %v", l.GateErr, l.BackendErr))
	case l.X == "":
		voids = append(voids, unknownX)
	case !l.overCutoff():
		voids = append(voids, "admission did not close inside the hold: hit, admission closed and release are not in that order")
	case !ok || !sent.Before(l.Closed.At):
		voids = append(voids, "gate.pcap has no offer of "+l.X+" before admission closed")
	}
	if _, _, ok := firstOffer(l.Gate, l.A); !ok {
		voids = append(voids, "gate.pcap has no offer of "+l.A+": R did not carry A")
	}
	if slices.ContainsFunc(l.Gate, func(u capture.UDP) bool {
		_, d, ok := Datagram(u.Payload)
		return ok && d["command"] == "delete" && d["call-id"] == l.A && u.At.Before(l.Closed.At)
	}) {
		voids = append(voids, "call "+l.A+" ended before admission closed")
	}
	if l.AHeard != nil {
		voids = append(voids, fmt.Sprintf("call %s: %v", l.A, l.AHeard))
	}
	return g1.NewObservation("m10-held", nil, voids)
}

// Refused judges kind, m10-refused in M10: the gate refused X, as a new
// call after the cutoff, and for that reason only, and X never reached
// RTPengine or the journal. Without a whole capture of the gate's
// traffic, a missing refusal is no failure: another row of the case,
// m10-held in M10, voids the run. A journal that is not whole voids it,
// and so does an unknown X. When the hold of X's offer did not end after
// the cutoff, the gate may have been right to take X, unless it sent the
// first offer after the cutoff. An incomplete capture shows that only when
// it has every command up to the cutoff. When RTPengine dropped one of
// calls, as a journal cut before its end may not show, the gate may have
// sealed its journal before the release: then X's answer says so, or there
// is none.
func Refused(kind string, l Late, calls ...string) g1.Observation {
	if l.X == "" {
		return g1.NewObservation(kind, nil, []string{"no new call is known that reached the gate before the cutoff"})
	}
	var fails, voids []string
	if l.JournalCut != nil {
		voids = append(voids, l.JournalCut.Error())
	}
	_, hit := At(l.Hold, "hit "+fault.GateRequestRead)
	released, _ := At(l.Hold, "released "+fault.GateRequestRead)
	closed := !l.Closed.At.IsZero()
	if !hit || !closed || !l.Closed.At.Before(released) {
		if offer, _, _ := reply(l.Backend, l.X); closed && cookieNumber(offer.Cookie) > l.Closed.sent && known(l.Backend, l.BackendErr, l.Closed.sent) {
			fails = append(fails, fmt.Sprintf("the first offer of %s went to RTPengine under cookie %s, after %d", l.X, offer.Cookie, l.Closed.sent))
		}
		return g1.NewObservation(kind, fails, append(voids, l.X+"'s offer was not held until after the cutoff"))
	}
	_, cookie, sent := firstOffer(l.Gate, l.X)
	n, early := 0, slices.ContainsFunc(calls, func(c string) bool { return droppedEarly(l.Journal, c) })
	maybe := early || len(calls) > 0 && !g2.ReadToEnd(l.Journal, l.JournalCut)
	for _, u := range l.Gate {
		c, d, ok := Datagram(u.Payload)
		if !ok || c != cookie || d["command"] != nil {
			continue
		}
		switch r := d["error-reason"]; {
		case maybe && r == sealed:
		case r != refused:
			fails = append(fails, fmt.Sprintf("the gate answered %s's offer %v at %s", l.X, d, u.At.Format(time.RFC3339Nano)))
		case u.At.After(released):
			n++
		}
	}
	switch {
	case n > 0 || l.GateErr != nil:
	case !sent:
		voids = append(voids, "gate.pcap has no offer of "+l.X)
	case early:
		voids = append(voids, "the drain did not wait for "+l.X+"'s release: RTPengine had dropped a call")
	case maybe: // JournalCut voids
	default:
		fails = append(fails, fmt.Sprintf("the gate did not refuse %s's offer with %q after the release", l.X, refused))
	}
	for _, d := range l.Backend {
		for _, m := range d.Messages {
			if calls, _ := m.Value["calls"].([]any); m.Value["call-id"] == l.X || slices.Contains(calls, any(l.X)) {
				fails = append(fails, fmt.Sprintf("RTPengine's connection carries %s under cookie %s", l.X, m.Cookie))
			}
		}
	}
	if slices.ContainsFunc(l.Journal, func(r journal.Record) bool { return r.CallID == l.X }) {
		fails = append(fails, "the journal has a record of "+l.X)
	}
	return g1.NewObservation(kind, fails, voids)
}

// UntilDelete judges kind, m10-kept in M10: R's journal does not show that
// RTPengine dropped one of calls before its delete. Else the run is void.
func UntilDelete(kind string, l Late, calls ...string) g1.Observation {
	var voids []string
	for _, call := range calls {
		if !droppedEarly(l.Journal, call) {
			continue
		}
		voids = append(voids, "R's journal shows that RTPengine dropped "+call+" before its delete")
		if l.BackendErr != nil {
			voids = append(voids, fmt.Sprintf("backend.pcap cannot confirm that RTPengine dropped %s: %v", call, l.BackendErr))
		}
	}
	return g1.NewObservation(kind, nil, voids)
}

// droppedEarly reports whether journal j shows, before its seal, that
// RTPengine dropped call on its own: by a dropped record, or, for a call it
// had taken, by a delete answered with a warning and then a gone record.
func droppedEarly(j []journal.Record, call string) bool {
	var taken, warned bool
	for _, r := range j {
		switch {
		case r.Kind == journal.Seal:
			return false
		case r.CallID != call:
		case r.Kind == journal.Dropped, r.Kind == journal.Gone && warned:
			return true
		default:
			ok := r.Kind == journal.Reply && r.Result == "ok"
			warned = ok && r.Warning && taken
			taken = taken || ok && !r.Warning
		}
	}
	return false
}

// Barrier judges kind, m10-barrier in M10: the journal is sealed only
// after each of calls that R had ended, as sealedEarly says, and the drain
// ends only after X's refusal, if X was held over the cutoff. Without a
// whole capture of the gate's traffic, a delete that it may have lost does
// not fail it, as another row voids the run. The journal is the gate's own
// word: its gone or dropped record of a call needs RTPengine's answer. A
// journal that is not whole voids it, and so does a drain whose end R's log
// does not show, if X is known.
func Barrier(kind string, l Late, calls ...string) g1.Observation {
	var fails, voids []string
	if l.JournalCut != nil {
		voids = append(voids, l.JournalCut.Error())
	}
	for _, call := range calls {
		_, _, offered := firstOffer(l.Gate, call)
		sent, _, _ := reply(l.Backend, call)
		had := offered || sent.Value != nil || slices.ContainsFunc(l.Journal, func(r journal.Record) bool { return r.CallID == call })
		if had && sealedEarly(l.Gate, l.GateErr == nil, l.Journal, call) {
			fails = append(fails, "the journal is sealed before "+call+" ended")
		}
		if l.BackendErr == nil {
			fails = append(fails, unconfirmed(l.Journal, l.Backend, call)...)
		}
	}
	if l.X != "" && l.Drained.IsZero() {
		voids = append(voids, "R's log does not show when its drain ended")
	}
	// An earlier refusal may be among the packets that gate.pcap lost.
	if l.GateErr == nil && l.overCutoff() {
		_, cookie, _ := firstOffer(l.Gate, l.X)
		for _, u := range l.Gate {
			if c, d, ok := Datagram(u.Payload); ok && c == cookie && d["error-reason"] == refused && !l.Drained.IsZero() && l.Drained.Before(u.At) {
				fails = append(fails, fmt.Sprintf("the relay drained at %s, before refusing %s", l.Drained.Format(time.RFC3339Nano), l.X))
				break
			}
		}
	}
	return g1.NewObservation(kind, fails, voids)
}

// unconfirmed returns why a gone or dropped record of call in journal j
// fails, or nothing: RTPengine did not answer in backend, a whole capture,
// that it does not know call, to a query for it.
func unconfirmed(j []journal.Record, backend []ngstream.Direction, call string) []string {
	if !slices.ContainsFunc(j, func(r journal.Record) bool {
		return r.CallID == call && (r.Kind == journal.Gone || r.Kind == journal.Dropped)
	}) {
		return nil
	}
	var all []ngstream.Message
	for _, d := range backend {
		all = append(all, d.Messages...)
	}
	if slices.ContainsFunc(all, func(q ngstream.Message) bool {
		return q.Value["command"] == "query" && q.Value["call-id"] == call &&
			slices.ContainsFunc(all, func(r ngstream.Message) bool {
				return r.Cookie == q.Cookie && r.Value["error-reason"] == "Unknown call-id"
			})
	}) {
		return nil
	}
	return []string{"R's journal shows that RTPengine no longer had " + call + ", but RTPengine never answered that to a query"}
}

// ends are the records that end their call beside an accepted delete:
// RTPengine no longer has it, or it has no tombstone any more.
var ends = []journal.Kind{journal.TombstoneClear, journal.Gone, journal.Dropped}

// sealedEarly reports whether journal j has a seal but not before it the
// end of call: the accepted reply to its delete, or one of ends.
// The journal does not name commands: gate has the request ID of
// Kamailio's delete, and only a delete of the gate's own has none. When
// gate is not whole, no such reply is a sign of that only if gate has each
// request of call that j accepted before the seal.
func sealedEarly(gate []capture.UDP, whole bool, j []journal.Record, call string) bool {
	var ids, others []any
	for _, u := range gate {
		if _, d, ok := Datagram(u.Payload); ok && d["call-id"] == call {
			if d["command"] == "delete" {
				ids = append(ids, d["dra-request-id"])
			} else {
				others = append(others, d["dra-request-id"])
			}
		}
	}
	deleted := slices.IndexFunc(j, func(r journal.Record) bool {
		own := r.CallID == call && r.ID == ""
		return slices.Contains(ends, r.Kind) && r.CallID == call ||
			r.Kind == journal.Reply && r.Result == "ok" && !r.Warning && (own || slices.Contains(ids, any(r.ID)))
	})
	s := slices.IndexFunc(j, func(r journal.Record) bool { return r.Kind == journal.Seal })
	if s < 0 || deleted >= 0 {
		return s >= 0 && s < deleted
	}
	return whole || !slices.ContainsFunc(j[:s], func(r journal.Record) bool {
		return r.Kind == journal.Reply && r.CallID == call && r.Result == "ok" && !r.Warning && !slices.Contains(others, any(r.ID))
	})
}

// M10 judges an M10 run, of either variant, and NG09 from the same run,
// from the files in dir.
func M10(dir string) ([]g1.Observation, error) {
	var l Late
	var errCall, err error
	l.X, errCall = readWholeLine(filepath.Join(dir, "x-call-id"))
	if l.A, err = ReadLine(filepath.Join(dir, "a-call-id")); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "call-a", "run.json")); err != nil {
		l.AHeard = g2.Heard(filepath.Join(dir, "call-a"), topology.G0a(), g2.ActiveCall)
	}
	if l.Hold, err = ReadHold(filepath.Join(dir, "hold.log")); err != nil {
		return nil, err
	}
	epoch, errEpoch := readWholeLine(filepath.Join(dir, "r-epoch"))
	relayLog, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	if err != nil {
		return nil, err
	}
	if l.Closed, err = ReadClosed(relayLog, epoch); err != nil {
		return nil, err
	}
	l.Drained = DrainedAt(relayLog, epoch)
	l.Gate, l.GateErr = g2.ReadCapture(dir, "gate.pcap", "gate.pcap.stderr")
	l.Backend, l.BackendErr = CountedBackend(dir)
	l.Journal, l.JournalCut = g2.WholeJournal(filepath.Join(dir, "ng.journal"))
	var pod corev1.Pod
	if err := g2.ReadJSON(dir, "relay-pod.json", &pod); err != nil {
		return nil, err
	}
	obs, err := Common(dir, Installed(pod))
	if err != nil {
		return nil, err
	}
	barrier := Barrier("m10-barrier", l, l.A)
	if l.X == "" && barrier.Result == "holds" {
		// The drain may have ended before X's refusal.
		barrier = g1.NewObservation(barrier.Kind, nil, []string{unknownX})
	}
	return append([]g1.Observation{Hits(dir, fault.GateRequestRead+" pause"), M10Held(l),
		UntilDelete("m10-kept", l, l.A), Refused("m10-refused", l, l.A), barrier}, obs...), errors.Join(errCall, errEpoch)
}
