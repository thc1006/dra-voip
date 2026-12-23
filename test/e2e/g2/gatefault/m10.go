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
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// drainedLine is what voip-relay logs once its drain report is answered.
var drainedLine = regexp.MustCompile(`^time=(\S+) level=INFO msg=drained epoch=(\S+) seq=\d+$`)

// refused is the gate's reason for a new call once its admission closed.
const refused = "admission closed: the relay drains"

// Late is what an M10 run left: the hits, the Call-IDs of X and of call
// A, which keeps the barrier closed, the hold helper's events, when R's
// admission closed and its drain ended by its log, the datagrams of R's
// gate, the gate's NG connection, R's journal and whether each UA of A
// heard the other, as G0a judges a recording.
type Late struct {
	Hits       []string
	X, A       string
	Hold       []holdEvent
	Closed     closed
	Drained    time.Time
	Gate       []capture.UDP
	GateErr    error
	Backend    []ngstream.Direction
	BackendErr error
	Journal    []journal.Record
	AHeard     error
}

// datagram decodes an NG datagram: a cookie and a bencoded dictionary.
func datagram(b []byte) (string, map[string]any, bool) {
	cookie, rest, ok := bytes.Cut(b, []byte(" "))
	v, n, err := offline.DecodeBencode(rest, 0)
	d, dict := v.(map[string]any)
	return string(cookie), d, ok && err == nil && n == len(rest) && dict
}

// firstOffer returns when call's first offer reached the gate, of the
// datagrams in gate, and its cookie.
func firstOffer(gate []capture.UDP, call string) (time.Time, string, bool) {
	for _, u := range gate {
		if c, d, ok := datagram(u.Payload); ok && d["command"] == "offer" && d["call-id"] == call {
			return u.At, c, true
		}
	}
	return time.Time{}, "", false
}

// M10Held judges m10-held: the drain's cutoff fell inside the hold of
// X's offer, which Kamailio sent before it, R carried call A, and each
// UA of A heard the other.
func M10Held(l Late) g1.Observation {
	var voids []string
	hit, ok1 := at(l.Hold, "hit "+fault.GateRequestRead)
	released, ok2 := at(l.Hold, "released "+fault.GateRequestRead)
	sent, _, ok3 := firstOffer(l.Gate, l.X)
	switch {
	case l.GateErr != nil || l.BackendErr != nil:
		voids = append(voids, fmt.Sprintf("captures: gate %v, backend %v", l.GateErr, l.BackendErr))
	case !ok1 || !ok2 || l.Closed.at.IsZero() || !hit.Before(l.Closed.at) || !l.Closed.at.Before(released):
		voids = append(voids, "admission did not close inside the hold: hit, admission closed and release are not in that order")
	case !ok3 || !sent.Before(l.Closed.at):
		voids = append(voids, "gate.pcap has no offer of "+l.X+" before admission closed")
	}
	if _, _, ok := firstOffer(l.Gate, l.A); !ok {
		voids = append(voids, "gate.pcap has no offer of "+l.A+": R did not carry A")
	}
	if l.AHeard != nil {
		voids = append(voids, fmt.Sprintf("call %s: %v", l.A, l.AHeard))
	}
	return g1.NewObservation("m10-held", nil, voids)
}

