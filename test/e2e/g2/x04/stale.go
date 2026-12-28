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

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// staleWatch is how long after the start of A's quiet window a forged
// packet counts while the block stays in Cleaning: Cleaning may last
// 120 s, its deadline, and Cooling takes 30 s.
const staleWatch = 150 * time.Second

// StaleQuarantine judges x04-stale-quarantine: a packet that forge.txt
// says was sent from ua-b's port reached A's media range in A's quiet
// window, and the block then went from Cleaning to Quarantined because
// its counter had moved, never to Cooling or Available. Another state
// fails it once such a packet or a moved counter is shown. No such packet,
// a quarantine without the moved counter, incomplete evidence or a record
// that ends before staleWatch does voids it, and it is void until it
// judges that C still waits.
func StaleQuarantine(dir string) (g1.Observation, error) {
	const kind = "x04-stale-quarantine"
	var h struct{ Block, OldEpoch string }
	if err := g2.ReadJSON(dir, "handover.json", &h); err != nil {
		return g1.Observation{}, err
	}
	if h.Block == "" || h.OldEpoch == "" {
		return g1.Observation{}, errors.New("handover.json names no block or no epoch of A")
	}
	record, err := workerRecord(dir)
	if err != nil {
		return g1.Observation{}, err
	}
	var fails, voids []string
	var window, moved, left time.Time
	var after []string // the block's states after its first Cleaning
	cleaned := false
	for _, e := range record {
		var d struct {
			Block, Epoch, To string
			Start            int64
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		at := time.Unix(0, e.Realtime)
		switch {
		case d.Block != h.Block:
		case e.Kind == "quiet-window" && d.Epoch == h.OldEpoch && window.IsZero():
			window = time.Unix(0, windowStart(e, d.Start))
		case e.Kind == "quiet-moved" && d.Epoch == h.OldEpoch && moved.IsZero():
			moved = at
		case e.Kind == "block-state" && d.To == "Cleaning" && !cleaned:
			cleaned = true
		case e.Kind == "block-state" && cleaned:
			after = append(after, d.To)
			if left.IsZero() {
				left = at
			}
		}
	}
	end := window.Add(staleWatch)
	_, lost := g1.Whole(record)
	if lost != "" {
		voids = append(voids, "the record may lack an event: "+lost)
	} else if endedBefore(record, end) {
		lost = fmt.Sprintf("it has no event later than %s after the start of A's quiet window", staleWatch)
		voids = append(voids, "the record ended too early: "+lost)
	}
	if left.IsZero() {
		left = end
	}
	n := 0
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
	voids = append(voids, "whether C still waits is not judged yet")
	return g1.NewObservation(kind, fails, voids), nil
}

// forged returns how many packets of forge.txt worker-a's tap shows from
// ua-b's RTP port to block's media range between from and to. With an
// error there may be more.
func forged(dir, block string, from, to time.Time) (int, error) {
	first, last, err := mediaRange(dir, block)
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
		if u.Src.Addr() == b.IP && u.Src.Port() == b.RTPPort && int64(u.Dst.Port()) >= first && int64(u.Dst.Port()) <= last && len(u.Payload) >= 8 &&
			!u.At.Before(from) && !u.At.After(to) && sent[packet{binary.BigEndian.Uint16(u.Payload[2:]), binary.BigEndian.Uint32(u.Payload[4:])}] {
			n++
		}
	}
	return n, bad
}
