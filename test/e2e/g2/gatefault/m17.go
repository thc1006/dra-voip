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
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// Replaced is what a run of M17's replaced variant left: NG05's evidence,
// the PID of the listener that took RTPengine's port and the connections
// it accepted, from squatter.log, and the ss listing taken once it
// listened.
type Replaced struct {
	Killed
	Squatter string
	Accepts  []string
	// AcceptsCut is why Accepts may lack a connection.
	AcceptsCut error
	Listing    string
}

// readSquatter reads the log of workerdrv.sh's hold in mode: a "# pid"
// line, "MODE PID" once its socket is ready, and a line "accept TIME
// PEER BYTES" for each connection. The error is about the first other line,
// or a last line without its end.
func readSquatter(file, mode string) (pid string, accepts []string, err error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", nil, err
	}
	for l := range strings.Lines(string(b)) {
		l, whole := strings.CutSuffix(l, "\n")
		switch {
		case strings.HasPrefix(l, "# pid "):
		case strings.HasPrefix(l, mode+" ") && pid == "":
			pid = strings.TrimPrefix(l, mode+" ")
		case strings.HasPrefix(l, "accept "):
			accepts = append(accepts, l)
		default:
			err = cmp.Or(err, fmt.Errorf("%s: bad line %q", file, l))
		}
		if !whole {
			err = cmp.Or(err, fmt.Errorf("%s ends within a line", file))
		}
	}
	return pid, accepts, err
}

// M17Replaced judges m17v2-replaced: RTPengine was gone and the new
// listener listened on its port before the release.
func M17Replaced(r Replaced) g1.Observation {
	var voids []string
	gone, ok1 := At(r.Hold, "gone")
	listening, ok2 := At(r.Hold, "listening")
	released, ok3 := At(r.Hold, "released "+r.Point)
	pid := r.Squatter
	switch {
	case !ok1 || !ok2 || !ok3 || listening.Before(gone) || released.Before(listening):
		voids = append(voids, "hold.log does not have gone, listening and the release in that order")
	case pid == "":
		voids = append(voids, "squatter.log has no listening line")
	case !slices.ContainsFunc(strings.Split(r.Listing, "\n"), func(l string) bool {
		return strings.HasPrefix(l, "LISTEN") && strings.Contains(l, fmt.Sprintf(":%d ", r.Port)) && strings.Contains(l, "pid="+pid+",")
	}):
		voids = append(voids, fmt.Sprintf("no LISTEN line on port %d names the squatter's pid %s", r.Port, pid))
	}
	if slices.ContainsFunc(r.Hold, func(e HoldEvent) bool { return strings.HasPrefix(e.What, "timeout") }) {
		voids = append(voids, "the hold helper timed out")
	}
	return g1.NewObservation("m17v2-replaced", nil, voids)
}

// M17Ends judges m17v2-ends: the journal ends with X's Request, Unknown
// and TombstoneSet and the termination record and has no Reply for X, R's
// relay container ended, and R started RTPengine once. One start, or none,
// in a log that was not read whole does not show that there was no second.
func M17Ends(r Replaced) g1.Observation {
	var f findings
	want := []journal.Kind{journal.Request, journal.Unknown, journal.TombstoneSet, journal.Terminated}
	n := len(r.Journal)
	if g2.ReadToEnd(r.Journal, r.JournalCut) && (n < len(want) || !slices.EqualFunc(r.Journal[n-len(want):], want, func(rec journal.Record, k journal.Kind) bool {
		return rec.Kind == k && (k == journal.Terminated || r.Call == "" || rec.CallID == r.Call)
	})) {
		f.add(r.hit() || r.killed() && !hasKind(r.Journal, journal.Terminated), fmt.Sprintf("the journal does not end with %v of %s", want, r.Call))
	}
	r.replied(&f)
	r.relayEnded(&f)
	r.startedOnce(&f)
	return g1.NewObservation("m17v2-ends", f.fails, f.voids)
}

// M17NoAccept judges m17v2-no-accept: the listener on RTPengine's port
// accepted no connection.
func M17NoAccept(r Replaced) g1.Observation {
	var fails, voids []string
	if r.AcceptsCut != nil {
		voids = append(voids, "squatter.log was not read whole")
	}
	for _, a := range r.Accepts {
		fails = append(fails, "the listener on RTPengine's port got a connection: "+a)
	}
	return g1.NewObservation("m17v2-no-accept", fails, voids)
}

// M17 judges a run of M17's replaced variant from the files in dir, but
// not what Kamailio heard for X. On the lab, Calls judges the set it tried
// next.
func M17(dir string) ([]g1.Observation, error) {
	r := Replaced{Killed: readKilled(dir, fault.GateOfferBeforeExchange)}
	r.Squatter, r.Accepts, r.AcceptsCut = readSquatter(filepath.Join(dir, "squatter.log"), "listen")
	listing, lerr := os.ReadFile(filepath.Join(dir, "ss-backend-squat.txt"))
	r.Listing = string(listing)
	obs, err := Common(dir, r.Installed)
	return append(append(r.rows(), obs...), r.Pod), errors.Join(r.Unread, r.AcceptsCut, lerr, r.BlockErr, err)
}

// rows are the observations of M17's replaced variant but Common's.
func (r Replaced) rows() []g1.Observation {
	return []g1.Observation{r.Hit, held("m17v2-held", r.Killed), M17Replaced(r),
		written("m17v2-written", r.Killed), noStale("m17v2-no-stale", r.Killed), M17NoAccept(r), M17Ends(r),
		quarantined("m17v2-quarantined", r.Kept, r.hit() || r.killed() || r.ended(r.Journal, r.JournalCut))}
}
