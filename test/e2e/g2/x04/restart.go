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

package x04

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
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// identityKinds are the first words of the lines of the driver's
// identity files.
var identityKinds = []string{"relay", "rtpengine", "gate"}

// RestartIdentity judges x04-a-restart-identity: relay A kept its
// voip-relay, RTPengine and gate socket while dra-voip-node on worker-a
// restarted in one boot, both relays connected to the new process before
// row 9, and A's epoch did not end or change to or from Draining. It is
// void without a second node process in that boot, a readable identity,
// the relays' logs or a state.db after the restart; a fail that the
// others show stands.
func RestartIdentity(dir, variant string) (g1.Observation, error) {
	fails, voids := keptAcrossRestart(dir, "relay-a")
	record, _ := workerRecord(dir) // its error is in voids
	for _, judge := range []func() ([]string, []string, error){
		func() ([]string, []string, error) { return reconnected(dir, record) },
		func() ([]string, []string, error) { return epochKept(dir, variant) },
	} {
		f, v, err := judge()
		if err != nil {
			v = append(v, g0a.MaskText(dir, err.Error()))
		}
		fails, voids = append(fails, f...), append(voids, v...)
	}
	return g1.NewObservation("x04-a-restart-identity", fails, voids), nil
}

// reconnected judges that each relay was back before row 9 at the last
// node process that began by then, in row 8: the relay's log has a
// connection since that process's first event, and record has one of the
// relay's claim and epoch. A relay fails only if its log has no broken
// line, goes on past row 9, names that epoch and has no connection,
// record has none, and the driver did not stall. The rest is void: the
// relay logs a connection also when the node never accepts it, and the
// node records none that it could not check.
func reconnected(dir string, record []events.Event) (fails, voids []string, err error) {
	if len(record) == 0 {
		return nil, nil, errors.New("worker-a's record has no event")
	}
	steps, at, errSteps := stepTimes(dir)
	i := slices.Index(steps, "row 9")
	if i < 0 {
		return nil, nil, errors.Join(errSteps, errors.New("steps.txt has no row 9"))
	}
	first := 0
	for j, e := range record[1:] {
		if e.Process != record[j].Process && !time.Unix(0, e.Realtime).After(at[i]) {
			first = j + 1
		}
	}
	if first == 0 {
		return nil, nil, errors.New("no relay can be back without a second node process before row 9")
	}
	// The relays log milliseconds.
	in := lab.Window{From: time.Unix(0, record[first].Realtime).Truncate(time.Millisecond), To: at[i]}
	if j := slices.Index(steps, "row 8"); j < 0 || in.From.Before(at[j]) {
		voids = append(voids, "worker-a's record or steps.txt does not show that a node process began in row 8")
	}
	var claims map[string]string
	if err := g2.ReadJSON(dir, "claims.json", &claims); err != nil {
		return nil, nil, err
	}
	stalls, err := Stalls(filepath.Join(dir, "heartbeat.txt"), in.To)
	if err != nil {
		return nil, nil, err
	}
	stalled := slices.ContainsFunc(stalls, func(w lab.Window) bool { return w.From.Before(in.To) && w.To.After(in.From) })
	for _, r := range []string{"a", "b"} {
		relay := "relay-" + r
		if claims[r] == "" {
			voids = append(voids, "claims.json has no claim of "+relay)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, "log-"+relay+".log"))
		if err != nil {
			voids = append(voids, g0a.MaskText(dir, err.Error()))
			continue
		}
		at, epoch, end, broken := connections(b, claims[r])
		dialed := slices.ContainsFunc(at, func(t time.Time) bool { return !t.Before(in.From) && !t.After(in.To) })
		recorded := slices.ContainsFunc(record[first:], func(e events.Event) bool {
			return accepted(e, claims[r], epoch) && !time.Unix(0, e.Realtime).After(in.To)
		})
		why := relay + " did not connect to the new node process before row 9"
		switch {
		case dialed && recorded:
		case recorded:
			voids = append(voids, fmt.Sprintf("the new node process recorded a connection of %s before row 9, but its log has none", relay))
		case epoch == "": // so recorded says nothing
			voids = append(voids, fmt.Sprintf("%s's log does not name the epoch of its claim", relay))
		case dialed:
			voids = append(voids, fmt.Sprintf("the new node process recorded no connection of %s's epoch before row 9", relay))
		case !end.After(in.To):
			voids = append(voids, why+", but its log ends before that")
		case broken:
			voids = append(voids, why+", but its log has a broken line")
		case stalled:
			voids = append(voids, why+", but the driver stalled")
		default:
			fails = append(fails, why)
		}
	}
	return fails, voids, errSteps
}

// accepted reports whether e is dra-voip-node's record that the relay that
// holds epoch for claim connected.
func accepted(e events.Event, claim, epoch string) bool {
	var d struct{ Claim, Epoch string }
	return e.Kind == "relay-connected" && json.Unmarshal(e.Data, &d) == nil && d.Claim == claim && d.Epoch == epoch && epoch != ""
}

