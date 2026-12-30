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
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// Raced is what an M11 run left: X's Call-ID, the hold helper's events,
// R's drain by its log, the datagrams of R's gate, the gate's NG
// connection, R's journal, RTPengine's argv, R's block on its node and
// the BlockQuarantines.
type Raced struct {
	X           string
	Hold        []HoldEvent
	Closed      Closed
	Gate        []capture.UDP
	GateErr     error
	Backend     []ngstream.Direction
	BackendErr  error
	Journal     []journal.Record
	JournalCut  error // why Journal is not whole
	Argv        []string
	ArgvCut     bool
	Node, Block string
	Quarantines []v1alpha1.BlockQuarantine
	ListErr     error // why Quarantines were not read
}

// minWait is the least the close may wait for the lock: the helper waits
// 50 ms after drain requested before it releases the held offer.
const minWait = 40 * time.Millisecond

// maxHold bounds the hold of X's offer, under the gate's 500 ms deadline.
const maxHold = 400 * time.Millisecond

// M11Held judges m11-held: drain requested came between the two
// releases, the close waited for the gate's lock, the offer held was X's,
// which RTPengine did not get before the hold, and was held briefly enough
// that Kamailio got RTPengine's reply, and R neither ended nor lost its block.
func M11Held(r Raced) g1.Observation {
	var voids []string
	drain, ok1 := At(r.Hold, "released "+fault.DrainBeforeClose)
	hit, ok2 := At(r.Hold, "hit "+fault.GateOfferAdmitted)
	offer, ok3 := At(r.Hold, "released "+fault.GateOfferAdmitted)
	switch {
	case r.GateErr != nil || r.BackendErr != nil:
		voids = append(voids, fmt.Sprintf("captures: gate %v, backend %v", r.GateErr, r.BackendErr))
	case !ok1 || !ok2 || !ok3 || r.Closed.requested.IsZero() || r.Closed.requested.Before(drain) || !r.Closed.requested.Before(offer):
		voids = append(voids, "drain requested is not between the release of the drain and that of X's offer")
	case offer.Sub(hit) > maxHold:
		voids = append(voids, fmt.Sprintf("X's offer was held %v, over %v", offer.Sub(hit), maxHold))
	case r.Closed.At.IsZero():
		voids = append(voids, "R's log has no admission closed")
	}
	if r.Closed.waited < minWait {
		voids = append(voids, fmt.Sprintf("closing admission waited %v for the lock, under %v", r.Closed.waited, minWait))
	}
	if r.X == "" {
		voids = append(voids, unknownX)
	} else if sent, _, _ := reply(r.Backend, r.X); ok2 && sent.Value != nil && sent.At.Before(hit) {
		voids = append(voids, fmt.Sprintf("RTPengine got %s's offer at %s, before the hold: the fault hit another", r.X, sent.At.Format(time.RFC3339Nano)))
	}
	_, cookie, _ := firstOffer(r.Gate, r.X)
	for _, u := range r.Gate {
		if c, d, ok := Datagram(u.Payload); ok && c == cookie && d["command"] == nil {
			if e, _ := d["error-reason"].(string); strings.Contains(e, "outcome unknown") || strings.Contains(e, "not sent") {
				voids = append(voids, "Kamailio got "+e)
			}
		}
	}
	if slices.ContainsFunc(r.Journal, func(j journal.Record) bool { return j.Kind == journal.Terminated }) {
		voids = append(voids, "R's journal has a termination record")
	} else if r.JournalCut != nil {
		voids = append(voids, r.JournalCut.Error())
	}
	if r.Block == "" {
		voids = append(voids, unknownBlock)
	} else if slices.ContainsFunc(r.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Node == r.Node && q.Spec.Block == r.Block }) {
		voids = append(voids, r.Block+" was quarantined")
	}
	if r.ListErr != nil {
		voids = append(voids, r.ListErr.Error())
	}
	return g1.NewObservation("m11-held", nil, voids)
}

// cookieNumber returns the number of a cookie the gate sent, epoch-n.
func cookieNumber(cookie string) int {
	n, _ := strconv.Atoi(cookie[strings.LastIndexByte(cookie, '-')+1:])
	return n
}

// known reports whether the gate's connection to RTPengine, whose capture
// gave err, shows the gate's first n commands. The gate numbers them from 1.
func known(backend []ngstream.Direction, err error, n int) bool {
	next := 1
	for _, d := range backend {
		for _, m := range d.Messages {
			if m.Value["command"] != nil && cookieNumber(m.Cookie) == next {
				next++
			}
		}
	}
	return err == nil || n < next
}

// okCommands are those the gate may send RTPengine.
var okCommands = []any{"offer", "answer", "delete", "query", "list", "ping"}

