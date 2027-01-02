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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// Killed is what an NG05 run left: the point that held X's offer, X's
// Call-ID, the segments of the gate's connection to RTPengine on Port, the
// hold helper's events, R's journal, the "rtpengine started" lines in R's
// log, and what became of R and its block.
type Killed struct {
	Point       string
	Call        string
	Segments    []capture.TCP
	SegmentsErr error
	Port        uint16
	Hold        []HoldEvent
	Journal     []journal.Record
	JournalCut  error // why Journal is not whole
	Started     int
	// Cut is why R's log is not whole.
	Cut error
	// Unread is why what another file holds is missing.
	Unread error
	Kept
}

// At returns the time of the first hold event that is what or starts
// with what and a space, or false.
func At(hold []HoldEvent, what string) (time.Time, bool) {
	i := slices.IndexFunc(hold, func(e HoldEvent) bool { return e.What == what || strings.HasPrefix(e.What, what+" ") })
	if i < 0 {
		return time.Time{}, false
	}
	return hold[i].At, true
}

// conn returns the gate's port on its connection to RTPengine, or 0 if the
// capture does not show it. A connection that was idle until the kill shows
// only in what RTPengine's kernel sends to close it.
func (k Killed) conn() uint16 {
	killed, _ := At(k.Hold, "killed")
	gone, _ := At(k.Hold, "gone")
	var port uint16
	for _, s := range k.Segments {
		switch {
		case s.Dst.Port() == k.Port && s.At.Before(killed):
			port = s.Src.Port()
		case port == 0 && s.Src.Port() == k.Port && s.At.Before(gone):
			port = s.Dst.Port()
		}
	}
	return port
}

// held judges that the helper killed RTPengine while X's offer was held,
// and released the offer only once RTPengine was gone.
func held(kind string, k Killed) g1.Observation {
	var voids []string
	killed, ok1 := At(k.Hold, "killed")
	gone, ok2 := At(k.Hold, "gone")
	released, ok3 := At(k.Hold, "released "+k.Point)
	switch {
	case !ok1 || !ok3:
		voids = append(voids, fmt.Sprintf("hold.log has killed %v and the release %v, want both", ok1, ok3))
	case !ok2 || gone.Before(killed) || released.Before(gone):
		voids = append(voids, "RTPengine was not seen gone between its kill and the release")
	}
	return g1.NewObservation(kind, nil, voids)
}

// written judges that after the release the gate wrote on its connection
// from before the kill. A hold past the backend deadline makes the gate
// fail before it writes, and then the run tests nothing.
func written(kind string, k Killed) g1.Observation {
	_, ok1 := At(k.Hold, "killed")
	released, ok2 := At(k.Hold, "released "+k.Point)
	if k.SegmentsErr != nil || !ok1 || !ok2 {
		// held or noStale says why.
		return g1.NewObservation(kind, nil, nil)
	}
	conn := k.conn()
	if slices.ContainsFunc(k.Segments, func(s capture.TCP) bool {
		return s.Dst.Port() == k.Port && s.Src.Port() == conn && !s.At.Before(released) && len(s.Payload) > 0
	}) {
		return g1.NewObservation(kind, nil, nil)
	}
	return g1.NewObservation(kind, nil, []string{"the gate wrote nothing on its connection after the release"})
}

// noStale judges, on RTPengine's side of the connection, that after the
// kill nothing connects to its port again, it
// sends nothing, it acknowledges none of the gate's bytes, and the gate
// sends on no other connection.
func noStale(kind string, k Killed) g1.Observation {
	var fails, voids []string
	killed, ok := At(k.Hold, "killed")
	switch {
	case k.SegmentsErr != nil:
		voids = append(voids, "the gate's NG connection: "+k.SegmentsErr.Error())
	case !ok:
		voids = append(voids, "hold.log has no kill")
	case k.Port == 0:
		voids = append(voids, "backend-port has no port")
	}
	conn := k.conn()
	first := map[uint16]uint32{}
	for _, s := range k.Segments {
		after := ok && !s.At.Before(killed)
		switch {
		case !after:
		case s.SYN && s.Dst.Port() == k.Port:
			fails = append(fails, fmt.Sprintf("a SYN from %v to RTPengine's port at %s, after the kill", s.Src, s.At.Format(time.RFC3339Nano)))
		case s.Src.Port() == k.Port && len(s.Payload) > 0:
			fails = append(fails, fmt.Sprintf("RTPengine's side sent %d bytes at %s, after the kill", len(s.Payload), s.At.Format(time.RFC3339Nano)))
		case s.Dst.Port() == k.Port && len(s.Payload) > 0:
			// A lost packet may be the first of that connection.
			if conn == 0 && k.SegmentsErr == nil {
				voids = append(voids, "the capture does not show the gate's connection before RTPengine was gone")
			} else if s.Src.Port() != conn && k.SegmentsErr == nil {
				fails = append(fails, fmt.Sprintf("the gate sent on another connection, from %v, after the kill", s.Src))
			}
			if _, seen := first[s.Src.Port()]; !seen {
				first[s.Src.Port()] = s.Seq
			}
		}
		// Signed: the sequence may wrap.
		if seq, sent := first[s.Dst.Port()]; after && sent && s.Src.Port() == k.Port && s.ACK && int32(s.Ack-seq) > 0 {
			fails = append(fails, fmt.Sprintf("RTPengine's side acknowledged the gate's bytes after the kill, at %s", s.At.Format(time.RFC3339Nano)))
		}
	}
	return g1.NewObservation(kind, fails, voids)
}