// otherLine is a whole line of RTPengine's, or of voip-relay's exit error.
var otherLine = regexp.MustCompile(`^(\[\d+\.\d{6}\] \w+: |voip-relay run: ).*\n$`)

// connections returns when voip-relay's log says it connected to
// dra-voip-node, the epoch it says it holds for claim, the time of its
// last line, and whether a line is broken: with an open quote, or without
// a time or msg= and not an otherLine.
func connections(log []byte, claim string) (at []time.Time, epoch string, end time.Time, broken bool) {
	for l := range bytes.Lines(log) {
		ts, rest, _ := strings.Cut(strings.TrimPrefix(string(l), "time="), " ")
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			broken = broken || !otherLine.Match(l)
			continue
		}
		broken = broken || !strings.Contains(rest, " msg=") || (strings.Count(rest, `"`)-strings.Count(rest, `\"`))%2 != 0
		end = t
		if strings.Contains(rest, `msg="connected to dra-voip-node"`) {
			at = append(at, t)
		}
		if f := strings.Fields(rest); strings.Contains(rest, `msg="holding an epoch"`) && slices.Contains(f, "claim="+claim) {
			if i := slices.IndexFunc(f, func(w string) bool { return strings.HasPrefix(w, "epoch=") }); i >= 0 {
				epoch = strings.TrimPrefix(f[i], "epoch=")
			}
		}
	}
	return at, epoch, end, broken
}

// epochKept judges A's epoch in state-restarted.db, worker-a's state.db
// copied after the restart: not ended, and Draining only if variant
// drains A before.
func epochKept(dir, variant string) (fails, voids []string, err error) {
	steps, err := Steps(variant)
	if err != nil {
		return nil, nil, err
	}
	var h struct{ Old, OldEpoch string }
	if err := g2.ReadJSON(dir, "handover.json", &h); err != nil {
		return nil, nil, err
	}
	db := filepath.Join(dir, "state-restarted.db")
	b, err := os.ReadFile(db)
	if err != nil {
		return nil, nil, err
	}
	again, err := os.ReadFile(filepath.Join(dir, "state-restarted-again.db"))
	if err != nil {
		return nil, nil, err
	}
	if !bytes.Equal(b, again) {
		return nil, nil, errors.New("state-restarted.db changed while it was copied")
	}
	ep, err := readEpoch(db, h.OldEpoch)
	if err != nil {
		return nil, nil, err
	}
	drained := slices.Index(steps, "5") < slices.Index(steps, "8")
	switch draining := ep.Draining.Boottime != 0; {
	case ep.ClaimUID != h.Old:
		voids = append(voids, fmt.Sprintf("epoch %s is of claim %s, not of A's %s", h.OldEpoch, ep.ClaimUID, h.Old))
	case ep.End != "":
		fails = append(fails, fmt.Sprintf("A's epoch ended %q by the end of the restart", ep.End))
	case draining != drained:
		fails = append(fails, fmt.Sprintf("A's epoch after the restart: draining %t, want %t", draining, drained))
	}
	return fails, voids, nil
}

// BControl judges x04-b-control as RestartIdentity judges A, on relay B.
// It is void until the driver measures call b's gaps.
func BControl(dir string) (g1.Observation, error) {
	fails, voids := keptAcrossRestart(dir, "relay-b")
	voids = append(voids, "the driver does not measure call b's gaps yet")
	return g1.NewObservation("x04-b-control", fails, voids), nil
}

// keptAcrossRestart compares relay's identity before and after the
// restart that worker-a's record shows. Without the record a change still
// fails.
func keptAcrossRestart(dir, relay string) (fails, voids []string) {
	record, err := workerRecord(dir)
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	var procs []string
	for _, e := range record {
		if e.BootID != record[0].BootID {
			return nil, []string{fmt.Sprintf("worker-a's record has boots %s and %s", record[0].BootID, e.BootID)}
		}
		if !slices.Contains(procs, e.Process) {
			procs = append(procs, e.Process)
		}
	}
	if err == nil && len(procs) < 2 {
		voids = append(voids, fmt.Sprintf("worker-a's record has %d node processes, so the node did not restart", len(procs)))
	}
	var lines [2][]string
	for i, when := range []string{"before", "after"} {
		name := "identity-" + when + "-" + relay + ".txt"
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			voids = append(voids, fmt.Sprintf("no %s: the driver could not read %s's identity", name, relay))
			continue
		}
		lines[i] = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
	if lines[0] == nil || lines[1] == nil {
		return nil, voids
	}
	for _, k := range identityKinds {
		n := 0
		for _, l := range lines[0] {
			if strings.HasPrefix(l, k+" ") {
				n++
			}
		}
		if n != 1 {
			voids = append(voids, fmt.Sprintf("%d %s lines in %s's identity before the restart", n, k, relay))
		}
	}
	if !slices.Equal(lines[0], lines[1]) {
		fails = append(fails, fmt.Sprintf("%s was %q before the restart and %q after", relay, lines[0], lines[1]))
	}
	return fails, voids
}
