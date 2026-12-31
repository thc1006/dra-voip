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
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// staleWatch is how long C is watched from the start of A's quiet window
// on: Cleaning may last 120 s, its deadline, and Cooling takes 30 s.
const staleWatch = 150 * time.Second

// StaleQuarantine judges x04-stale-quarantine: a packet that forge.txt
// says was sent from ua-b's port reached A's media range in A's quiet
// window, the block then went from Cleaning to Quarantined because its
// counter had moved, never to Cooling or Available, and the relay C got
// no allocation, Prepare or set in the whole run. Once such a packet or a
// moved counter is shown, another state of the block or what C got fails
// it, and badGrants and unwindowed fail it by themselves. No such packet, a
// quarantine without the moved counter, incomplete evidence, or a row 20 or
// last event of the quiet window's process that does not come staleWatch
// after the window's start voids it. Without the window, the moved counter
// stands for its start.
func StaleQuarantine(dir string) (g1.Observation, error) {
	const kind = "x04-stale-quarantine"
	var h struct{ Block, New, OldEpoch string }
	if err := g2.ReadJSON(dir, "handover.json", &h); err != nil {
		return g1.Observation{}, err
	}
	if h.Block == "" || h.New == "" || h.OldEpoch == "" {
		return g1.Observation{}, errors.New("handover.json names no block, no claim of C or no epoch of A")
	}
	record, errR := workerRecord(dir)
	fails := badGrants(record, h.Block)
	var voids, got []string // got is what C got
	var moved time.Time
	for _, e := range record {
		var d struct{ Block, Epoch, Claim string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "prepare-result" && d.Claim == h.New:
			got = append(got, fmt.Sprintf("worker-a had a Prepare of claim %s in event %d of process %s", h.New, e.Seq, e.Process))
		case e.Kind == "quiet-moved" && d.Block == h.Block && d.Epoch == h.OldEpoch && moved.IsZero():
			moved = time.Unix(0, e.Realtime)
		}
	}
	after, _ := leftCleaning(record, h.Block, h.OldEpoch)
	window, left := quietWindow(record, h.Block, h.OldEpoch)
	_, lost := g1.Whole(record)
	if errR != nil {
		lost = g0a.MaskText(dir, errR.Error())
		voids = append(voids, lost)
	} else if lost != "" {
		voids = append(voids, "the record may lack an event: "+lost)
	} else if window.IsZero() && (moved.IsZero() || !sureUntil(record, h.Block, h.OldEpoch).After(moved.Add(staleWatch))) {
		lost = "the record has no quiet window of A's epoch" // so its end is not known
	} else if !window.IsZero() && !sureUntil(record, h.Block, h.OldEpoch).After(window.Add(staleWatch)) {
		lost = fmt.Sprintf("the process of A's quiet window logged no event later than %s after its start", staleWatch)
		voids = append(voids, "the record ended too early: "+lost)
	}
	n, err := 0, error(nil)
	if window.IsZero() {
		voids = append(voids, "the record has no quiet window of A's epoch")
	} else if n, err = forged(dir, h.Block, window, left); err != nil {
		voids = append(voids, fmt.Sprintf("the forged packets are not all judged: %v", g0a.MaskText(dir, err.Error())))
	} else if n == 0 {
		voids = append(voids, fmt.Sprintf("no forged packet reached %s in A's quiet window", h.Block))
	}
	other := slices.ContainsFunc(after, func(s string) bool { return s != "Quarantined" })
	switch {
	case n == 0 && moved.IsZero(): // nothing asked for a quarantine
	// What the record lacks may be the quarantine.
	case other || len(after) == 0 && lost == "":
		fails = append(fails, fmt.Sprintf("after %d forged packets in A's quiet window %s went from Cleaning to %q, not to Quarantined alone", n, h.Block, after))
	case moved.IsZero() && len(after) > 0:
		voids = append(voids, fmt.Sprintf("%s was quarantined, but not because its counter had moved", h.Block))
	}
	f, v := stillWaits(dir, h.New, window)
	voids = append(voids, v...)
	// Without either, block 1 may rightly have gone to C.
	if n > 0 || !moved.IsZero() {
		fails = slices.Concat(fails, got, f)
	}
	fails = append(fails, unwindowed(record, h.Block)...)
	return g1.NewObservation(kind, fails, voids), nil
}