// M11OnePoint judges m11-one-point: the gate's lock alone decided. No new
// call went to RTPengine under a cookie after the last one before the
// close, admission closed only after RTPengine answered X, and nothing
// else could refuse X: no other command, no load limit, no session limit
// and no CLI listener. As in M10, a gone or dropped record of X needs
// RTPengine's answer in a whole backend.pcap. Without a whole gate.pcap, a
// delete that it lacks is no failure. Without a whole backend.pcap, a later
// offer can look like a call's first. An offer after the close then fails
// the row only if no command up to the close is missing, and the close is
// compared with the reply only if none up to X's offer is. m11-held voids
// such runs. Argv is RTPengine's when its first argument is rtpengine.
func M11OnePoint(r Raced) g1.Observation {
	var fails, voids []string
	// Without the close, its cookie and time are unknown.
	closed := !r.Closed.At.IsZero()
	if !closed {
		voids = append(voids, "R's log has no admission closed")
	}
	seen, first := map[any]bool{}, known(r.Backend, r.BackendErr, r.Closed.sent)
	for _, d := range r.Backend {
		for _, m := range d.Messages {
			cmd, call := m.Value["command"], m.Value["call-id"]
			if closed && first && cmd == "offer" && !seen[call] && cookieNumber(m.Cookie) > r.Closed.sent {
				fails = append(fails, fmt.Sprintf("the first offer of %v went to RTPengine under cookie %s, after %d", call, m.Cookie, r.Closed.sent))
			}
			if cmd == "offer" {
				seen[call] = true
			}
			if cmd != nil && !slices.Contains(okCommands, cmd) {
				fails = append(fails, fmt.Sprintf("the gate sent RTPengine %v", cmd))
			}
			if e, _ := m.Value["error-reason"].(string); strings.Contains(e, "load limit") {
				fails = append(fails, "RTPengine answered "+e)
			}
		}
	}
	// R's log has whole milliseconds, the capture microseconds, unless the
	// close's record has its own time. Else the drain request's time plus
	// the lock's wait is a lower bound of the close.
	if offer, rep, ok := reply(r.Backend, r.X); closed && ok && known(r.Backend, r.BackendErr, cookieNumber(offer.Cookie)) {
		switch {
		case r.Closed.exact && r.Closed.At.Before(rep.At), !r.Closed.exact && r.Closed.At.Before(rep.At.Truncate(time.Millisecond)):
			fails = append(fails, fmt.Sprintf("admission closed at %s, before RTPengine's reply to %s at %s",
				r.Closed.At.Format(time.RFC3339Nano), r.X, rep.At.Format(time.RFC3339Nano)))
		case r.Closed.exact && r.Closed.At.Equal(rep.At):
			voids = append(voids, "admission closed in the microsecond of RTPengine's reply, order undecided")
		case r.Closed.At.Before(rep.At) && r.Closed.requested.Add(r.Closed.waited).Before(rep.At):
			voids = append(voids, "admission closed in the millisecond of RTPengine's reply, order undecided")
		}
	}
	if len(r.Argv) == 0 || r.Argv[0] != "rtpengine" {
		voids = append(voids, "rtpengine-argv is not RTPengine's command line")
	} else if r.ArgvCut {
		voids = append(voids, "rtpengine-argv is cut: its last argument does not end")
	}
	for _, a := range r.Argv {
		if strings.HasPrefix(a, "--max-sessions") || strings.HasPrefix(a, "--listen-cli") {
			fails = append(fails, "RTPengine runs with "+a)
		}
	}
	// The gate owes no delete for an offer that it did not take.
	taken := seen[r.X] || slices.ContainsFunc(r.Journal, func(j journal.Record) bool { return j.CallID == r.X })
	if r.X == "" {
		voids = append(voids, unknownX)
	} else if taken && sealedEarly(r.Gate, r.GateErr == nil, r.Journal, r.X) {
		fails = append(fails, "the journal is sealed before "+r.X+" ended")
	}
	if r.JournalCut != nil {
		voids = append(voids, r.JournalCut.Error())
	}
	if r.BackendErr == nil {
		fails = append(fails, unconfirmed(r.Journal, r.Backend, r.X)...)
	}
	return g1.NewObservation("m11-one-point", fails, voids)
}

// M11 judges an M11 run from the files in dir.
func M11(dir string) ([]g1.Observation, error) {
	var r Raced
	var errCall, err error
	r.X, errCall = readWholeLine(filepath.Join(dir, "x-call-id"))
	if r.Hold, err = ReadHold(filepath.Join(dir, "hold.log")); err != nil {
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
	if r.Closed, err = ReadClosed(relayLog, epoch); err != nil {
		return nil, err
	}
	r.Gate, r.GateErr = g2.ReadCapture(dir, "gate.pcap", "gate.pcap.stderr")
	r.Backend, r.BackendErr = CountedBackend(dir)
	r.Journal, r.JournalCut = g2.WholeJournal(filepath.Join(dir, "ng.journal"))
	argv, err := os.ReadFile(filepath.Join(dir, "rtpengine-argv"))
	if err != nil {
		return nil, err
	}
	// The driver ends each argument with a space.
	r.Argv, r.ArgvCut = strings.Fields(string(argv)), !bytes.HasSuffix(argv, []byte(" "))
	var errBlock error
	r.Block, errBlock = readWholeLine(filepath.Join(dir, "r-block"))
	pod, owner, err := readPod(dir)
	if err != nil {
		return nil, err
	}
	r.Node = pod.Spec.NodeName
	r.Quarantines, r.ListErr = readQuarantines(dir)
	obs, err := Common(dir, Installed(pod))
	if err != nil {
		return nil, err
	}
	return append([]g1.Observation{Hits(dir, fault.DrainBeforeClose+" pause", fault.GateOfferAdmitted+" pause"), M11Held(r), M11OnePoint(r)}, append(obs, owner)...), errors.Join(errCall, errBlock)
}
