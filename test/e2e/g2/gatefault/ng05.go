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
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// Killed is what an NG05 run left: the hits, X's Call-ID, the segments of
// the gate's connection to RTPengine on Port, the hold helper's events,
// R's journal, the "rtpengine started" lines in R's log, and what became
// of R and its block.
type Killed struct {
	Hits        []string
	Call        string
	Segments    []capture.TCP
	SegmentsErr error
	Port        uint16
	Hold        []holdEvent
	Journal     []journal.Record
	Started     int
	Kept
}

// at returns the time of the first hold event that is what or starts
// with what and a space, or false.
func at(hold []holdEvent, what string) (time.Time, bool) {
	i := slices.IndexFunc(hold, func(e holdEvent) bool { return e.what == what || strings.HasPrefix(e.what, what+" ") })
	if i < 0 {
		return time.Time{}, false
	}
	return hold[i].at, true
}

// NG05Held judges ng05-held: the helper killed RTPengine while X's offer
// was held, and released the offer only once RTPengine was gone.
func NG05Held(k Killed) g1.Observation {
	var voids []string
	killed, ok1 := at(k.Hold, "killed")
	gone, ok2 := at(k.Hold, "gone")
	released, ok3 := at(k.Hold, "released "+fault.GateOfferAdmitted)
	switch {
	case !ok1 || !ok3:
		voids = append(voids, fmt.Sprintf("hold.log has killed %v and the release %v, want both", ok1, ok3))
	case !ok2 || gone.Before(killed) || released.Before(gone):
		voids = append(voids, "RTPengine was not seen gone between its kill and the release")
	}
	return g1.NewObservation("ng05-held", nil, voids)
}

// NG05Written judges ng05-written: after the release the gate wrote on its
// connection from before the kill. A hold past the backend deadline makes
// the gate fail before it writes, and then the run tests nothing.
func NG05Written(k Killed) g1.Observation {
	killed, ok1 := at(k.Hold, "killed")
	released, ok2 := at(k.Hold, "released "+fault.GateOfferAdmitted)
	if k.SegmentsErr != nil || !ok1 || !ok2 {
		// ng05-held or ng05-no-stale-command says why.
		return g1.NewObservation("ng05-written", nil, nil)
	}
	var conn uint16
	for _, s := range k.Segments {
		if s.Dst.Port() != k.Port {
			continue
		}
		if s.At.Before(killed) {
			conn = s.Src.Port()
		} else if s.Src.Port() == conn && !s.At.Before(released) && len(s.Payload) > 0 {
			return g1.NewObservation("ng05-written", nil, nil)
		}
	}
	return g1.NewObservation("ng05-written", nil, []string{"the gate wrote nothing on its connection after the release"})
}

// NG05NoStale judges ng05-no-stale-command, on RTPengine's side of the
// connection: after the kill nothing connects to its port again, it
// sends nothing, it acknowledges none of the gate's bytes, and the gate
// sends on no other connection.
func NG05NoStale(k Killed) g1.Observation {
	var fails, voids []string
	killed, ok := at(k.Hold, "killed")
	switch {
	case k.SegmentsErr != nil:
		voids = append(voids, "the gate's NG connection: "+k.SegmentsErr.Error())
	case !ok:
		voids = append(voids, "hold.log has no kill")
	}
	var conn uint16 // the gate's port before the kill
	first := map[uint16]uint32{}
	for _, s := range k.Segments {
		after := ok && !s.At.Before(killed)
		switch {
		case s.Dst.Port() == k.Port && !after:
			conn = s.Src.Port()
		case !after:
		case s.SYN && s.Dst.Port() == k.Port:
			fails = append(fails, fmt.Sprintf("a SYN from %v to RTPengine's port at %s, after the kill", s.Src, s.At.Format(time.RFC3339Nano)))
		case s.Src.Port() == k.Port && len(s.Payload) > 0:
			fails = append(fails, fmt.Sprintf("RTPengine's side sent %d bytes at %s, after the kill", len(s.Payload), s.At.Format(time.RFC3339Nano)))
		case s.Dst.Port() == k.Port && len(s.Payload) > 0:
			if s.Src.Port() != conn {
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
	return g1.NewObservation("ng05-no-stale-command", fails, voids)
}

// NG05Ended judges ng05-ended: the gate journaled no reply for X, and R
// started RTPengine once. A log without the start cannot show a second.
func NG05Ended(k Killed) g1.Observation {
	var fails, voids []string
	if slices.ContainsFunc(k.Journal, func(r journal.Record) bool { return r.Kind == journal.Reply && r.CallID == k.Call }) {
		fails = append(fails, "the journal has a Reply for "+k.Call)
	}
	switch {
	case k.Started == 0:
		voids = append(voids, "R's log has no rtpengine started line")
	case k.Started > 1:
		fails = append(fails, fmt.Sprintf("R's log has %d rtpengine started lines, want 1", k.Started))
	}
	return g1.NewObservation("ng05-ended", fails, voids)
}

// NG05 judges an NG05 run from the files in dir. What Kamailio heard for X
// is not judged: the gate's error or its 500 ms timer's reply, after which
// Kamailio tries the next set.
func NG05(dir string) ([]g1.Observation, error) {
	var k Killed
	var err error
	if k.Hits, err = readHits(filepath.Join(dir, "fault-hits.log")); err != nil {
		return nil, err
	}
	if k.Call, err = readLine(filepath.Join(dir, "x-call-id")); err != nil {
		return nil, err
	}
	port, err := readLine(filepath.Join(dir, "backend-port"))
	if err != nil {
		return nil, err
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("backend-port: %w", err)
	}
	k.Port = uint16(p)
	var incomplete bool
	k.Segments, incomplete, k.SegmentsErr = capture.ReadTCP(filepath.Join(dir, "backend.pcap"))
	if k.SegmentsErr == nil && incomplete {
		k.SegmentsErr = errors.New("backend.pcap ends inside a record")
	}
	if k.Hold, err = readHold(filepath.Join(dir, "hold.log")); err != nil {
		return nil, err
	}
	if k.Journal, err = journal.Records(filepath.Join(dir, "ng.journal")); err != nil {
		return nil, err
	}
	relayLog, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	if err != nil {
		return nil, err
	}
	k.Started = strings.Count(string(relayLog), `msg="rtpengine started"`)
	if k.Kept, err = readKept(dir); err != nil {
		return nil, err
	}
	obs, err := common(dir, k.Installed)
	if err != nil {
		return nil, err
	}
	return append([]g1.Observation{precondition(k.Hits, fault.GateOfferAdmitted+" pause"), NG05Held(k), NG05Written(k), NG05NoStale(k), NG05Ended(k),
		quarantined("ng05-quarantined", k.Kept)}, obs...), nil
}
