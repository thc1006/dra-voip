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
	"encoding/json"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// workerTap is labcap's capture of worker-a's media tap.
const workerTap = "tap-lm-worker-a"

// Isolation judges x04-a-c-isolation on workerTap in dir: no UDP from
// call a's RTP and RTCP ports on ua-a and ua-b to A's media range from
// the start of A's first quiet window on, and none from that range to
// those ports from A's block entering Cleaning on, which follows A's
// barrier. handoverOrder judges the block's way to C. In stale-sender,
// whose forge sends from ua-b's port and keeps the block from C, neither
// it nor the first part is judged. A capture that cannot be read or has
// holes, one started after the time it is judged from or ended before the
// driver's last step, a log of the node without an event, or an event
// after a lost one voids it, unless the rest fails it.
func Isolation(dir, variant string) (g1.Observation, error) {
	var h struct{ Block, Old, OldEpoch string }
	if err := g2.ReadJSON(dir, "handover.json", &h); err != nil {
		return g1.Observation{}, err
	}
	if h.Block == "" || h.OldEpoch == "" {
		return g1.Observation{}, fmt.Errorf("handover.json names no block, or no epoch of A")
	}
	record, errR := workerRecord(dir)
	b, err := mediaBlock(dir, h.Block)
	var udps []capture.UDP
	var st capture.Stats
	if err == nil {
		udps, st, err = capture.ReadUDP(filepath.Join(dir, "capture", workerTap+".pcap"))
	}
	if err != nil {
		udps = nil // the record still counts
	}
	cr, voids := g2.CaptureHoles(dir, workerTap, st)
	if err != nil {
		voids = append(voids, fmt.Sprintf("worker-a's tap is not judged: %v", g0a.MaskText(dir, err.Error())))
	}
	// Datagrams after a Cleaning or window that the other logs show still fail.
	if errR != nil {
		voids = append(voids, g0a.MaskText(dir, errR.Error()))
	}
	// The capture must run past the driver's last step.
	_, steps, err := stepTimes(dir)
	switch {
	case err != nil:
		voids = append(voids, fmt.Sprintf("the end of the run is not known: %v", g0a.MaskText(dir, err.Error())))
	case !cr.End.After(steps[len(steps)-1]):
		voids = append(voids, fmt.Sprintf("worker-a's tap ended at %s, not after the driver's last step", cr.End.Format(time.RFC3339Nano)))
	}
	var callA []netip.AddrPort
	for _, ua := range topology.G0b().UAs {
		if ua.Name == "ua-a" || ua.Name == "ua-b" {
			callA = append(callA, netip.AddrPortFrom(ua.IP, ua.RTPPort), netip.AddrPortFrom(ua.IP, ua.RTPPort+1))
		}
	}
	inA := func(a netip.AddrPort) bool { return slices.Contains(callA, a) }
	inRange := func(a netip.AddrPort) bool { return inMedia(b, a) }
	// A Cleaning or window after complete may stand in for a lost one.
	complete, lost := g1.Whole(record)
	var w, cleaning time.Time
	var wAt, cleaningAt int64
	var restart string
	turn, doubt := turnOf(record, h.Block, h.Old)
	for _, e := range turn {
		var d struct {
			Block, Epoch, To, Restart string
			Start                     int64
		}
		switch {
		case json.Unmarshal(e.Data, &d) != nil || d.Block != h.Block:
		case e.Kind == "block-state" && d.To == "Cleaning" && cleaning.IsZero():
			cleaning, cleaningAt = time.Unix(0, e.Realtime), e.Boottime
		case e.Kind == "quiet-window" && d.Epoch == h.OldEpoch && w.IsZero():
			// The window starts at boottime Start, before the event.
			w, wAt, restart = time.Unix(0, windowStart(e, d.Start)), e.Boottime, d.Restart
		}
	}
	// A window that restarted had an earlier one the record lost.
	var restarted string
	if restart != "first" {
		restarted = fmt.Sprintf("A's first recorded quiet window restarted after a %s change", restart)
	}
	var fails []string
	for _, p := range []struct {
		name, bad string
		from      time.Time
		at        int64 // the boottime of from's event
		skip      bool
		forbids   func(capture.UDP) bool
	}{
		{"the start of A's quiet window", restarted, w, wAt, variant == "stale-sender", func(u capture.UDP) bool { return inA(u.Src) && inRange(u.Dst) }},
		{"the Cleaning of A's block", doubt, cleaning, cleaningAt, false, func(u capture.UDP) bool { return inRange(u.Src) && inA(u.Dst) }},
	} {
		if p.skip {
			continue
		}
		if p.from.IsZero() {
			voids = append(voids, fmt.Sprintf("worker-a's record does not show %s", p.name))
			continue
		}
		// Each of these may miss a datagram, but what the capture shows
		// from p.from on is still forbidden.
		switch {
		case p.at > complete:
			voids = append(voids, fmt.Sprintf("%s comes after a lost event: %s", p.name, lost))
		case p.bad != "":
			voids = append(voids, p.bad)
		case cr.Start.After(p.from):
			voids = append(voids, fmt.Sprintf("worker-a's tap started at %s, after %s", cr.Start.Format(time.RFC3339Nano), p.name))
		}
		found := stray(udps, p.from, p.forbids, p.name)
		if doubt != "" && p.bad == doubt { // it may be another claim's Cleaning
			voids = append(voids, found...)
			continue
		}
		fails = append(fails, found...)
	}
	if variant != "stale-sender" {
		f, v := handoverOrder(record, h.Old, udps, h.Block, h.OldEpoch, inRange)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	return g1.NewObservation("x04-a-c-isolation", fails, voids), nil
}

// windowStart returns the realtime in ns of boottime start, which e, an
// event of a quiet window, names.
func windowStart(e events.Event, start int64) int64 { return e.Realtime - (e.Boottime - start) }

// mediaBlock returns block, with its address and media ports, from dir's
// endpointownerships.json.
func mediaBlock(dir, block string) (v1alpha1.BlockEntry, error) {
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return v1alpha1.BlockEntry{}, err
	}
	for _, eo := range eos.Items {
		if i := slices.IndexFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == block && b.MediaLast != 0 && b.AdvertisedIP != "" }); i >= 0 {
			return eo.Spec.Blocks[i], nil
		}
	}
	return v1alpha1.BlockEntry{}, fmt.Errorf("endpointownerships.json has no address and media range of %s", block)
}

// stray says how many of udps at or after from forbids, and names the
// first.
func stray(udps []capture.UDP, from time.Time, forbids func(capture.UDP) bool, after string) []string {
	n, first := 0, capture.UDP{}
	for _, u := range udps {
		if !u.At.Before(from) && forbids(u) {
			if n == 0 {
				first = u
			}
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return []string{fmt.Sprintf("worker-a's tap has %d datagrams between call a and A's media range after %s, the first from %s to %s at %s",
		n, after, first.Src, first.Dst, first.At.UTC().Format(time.RFC3339Nano))}
}
