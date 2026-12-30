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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// checkedLine is what voip-relay logs once RTPengine passed its checks.
var checkedLine = regexp.MustCompile(`^time=\S+ level=INFO msg="rtpengine passed its checks" epoch=(\S+)$`)

// Squatted is what a run of M17's before-child variant left: hold.log,
// RTPengine's port, the PID of the socket that took the port before
// RTPengine started and the ss listing of the port taken then, R's epoch, or
// "" if it was not read whole, whether R's relay logged that RTPengine passed
// its checks, R's journal, and what the reuse check kept.
type Squatted struct {
	Hold     []HoldEvent
	Port     uint16
	Squatter string
	Listing  string
	Epoch    string
	Checked  bool
	// Cut is why R's log is not whole.
	Cut     error
	Journal []journal.Record
	// JournalCut is why Journal is not whole.
	JournalCut error
	Kept
}

// held reports whether the listing has the squatter's socket on
// RTPengine's port, one that does not listen.
func (s Squatted) held() bool {
	local := fmt.Sprintf(" 127.0.0.1:%d ", s.Port)
	return slices.ContainsFunc(strings.Split(s.Listing, "\n"), func(l string) bool {
		return !strings.HasPrefix(l, "LISTEN") && strings.Contains(l, local) && strings.Contains(l, "pid="+s.Squatter+",")
	})
}

// hit reports whether the point held R while the squatter had its socket, by
// gatefault-hits and hold.log. Without the socket RTPengine can take the port,
// and R may serve.
func (s Squatted) hit() bool {
	_, ok := At(s.Hold, "squatting")
	return ok && s.Kept.hit()
}

// M17Squatted judges m17bc-squatter: while relay/before-child held R, a
// socket of the squatter that does not listen was on RTPengine's port.
func M17Squatted(s Squatted) g1.Observation {
	var voids []string
	hit, ok1 := At(s.Hold, "hit "+fault.RelayBeforeChild)
	squatting, ok2 := At(s.Hold, "squatting")
	released, ok3 := At(s.Hold, "released "+fault.RelayBeforeChild)
	switch {
	case !ok1 || !ok2 || !ok3 || squatting.Before(hit) || released.Before(squatting):
		voids = append(voids, "hold.log does not have the hit, squatting and the release in that order")
	case s.Squatter == "":
		voids = append(voids, "squatter.log has no connected line")
	case !s.held():
		voids = append(voids, fmt.Sprintf("no line of port %d names the squatter's pid %s on a socket that does not listen", s.Port, s.Squatter))
	}
	if slices.ContainsFunc(s.Hold, func(e HoldEvent) bool { return strings.HasPrefix(e.What, "timeout") }) {
		voids = append(voids, "the hold helper timed out")
	}
	return g1.NewObservation("m17bc-squatter", nil, voids)
}

