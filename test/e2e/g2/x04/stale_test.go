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
	"encoding/binary"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// forgedAt is a packet from src with sequence number seq and timestamp
// 160 times that, sec seconds after boot.
func forgedAt(sec float64, src, dst string, seq uint16) capture.UDP {
	u := udp(sec, src, dst)
	u.Payload = make([]byte, 172)
	binary.BigEndian.PutUint16(u.Payload[2:], seq)
	binary.BigEndian.PutUint32(u.Payload[4:], 160*uint32(seq))
	return u
}

func TestStaleQuarantine(t *testing.T) {
	const from, to = "10.77.0.22:4000", "10.77.0.11:20000"
	state := func(seq uint64, sec float64, to string) events.Event {
		return event(seq, sec, "block-state", fmt.Sprintf(`{"block": "b-1", "to": %q}`, to))
	}
	// The window starts at 109 s, a packet comes at 112 s, and the node
	// reads the counter at 115 s.
	window := []events.Event{cleaningAt(1, 100), windowAt(2, 110, epochA)}
	moves := append(slices.Clone(window), event(3, 115, "quiet-moved", `{"block": "b-1", "epoch": "`+epochA+`"}`))
	run := append(slices.Clone(moves), state(4, 115.1, "Quarantined"))
	packet := []capture.UDP{forgedAt(112, from, to, 7)}
	pending := claimEvent(claimA, "b-1") + claimEvent("c", "")
	row20 := func(sec float64) string { return at(sec).Format(time.RFC3339Nano) + " row 20\n" }
	sa := `{"type": "MODIFIED", "object": {"spec": {"setID": 1, "claimUID": "` + claimA + `"}}}` + "\n"
	// past is r and an event after the watch of C.
	past := func(r []events.Event) []events.Event {
		return append(slices.Clone(r), event(r[len(r)-1].Seq+1, 260, "external-lock", "{}"))
	}
	left := func(sec float64, to string) events.Event {
		return event(0, sec, "block-state", fmt.Sprintf(`{"block": "b-1", "from": "Cleaning", "to": %q}`, to))
	}
	number := func(r ...events.Event) []events.Event {
		r = slices.Clone(r)
		for i := range r {
			r[i].Seq = uint64(i + 1)
		}
		return r
	}
	// again is r after an earlier cycle of the block.
	again := func(r []events.Event) []events.Event {
		return number(append([]events.Event{state(0, 50, "Cleaning"), state(0, 60, "Cooling"), state(0, 90, "Available"), state(0, 95, "Prepared")}, r...)...)
	}
	// unserved is run after the cycle of a relay that ended in state from.
	unserved := func(from string) []events.Event {
		return number(append([]events.Event{event(0, 50, "block-state", fmt.Sprintf(`{"block": "b-1", "from": %q, "to": "Cleaning"}`, from)),
			state(0, 60, "Cooling"), state(0, 90, "Available"), state(0, 95, "Prepared")}, run...)...)
	}
	// next is r after the log of an earlier process with a whole cycle.
	next := func(r ...events.Event) []events.Event {
		p0 := number(append(again(nil), event(0, 96, "stop", "{}"))...)
		for i := range p0 {
			p0[i] = moved(p0[i], "p0", p0[i].BootID)
		}
		return append(p0, number(r...)...)
	}
	for _, tc := range []struct {
		name   string
		record []events.Event
		udps   []capture.UDP
		files  map[string]string // in place of the run's
		want   string
	}{
		{"quarantined", run, packet, nil, "holds"},
		{"Available again", append(slices.Clone(window), state(3, 140, "Cooling"), state(4, 170, "Available")), packet, nil, "fail after 1 forged packets"},
		{"Cooling, then quarantined", append(slices.Clone(moves), state(4, 140, "Cooling"), state(5, 141, "Quarantined")), packet, nil, "fail after 1 forged packets"},
		{"still Cleaning", window, packet, nil, "fail after 1 forged packets"},
		{"no packet", run, nil, nil, "void no forged packet reached b-1"},
		{"a packet before the window", run, []capture.UDP{forgedAt(108.9, from, to, 7)}, nil, "void no forged packet"},
		{"a packet in an earlier epoch's window", []events.Event{cleaningAt(1, 90), windowAt(2, 92, "e0"), windowAt(3, 110, epochA),
			event(4, 115, "quiet-moved", `{"block": "b-1", "epoch": "`+epochA+`"}`), state(5, 115.1, "Quarantined")}, []capture.UDP{forgedAt(95, from, to, 7)}, nil, "void no forged packet"},
		{"a packet after the quarantine", run, []capture.UDP{forgedAt(115.2, from, to, 7)}, nil, "void no forged packet"},
		{"a packet that forge did not send", run, []capture.UDP{forgedAt(112, from, to, 8)}, nil, "void no forged packet"},
		{"a packet from ua-a", run, []capture.UDP{forgedAt(112, "10.77.0.21:4000", to, 7)}, nil, "void no forged packet"},
		{"a packet from another port", run, []capture.UDP{forgedAt(112, "10.77.0.22:4100", to, 7)}, nil, "void no forged packet"},
		{"a packet to block 2", run, []capture.UDP{forgedAt(112, from, "10.77.0.11:20004", 7)}, nil, "void no forged packet"},
		{"the counter moved, no packet, Available again", append(slices.Clone(moves), state(4, 140, "Cooling"), state(5, 170, "Available")), nil, nil, "fail after 0 forged packets"},
		{"no packet and Available again", append(slices.Clone(window), state(3, 140, "Cooling"), state(4, 170, "Available")), nil, nil, "void no forged packet"},
		{"a packet in Cooling only", append(slices.Clone(window), state(3, 140, "Cooling"), state(4, 143, "Quarantined")), []capture.UDP{forgedAt(142, from, to, 7)}, nil, "void no forged packet"},
		{"the quarantine lost", append(slices.Clone(moves), event(5, 200, "heartbeat", `{}`)), packet, nil, "void the record may lack an event"},
		{"an event lost, then Cooling", append(slices.Clone(moves), state(5, 140, "Cooling")), packet, nil, "fail after 1 forged packets"},
		{"Cooling lost, a packet before Available", append(slices.Clone(window), state(4, 170, "Available")), []capture.UDP{forgedAt(142, from, to, 7)}, nil, "void the record may lack an event"},
		{"no moved counter", append(slices.Clone(window), state(3, 115, "Quarantined")), packet, nil, "void b-1 was quarantined, but not because"},
		{"an earlier cycle in the log", again(run), packet, nil, "holds"},
		{"an earlier cycle in the log, then Cooling", again(append(slices.Clone(moves), state(4, 140, "Cooling"))), packet, nil, "fail after 1 forged packets"},
		{"an earlier cycle with its own window", number(append([]events.Event{state(0, 50, "Cleaning"), windowAt(0, 52, "e0"), state(0, 60, "Cooling"), state(0, 90, "Available"), state(0, 95, "Prepared")}, run...)...), packet, nil, "holds"},
		{"an earlier cycle in the log before, no Cleaning", next(moves[1], moves[2], left(115.1, "Quarantined")), packet, nil, "holds"},
		{"an earlier cycle in the log before, no relay's state", append(next()[:3:3], append([]events.Event{moved(event(4, 91, "stop", "{}"), "p0", "b1")}, run...)...), packet, nil, "holds"},
		{"an earlier cycle, then the quarantine alone", append(next()[:3:3], append([]events.Event{moved(event(4, 91, "stop", "{}"), "p0", "b1")},
			number(moves[1], moves[2], left(115.1, "Quarantined"))...)...), packet, nil, "holds"},
		{"an earlier cycle, then Cooling alone", append(next()[:3:3], append([]events.Event{moved(event(4, 91, "stop", "{}"), "p0", "b1")},
			number(moves[1], moves[2], left(140, "Cooling"))...)...), packet, nil, "fail after 1 forged packets"},
		{"an earlier cycle without its stop, then the quarantine alone", append(next()[:3:3], number(moves[1], moves[2], left(115.1, "Quarantined"))...), packet, nil,
			"void the record may lack an event"},
		{"an earlier cycle, the Cleaning lost", slices.Delete(again(run), 4, 5), packet, nil, "void the record may lack an event"},
		{"Cooling and Cleaning again before the window", number(window[0], state(0, 103, "Cooling"), state(0, 105, "Cleaning"), moves[1], moves[2], state(0, 115.1, "Quarantined")), packet, nil, "fail after 1 forged packets"},
		{"Cooling and Cleaning again before the window, then Available", number(window[0], state(0, 103, "Cooling"), state(0, 105, "Cleaning"), moves[1], state(0, 140, "Cooling"), state(0, 170, "Available")), packet, nil, "fail after 1 forged packets"},
		{"in use again before the window", number(window[0], left(103, "Serving"), state(0, 104, "Draining"), state(0, 105, "Cleaning"), moves[1], moves[2], state(0, 115.1, "Quarantined")), packet, nil,
			"fail b-1 went from Cleaning to Serving in event 2"},
		{"the window again after the packet", number(window[0], window[1], restartAt(0, 114, epochA, "counter"), moves[2], state(0, 115.1, "Quarantined")), packet, nil, "holds"},
		{"no Cleaning", number(moves[1], moves[2], left(115.1, "Quarantined")), packet, nil, "holds"},
		{"no Cleaning, then Cooling", number(moves[1], moves[2], left(140, "Cooling")), packet, nil, "fail after 1 forged packets"},
		{"no Cleaning and no window", number(moves[2], left(115.1, "Quarantined")), packet, nil, "void the record has no quiet window"},
		{"no Cleaning and no window, then Cooling", number(moves[2], left(140, "Cooling")), packet, nil, "fail after 0 forged packets"},
		{"no window, still Cleaning", number(moves[2]), packet, nil, "void the record has no quiet window"},
		{"no window, still Cleaning 155 s after the counter moved", number(event(0, 105, "quiet-moved", `{"block": "b-1", "epoch": "`+epochA+`"}`)), nil, nil, "fail after 0 forged packets"},
		{"Cooling without a window", number(window[0], state(0, 115, "Cooling"), state(0, 145, "Available")), packet, nil, "fail b-1 went from Cleaning to Cooling in event 2 of process p1 without a quiet window"},
		{"Cooling without a window, an event lost", append(number(window[0]), state(3, 115, "Cooling")), packet, nil, "void the record may lack an event"},
		{"Cooling in the next process, its first events lost", append([]events.Event{moved(number(window[0])[0], "p0", "b1"), moved(event(2, 101, "stop", "{}"), "p0", "b1")}, state(3, 115, "Cooling")), packet, nil, "void "},
		{"an earlier relay ended Prepared, no window", unserved("Prepared"), packet, nil, "holds"},
		{"an earlier relay ended Starting, no window", unserved("Starting"), packet, nil, "holds"},
		{"the counter moved in one process, the window in the next", []events.Event{moved(cleaningAt(1, 90), "p0", "b1"),
			moved(event(2, 95, "quiet-moved", `{"block": "b-1", "epoch": "`+epochA+`"}`), "p0", "b1"), moved(event(3, 96, "stop", "{}"), "p0", "b1"), windowAt(1, 110, epochA)}, nil, nil, "fail after 0 forged packets"},
		{"no window, cleaned again after the next relay", number(window[0], moves[2], left(140, "Cooling"), state(0, 170, "Available"), state(0, 175, "Prepared"), state(0, 180, "Cleaning")), nil, nil, "fail after 0 forged packets"},
		{"the counter of another epoch moved, C allocated", append(slices.Clone(window), event(3, 115, "quiet-moved", `{"block": "b-1", "epoch": "e0"}`), state(4, 140, "Cooling")), nil,
			map[string]string{"watch-resourceclaims.json": pending + claimEvent("c", "b-1")}, "void no forged packet"},
		{"no window", []events.Event{cleaningAt(1, 100), state(2, 115, "Quarantined")}, packet, nil, "void the record has no quiet window"},
		{"an event lost", append(slices.Clone(moves), state(5, 115.1, "Quarantined")), packet, nil, "void the record may lack an event"},
		{"C prepared", append(slices.Clone(run), event(5, 150, "prepare-result", `{"claim": "c", "error": "BlockNotAvailable: x"}`)), packet, nil, "fail worker-a had a Prepare of claim c"},
		{"C allocated", run, packet, map[string]string{"watch-resourceclaims.json": pending + claimEvent("c", "b-1") + claimEvent("c", "")}, "fail claim c got an allocation"},
		{"C not in the watch", run, packet, map[string]string{"watch-resourceclaims.json": claimEvent(claimA, "b-1")}, "void the watch never showed claim c"},
		{"C in a set", run, packet, map[string]string{"watch-setauthorities.json": sa + `{"object": {"spec": {"setID": 1, "claimUID": "c"}}}`}, "fail set 1 got claim c"},
		{"the sets' watch torn", run, packet, map[string]string{"watch-setauthorities.json": sa + "{"}, "void the watch of the claims or of the sets"},
		{"the claims' watch torn", run, packet, map[string]string{"watch-resourceclaims.json": pending + "{"}, "void the watch of the claims or of the sets"},
		{"watched for 149 s", run, packet, map[string]string{"steps.txt": row20(258)}, "void C was watched for 2m29s"},
		{"no row 20", run, packet, map[string]string{"steps.txt": at(500).Format(time.RFC3339Nano) + " row observe\n"}, "void steps.txt has no row 20"},
		{"C allocated, no forged packet", run[:2], nil, map[string]string{"watch-resourceclaims.json": pending + claimEvent("c", "b-1")}, "void no forged packet"},
		{"forge.txt not whole", run, packet, map[string]string{"forge.txt": "sent 7 11"}, "void the forged packets are not all judged"},
		{"forge.txt cut in its last number", run, packet, map[string]string{"forge.txt": "sent 7 1120 2"}, "void the forged packets are not all judged: forge.txt ends within a line"},
		{"a broken line in forge.txt, then Cooling", append(slices.Clone(moves), state(4, 140, "Cooling")), packet, map[string]string{"forge.txt": "sent 6\nsent 7 1120 2\n"}, "fail after 1 forged packets"},
		{"no media range", run, packet, map[string]string{"endpointownerships.json": `{"items": []}`}, "void the forged packets are not all judged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolationRun(t, past(tc.record), tc.udps)
			files := map[string]string{"forge.txt": "# pid 5 77\nsent 6 960 1\nsent 7 1120 2\n", "watch-resourceclaims.json": pending, "watch-resourceclaims.whole": "",
				"watch-setauthorities.json": sa, "watch-setauthorities.whole": "", "steps.txt": row20(259)}
			maps.Copy(files, tc.files)
			for name, b := range files {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): b})
			}
			if o, err := StaleQuarantine(dir); err != nil || !first(o, "x04-stale-quarantine", tc.want) {
				t.Errorf("StaleQuarantine() = %+v, %v; want %q", o, err, tc.want)
			}
		})
	}
	// A record that ended at 200 s may lack the quarantine, or what came
	// after it.
	for _, r := range [][]events.Event{window, run} {
		dir := isolationRun(t, append(slices.Clone(r), event(uint64(len(r)+1), 200, "external-lock", "{}")), packet)
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "forge.txt"): "sent 7 1120 2\n"})
		if o, err := StaleQuarantine(dir); err != nil || !first(o, "x04-stale-quarantine", "void the record ended too early") {
			t.Errorf("StaleQuarantine() of a record that ended early = %+v, %v; want void", o, err)
		}
	}
	// staleRun writes a run with the record r, in which C got got.
	staleRun := func(r []events.Event, got string) func() string {
		return func() string {
			dir := isolationRun(t, past(r), packet)
			for f, b := range map[string]string{"forge.txt": "sent 7 1120 2\n", "watch-resourceclaims.json": pending + got, "watch-setauthorities.json": sa, "steps.txt": row20(259),
				"watch-resourceclaims.whole": "", "watch-setauthorities.whole": ""} {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, f): b})
			}
			return dir
		}
	}
	files := []string{"forge.txt", "watch-resourceclaims.json", "watch-setauthorities.json", "steps.txt", "endpointownerships.json"}
	lackingFiles(t, staleRun(run, ""), StaleQuarantine, append(files, "handover.json", "capture/tap-lm-worker-a.pcap")...)
	stillFails(t, staleRun(append(slices.Clone(moves), state(4, 140, "Cooling")), ""), StaleQuarantine, files...)
	stillFails(t, staleRun(run, strings.Repeat(claimEvent("c", "b-1"), 4)), StaleQuarantine, files...)
	// A log without an event may be that of a process that quarantined the
	// block, but what another shows still fails.
	for _, log := range []string{"", events.Prefix + "{\n"} {
		for want, r := range map[string][]events.Event{"fail after 1 forged packets": append(slices.Clone(moves), state(4, 140, "Cooling")), "void node-worker-a-node-2.log has no event": window} {
			dir := staleRun(r, "")()
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "node-worker-a-node-2.log"): log})
			if o, err := StaleQuarantine(dir); err != nil || !first(o, "x04-stale-quarantine", want) {
				t.Errorf("StaleQuarantine() with a second log %q = %+v, %v; want %q", log, o, err, want)
			}
		}
	}
	// The process of the empty log may have ended Cleaning before the packet
	// at 142 s, unless the other process logged an event after it.
	for want, r := range map[string][]events.Event{"void node-worker-a-node-2.log has no event": window, "fail claim c got an allocation": past(window)} {
		dir := isolationRun(t, r, []capture.UDP{forgedAt(142, from, to, 7)})
		for f, b := range map[string]string{"forge.txt": "sent 7 1120 2\n", "watch-resourceclaims.json": pending + claimEvent("c", "b-1"), "node-worker-a-node-2.log": ""} {
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, f): b})
		}
		if o, err := StaleQuarantine(dir); err != nil || !first(o, "x04-stale-quarantine", want) {
			t.Errorf("StaleQuarantine() with a packet at 142 s and an empty log = %+v, %v; want %q", o, err, want)
		}
	}
	// Each watch must have run to the end.
	for _, f := range []string{"watch-resourceclaims.whole", "watch-setauthorities.whole"} {
		dir := staleRun(run, "")()
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
		if o, err := StaleQuarantine(dir); err != nil || !first(o, "x04-stale-quarantine", "void the watch of the claims or of the sets") {
			t.Errorf("StaleQuarantine() without %s = %+v, %v; want void", f, o, err)
		}
	}
}