// unwindowed returns a failure for each Cleaning after Draining that block
// left for Cooling or Available without a quiet window. The process that
// logged the Cleaning must have logged the move too, with no event lost
// between them. The Cleaning of a relay that never served has no window.
func unwindowed(record []events.Event, block string) (fails []string) {
	var cleaner events.Event // the last event since the Cleaning
	for _, e := range record {
		if e.Process == cleaner.Process && e.Seq == cleaner.Seq+1 {
			cleaner = e
		} else {
			cleaner = events.Event{}
		}
		var d struct{ Block, From, To string }
		if json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		switch {
		case e.Kind == "block-state" && d.From == "Draining" && d.To == "Cleaning":
			cleaner = e
		case e.Kind == "block-state" && cleaner.Process != "" && (d.To == "Cooling" || d.To == "Available"):
			fails = append(fails, fmt.Sprintf("%s went from Cleaning to %s in event %d of process %s without a quiet window", block, d.To, e.Seq, e.Process))
			cleaner = events.Event{}
		case e.Kind == "block-state" || e.Kind == "quiet-window":
			cleaner = events.Event{}
		}
	}
	return fails
}

// quietWindow returns when the first quiet window of epoch in record
// began and when block left that Cleaning, or staleWatch later if record
// does not show that. to is never later than sureUntil, and from is zero
// without a window.
func quietWindow(record []events.Event, block, epoch string) (from, to time.Time) {
	for _, e := range record {
		var d struct {
			Block, Epoch string
			Start        int64
		}
		if e.Kind == "quiet-window" && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.Epoch == epoch {
			from = time.Unix(0, windowStart(e, d.Start))
			break
		}
	}
	if _, to = leftCleaning(record, block, epoch); to.IsZero() {
		to = from.Add(staleWatch)
	}
	if sure := sureUntil(record, block, epoch); sure.Before(to) {
		to = sure
	}
	return from, to
}

// inUse are the states in which a relay has a block.
var inUse = []string{"Prepared", "Starting", "Serving", "Draining"}

// leftCleaning returns the states that block took after the Cleaning of
// epoch, and when it took the first one after epoch's first quiet window
// or moved counter in record. That Cleaning is the first since a relay
// last had block, or block was last Available, before that window or counter.
// If record lacks it, the state after it still shows it.
func leftCleaning(record []events.Event, block, epoch string) (after []string, at time.Time) {
	cleaned, quiet, last := false, false, ""
	for _, e := range record {
		var d struct{ Block, Epoch, From, To string }
		if json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if quiet && at.IsZero() && last == "Available" && d.From == "Cleaning" {
			after = nil // of an earlier cycle: the record lacks how this one began
		}
		if e.Kind == "block-state" {
			last = d.To
		}
		switch {
		case e.Kind == "quiet-window" || e.Kind == "quiet-moved":
			quiet = quiet || d.Epoch == epoch
		case e.Kind != "block-state":
		case !quiet && (slices.Contains(inUse, d.From) || slices.Contains(inUse, d.To)):
			cleaned, after = d.To == "Cleaning", nil
		case !cleaned && d.To == "Cleaning":
			cleaned = true
		case cleaned || d.From == "Cleaning":
			if cleaned = true; quiet && at.IsZero() {
				at = time.Unix(0, e.Realtime)
			}
			after = append(after, d.To)
		}
	}
	return after, at
}

// sureUntil returns the time of the last event, before any gap, of the
// process that logged epoch's first quiet window of block, or its moved
// counter if record lacks the window.
func sureUntil(record []events.Event, block, epoch string) time.Time {
	var last events.Event
	for _, kind := range []string{"quiet-window", "quiet-moved"} {
		for _, e := range record {
			var d struct{ Block, Epoch string }
			if e.Process == last.Process && e.Seq == last.Seq+1 ||
				last.Process == "" && e.Kind == kind && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.Epoch == epoch {
				last = e
			}
		}
		if last.Process != "" {
			break
		}
	}
	return time.Unix(0, last.Realtime)
}