// M17Refused judges m17bc-refused: R's relay container ended, RTPengine
// did not pass its checks with the squatter on its port, R's epoch was
// never ready to register, and its journal has only the termination,
// whose cause is the squatter's socket. A termination for another cause
// leaves the run void, and so does no termination when the node's socket
// scan quarantined R's block first or the BlockQuarantines were not read,
// or an epoch that is not known.
func M17Refused(s Squatted) g1.Observation {
	var f findings
	shown := s.hit() || s.held()
	want := fmt.Sprintf("socket 127.0.0.1:%d of relayBackend is not rtpengine's", s.Port)
	if s.JournalCut != nil {
		f.voids = append(f.voids, s.JournalCut.Error())
	}
	for _, r := range s.Journal {
		switch {
		case r.Kind != journal.Terminated:
			f.add(shown, fmt.Sprintf("the journal has record %d of kind %v", r.Seq, r.Kind))
		case r.Result != want:
			f.voids = append(f.voids, fmt.Sprintf("R ended for another cause: %q", r.Result))
		}
	}
	if s.Checked && s.held() {
		f.fails = append(f.fails, fmt.Sprintf("RTPengine passed its checks with the squatter on port %d", s.Port))
	} else if s.Cut != nil {
		f.voids = append(f.voids, "relay-R.log: "+s.Cut.Error())
	}
	if s.Epoch == "" {
		f.voids = append(f.voids, "r-epoch does not name R's epoch")
	}
	ready := slices.ContainsFunc(s.Events, func(e events.Event) bool {
		var d struct{ Epoch string }
		return e.Kind == "epoch-ready" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == s.Epoch
	})
	if ready {
		f.add(shown, fmt.Sprintf("R's epoch %s was ready to register", s.Epoch))
	} else if s.NodeCut != nil {
		f.voids = append(f.voids, "node.log: "+s.NodeCut.Error())
	}
	scanned := slices.ContainsFunc(s.Quarantines, func(q v1alpha1.BlockQuarantine) bool {
		return q.Spec.Node == s.Node && (s.Block == "" || q.Spec.Block == s.Block) && q.Spec.Reason == "ForeignSocket"
	})
	switch {
	case slices.ContainsFunc(s.Journal, func(r journal.Record) bool { return r.Kind == journal.Terminated }):
	case scanned && !ready:
		f.voids = append(f.voids, "the node's scan found the squatter first")
	case s.Node == "" && !ready:
		f.voids = append(f.voids, "the node's scan may have found the squatter first: "+unknownNode)
	case s.ListErr != nil && !ready:
		f.voids = append(f.voids, "the node's scan may have found the squatter first: "+s.ListErr.Error())
	case s.JournalCut != nil: // void already
	default:
		f.add(shown, "the journal has no termination")
	}
	if s.Relay.State.Terminated == nil {
		s.runsOn(&f, shown)
	}
	return g1.NewObservation("m17bc-refused", f.fails, f.voids)
}

// M17BeforeChild judges a run of M17's before-child variant from the
// files in dir.
func M17BeforeChild(dir string) ([]g1.Observation, error) {
	var s Squatted
	var err error
	if s.Hold, err = ReadHold(filepath.Join(dir, "hold.log")); err != nil {
		return nil, err
	}
	if s.Port, err = readPort(dir); err != nil {
		return nil, err
	}
	if s.Squatter, _, err = readSquatter(filepath.Join(dir, "squatter.log"), "connected"); err != nil {
		return nil, err
	}
	var errEpoch error
	s.Epoch, errEpoch = readWholeLine(filepath.Join(dir, "r-epoch"))
	relayLog, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	if err != nil {
		return nil, err
	}
	s.Cut = relayLogCut(relayLog)
	for line := range bytes.Lines(relayLog) {
		if m := checkedLine.FindSubmatch(bytes.TrimSpace(line)); m != nil && (s.Epoch == "" || string(m[1]) == s.Epoch) {
			s.Checked = true
		}
	}
	listing, err := os.ReadFile(filepath.Join(dir, "ss-backend-squat.txt"))
	if err != nil {
		return nil, err
	}
	s.Listing = string(listing)
	s.Journal, s.JournalCut = g2.WholeJournal(filepath.Join(dir, "ng.journal"))
	s.Kept = readKept(dir)
	obs, err := Common(dir, s.Installed)
	if err != nil {
		return nil, err
	}
	s.Hit = Hits(dir, fault.RelayBeforeChild+" pause")
	return append(append(s.rows(), obs...), s.Pod), errors.Join(errEpoch, s.BlockErr)
}

// rows are the observations of M17's before-child variant but Common's. R
// writes a termination only once ConfirmStart passed, and its block is
// then Serving. An R that ended before leaves no record, and its block may
// be cleaned.
func (s Squatted) rows() []g1.Observation {
	return []g1.Observation{s.Hit, M17Squatted(s), M17Refused(s),
		quarantined("m17bc-quarantined", s.Kept, s.hit() || s.held() || hasKind(s.Journal, journal.Terminated))}
}