// TestWindowMissingLog has the logs of p1 and p3, but not that of p2,
// which ran between them. Only a packet up to p1's last event counts.
func TestWindowMissingLog(t *testing.T) {
	p1 := []events.Event{cleaningAt(1, 100), windowAt(2, 110, epochA), event(3, 113, "stop", `{}`)}
	next := func(evs ...events.Event) []events.Event {
		for i := range evs {
			evs[i] = moved(evs[i], "p3", evs[i].BootID)
		}
		return append(slices.Clone(p1), append(evs, moved(event(uint64(len(evs)+1), 510, "heartbeat", `{}`), "p3", p1[0].BootID))...)
	}
	available := event(1, 170, "block-state", `{"block": "b-1", "from": "Cooling", "to": "Available"}`)
	for _, tc := range []struct {
		name          string
		record        []events.Event
		packet        float64
		planned, want string
	}{
		{"a packet after p1", next(available), 142, "void no BlockQuarantine of b-1, and no forged packet", "void the record ended too early"},
		{"a packet while p1 ran, then Available", next(available), 112, "fail no BlockQuarantine of b-1, which 1", "fail after 1 forged packets"},
		{"a packet while p1 ran, no later state", next(), 112, "fail no BlockQuarantine of b-1, which 1", "void the record ended too early"},
	} {
		dir := isolationRun(t, tc.record, []capture.UDP{forgedAt(tc.packet, "10.77.0.22:4000", "10.77.0.11:20000", 7)})
		writeState(t, dir, epochA, "PlannedEnd")
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "forge.txt"): "sent 7 1120 2\n",
			filepath.Join(dir, "watch-blockquarantines.json"): "", filepath.Join(dir, "watch-blockquarantines.whole"): ""})
		if o, err := PlannedEnd(dir, "stale-sender"); err != nil || !first(o, "x04-a-planned-end", tc.planned) {
			t.Errorf("PlannedEnd() with %s = %+v, %v; want %q", tc.name, o, err, tc.planned)
		}
		if o, err := StaleQuarantine(dir); err != nil || !first(o, "x04-stale-quarantine", tc.want) {
			t.Errorf("StaleQuarantine() with %s = %+v, %v; want %q", tc.name, o, err, tc.want)
		}
	}
}