// killed reports whether hold.log shows RTPengine killed and gone. R must
// then end without a seal.
func (k Killed) killed() bool {
	_, killed := At(k.Hold, "killed")
	_, gone := At(k.Hold, "gone")
	return killed && gone
}

// hit reports whether the point held X's first offer, by gatefault-hits or
// by the hold helper, which waits for the hit. The helper's hit may be of a
// later offer that a cut journal does not show. Without RTPengine gone
// before the release, it could answer the offer.
func (k Killed) hit() bool {
	gone, dead := At(k.Hold, "gone")
	released, ok := At(k.Hold, "released "+k.Point)
	if !dead || ok && released.Before(gone) {
		return false
	}
	_, held := At(k.Hold, "hit "+k.Point)
	return k.Kept.hit() || held && g2.ReadToEnd(k.Journal, k.JournalCut) && answeredFirst(k.Journal, k.JournalCut, k.Call) == ""
}

// replied adds a Reply for X in R's journal to f, and why the journal may
// lack one: it is not whole, or has no request of X. After a request with an
// unknown outcome and no reply the gate ends, so none may follow.
func (k Killed) replied(f *findings) {
	if k.JournalCut != nil {
		f.voids = append(f.voids, k.JournalCut.Error())
	}
	switch {
	case k.Call == "":
		f.voids = append(f.voids, unknownX)
		return
	case k.JournalCut == nil && firstOfferID(k.Journal, k.Call) == "":
		f.voids = append(f.voids, "the journal has no request of "+k.Call)
	}
	if slices.ContainsFunc(k.Journal, func(r journal.Record) bool { return r.Kind == journal.Reply && r.CallID == k.Call }) {
		f.add(k.hit() || slices.Contains(unanswered(k.Journal, k.JournalCut), firstOfferID(k.Journal, k.Call)), "the journal has a Reply for "+k.Call)
	}
}

// startedOnce adds to f that R did not start RTPengine once, or why its log
// may lack a second start.
func (k Killed) startedOnce(f *findings) {
	switch {
	case k.Started == 0:
		f.voids = append(f.voids, "R's log has no rtpengine started line")
	case k.Started > 1:
		f.fails = append(f.fails, fmt.Sprintf("R's log has %d rtpengine started lines, want 1", k.Started))
	}
	if k.Cut != nil {
		f.voids = append(f.voids, "relay-R.log: "+k.Cut.Error())
	}
}

// relayEnded adds to f that R's relay container did not end.
func (k Killed) relayEnded(f *findings) {
	if k.Relay.State.Terminated == nil {
		k.runsOn(f, k.hit() || k.killed() || hasKind(k.Journal, journal.Terminated))
	}
}

// NG05Ended judges ng05-ended: the gate journaled no reply for X, R's
// relay container ended, and R started RTPengine once. One start, or none,
// in a log that was not read whole does not show that there was no second.
func NG05Ended(k Killed) g1.Observation {
	var f findings
	k.replied(&f)
	k.relayEnded(&f)
	k.startedOnce(&f)
	return g1.NewObservation("ng05-ended", f.fails, f.voids)
}

// NG05 judges an NG05 run from the files in dir. It does not judge what
// Kamailio heard for X, the gate's error or its 500 ms timer's reply, after
// which Kamailio tries the next set. On the lab, Calls judges that set.
func NG05(dir string) ([]g1.Observation, error) {
	k := readKilled(dir, fault.GateOfferAdmitted)
	obs, err := Common(dir, k.Installed)
	return append(append(k.rows(), obs...), k.Pod), errors.Join(k.Unread, k.BlockErr, err)
}

// rows are the observations of NG05 but Common's.
func (k Killed) rows() []g1.Observation {
	return []g1.Observation{k.Hit, held("ng05-held", k), written("ng05-written", k),
		noStale("ng05-no-stale-command", k), NG05Ended(k), quarantined("ng05-quarantined", k.Kept, k.hit() || k.killed() || k.ended(k.Journal, k.JournalCut))}
}

// readKilled reads what a run left in dir whose helper killed RTPengine
// while point held X's offer.
func readKilled(dir, point string) Killed {
	k := Killed{Point: point}
	var errs [4]error
	k.Call, errs[0] = readWholeLine(filepath.Join(dir, "x-call-id"))
	k.Port, errs[1] = readPort(dir)
	k.Segments, k.SegmentsErr = readSegments(dir)
	k.Hold, errs[2] = ReadHold(filepath.Join(dir, "hold.log"))
	k.Journal, k.JournalCut = g2.WholeJournal(filepath.Join(dir, "ng.journal"))
	relayLog, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	errs[3] = err
	k.Unread = errors.Join(errs[:]...)
	k.Started, k.Cut = strings.Count(string(relayLog), `msg="rtpengine started"`), relayLogCut(relayLog)
	k.Kept = readKept(dir)
	k.Hit = hitFirst(Hits(dir, point+" pause"), k.Journal, k.JournalCut, k.Call)
	return k
}