// forged returns how many packets of forge.txt worker-a's tap shows from
// ua-b's RTP port to block's media range between from and to. With an
// error there may be more.
func forged(dir, block string, from, to time.Time) (int, error) {
	entry, err := mediaBlock(dir, block)
	if err != nil {
		return 0, err
	}
	b, err := topology.G0b().UA("ua-b")
	if err != nil {
		return 0, err
	}
	lines, err := os.ReadFile(filepath.Join(dir, "forge.txt"))
	if err != nil {
		return 0, err
	}
	var bad error
	if !bytes.HasSuffix(lines, []byte("\n")) {
		bad = errors.New("forge.txt ends within a line")
	}
	type packet struct {
		seq uint16
		ts  uint32
	}
	sent := map[packet]bool{}
	for line := range strings.Lines(string(lines)) {
		if strings.HasPrefix(line, "# ") {
			continue // the driver's line of forge's PID
		}
		var p packet
		var ns int64
		if _, err := fmt.Sscanf(line, "sent %d %d %d", &p.seq, &p.ts, &ns); err != nil {
			bad = fmt.Errorf("forge.txt: %q: %w", line, err)
			continue
		}
		sent[p] = true
	}
	udps, _, err := capture.ReadUDP(filepath.Join(dir, "capture", workerTap+".pcap"))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range udps {
		if u.Src.Addr() == b.IP && u.Src.Port() == b.RTPPort && inMedia(entry, u.Dst) && len(u.Payload) >= 8 &&
			!u.At.Before(from) && !u.At.After(to) && sent[packet{binary.BigEndian.Uint16(u.Payload[2:]), binary.BigEndian.Uint32(u.Payload[4:])}] {
			n++
		}
	}
	return n, bad
}

// stillWaits judges that claim got no allocation and no set in the whole
// run, and that the driver's row 20 came at least staleWatch after
// window.
func stillWaits(dir, claim string, window time.Time) (fails, voids []string) {
	steps, at, err := stepTimes(dir)
	switch i := slices.Index(steps, "row 20"); {
	case err != nil:
		voids = append(voids, fmt.Sprintf("the end of the watch of C is not known: %v", g0a.MaskText(dir, err.Error())))
	case i < 0:
		voids = append(voids, "steps.txt has no row 20")
	case at[i].Sub(window) < staleWatch:
		voids = append(voids, fmt.Sprintf("C was watched for %s from the start of A's quiet window, less than %s", at[i].Sub(window), staleWatch))
	}
	claims, err := g1.Watched[resourceapi.ResourceClaim](filepath.Join(dir, "watch-resourceclaims.json"))
	sets, errS := g1.Watched[v1alpha1.SetAuthority](filepath.Join(dir, "watch-setauthorities.json"))
	_, errC := os.Stat(filepath.Join(dir, "watch-resourceclaims.whole"))
	_, errW := os.Stat(filepath.Join(dir, "watch-setauthorities.whole"))
	// A watch cut short voids, but what it shows still fails.
	if err := errors.Join(err, errS, errC, errW); err != nil {
		voids = append(voids, fmt.Sprintf("the watch of the claims or of the sets is not whole: %v", g0a.MaskText(dir, err.Error())))
	}
	seen, allocated := false, false
	for _, c := range claims {
		if string(c.UID) == claim {
			seen, allocated = true, allocated || c.Status.Allocation != nil
		}
	}
	if !seen {
		voids = append(voids, fmt.Sprintf("the watch never showed claim %s", claim))
	}
	if allocated {
		fails = append(fails, fmt.Sprintf("claim %s got an allocation", claim))
	}
	if len(sets) == 0 {
		voids = append(voids, "the watch never showed a set")
	}
	if i := slices.IndexFunc(sets, func(s v1alpha1.SetAuthority) bool { return s.Spec.ClaimUID == claim }); i >= 0 {
		fails = append(fails, fmt.Sprintf("set %d got claim %s", sets[i].Spec.SetID, claim))
	}
	return fails, voids
}