// M10Refused judges m10-refused: the gate refused X, as a new call after
// the cutoff, and for that reason only, and X never reached RTPengine or
// the journal. Without a whole gate.pcap, m10-held voids the run.
func M10Refused(l Late) g1.Observation {
	var fails []string
	if l.GateErr == nil {
		_, cookie, _ := firstOffer(l.Gate, l.X)
		released, _ := at(l.Hold, "released "+fault.GateRequestRead)
		n := 0
		for _, u := range l.Gate {
			c, d, ok := datagram(u.Payload)
			if !ok || c != cookie || d["command"] != nil {
				continue
			}
			switch r := d["error-reason"]; {
			case r != refused:
				fails = append(fails, fmt.Sprintf("the gate answered %s's offer %v at %s", l.X, d, u.At.Format(time.RFC3339Nano)))
			case u.At.After(released):
				n++
			}
		}
		if n == 0 {
			fails = append(fails, fmt.Sprintf("the gate did not refuse %s's offer with %q after the release", l.X, refused))
		}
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
	return g1.NewObservation("m10-refused", fails, nil)
}

// M10Barrier judges m10-barrier: the journal is sealed only after A's
// accepted delete, and the drain ends only after X's refusal. Without a
// whole gate.pcap, m10-held voids the run.
func M10Barrier(l Late) g1.Observation {
	var fails []string
	if l.GateErr == nil {
		if sealedEarly(l.Gate, l.Journal, l.A) {
			fails = append(fails, "the journal is sealed before "+l.A+"'s accepted delete")
		}
		_, cookie, _ := firstOffer(l.Gate, l.X)
		for _, u := range l.Gate {
			if c, d, ok := datagram(u.Payload); ok && c == cookie && d["error-reason"] == refused && !l.Drained.IsZero() && l.Drained.Before(u.At) {
				fails = append(fails, fmt.Sprintf("the relay drained at %s, before refusing %s", l.Drained.Format(time.RFC3339Nano), l.X))
				break
			}
		}
	}
	return g1.NewObservation("m10-barrier", fails, nil)
}

// sealedEarly reports whether journal j has a seal but not before it the
// accepted reply to a delete of call that Kamailio sent through gate. The
// journal does not name commands: the delete is found by its request ID.
func sealedEarly(gate []capture.UDP, j []journal.Record, call string) bool {
	var ids []any
	for _, u := range gate {
		if _, d, ok := datagram(u.Payload); ok && d["command"] == "delete" && d["call-id"] == call {
			ids = append(ids, d["dra-request-id"])
		}
	}
	deleted := slices.IndexFunc(j, func(r journal.Record) bool {
		return r.Kind == journal.Reply && r.Result == "ok" && !r.Warning && slices.Contains(ids, any(r.ID))
	})
	s := slices.IndexFunc(j, func(r journal.Record) bool { return r.Kind == journal.Seal })
	return s >= 0 && (deleted < 0 || s < deleted)
}

// M10 judges an M10 run, of either variant, and NG09 from the same run,
// from the files in dir.
func M10(dir string) ([]g1.Observation, error) {
	var l Late
	var err error
	if l.Hits, err = ReadHits(filepath.Join(dir, "fault-hits.log")); err != nil {
		return nil, err
	}
	if l.X, err = ReadLine(filepath.Join(dir, "x-call-id")); err != nil {
		return nil, err
	}
	if l.A, err = ReadLine(filepath.Join(dir, "a-call-id")); err != nil {
		return nil, err
	}
	l.AHeard = g2.Heard(filepath.Join(dir, "call-a"), topology.G0a(), g2.ActiveCall)
	if l.Hold, err = readHold(filepath.Join(dir, "hold.log")); err != nil {
		return nil, err
	}
	epoch, err := ReadLine(filepath.Join(dir, "r-epoch"))
	if err != nil {
		return nil, err
	}
	relayLog, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	if err != nil {
		return nil, err
	}
	if l.Closed, err = readClosed(relayLog, epoch); err != nil {
		return nil, err
	}
	for line := range bytes.Lines(relayLog) {
		if m := drainedLine.FindSubmatch(bytes.TrimSpace(line)); m != nil && string(m[2]) == epoch {
			l.Drained, _ = time.Parse(time.RFC3339Nano, string(m[1]))
		}
	}
	var st capture.Stats
	l.Gate, st, l.GateErr = capture.ReadUDP(filepath.Join(dir, "gate.pcap"))
	if l.GateErr == nil && st.IncompleteTail {
		l.GateErr = fmt.Errorf("gate.pcap ends inside a record")
	}
	l.Backend, l.BackendErr = readBackend(dir)
	if l.Journal, err = journal.Records(filepath.Join(dir, "ng.journal")); err != nil {
		return nil, err
	}
	var pod corev1.Pod
	if err := g2.ReadJSON(dir, "relay-pod.json", &pod); err != nil {
		return nil, err
	}
	obs, err := Common(dir, Installed(pod))
	if err != nil {
		return nil, err
	}
	return append([]g1.Observation{Precondition(l.Hits, fault.GateRequestRead+" pause"), M10Held(l), M10Refused(l), M10Barrier(l)}, obs...), nil
}
