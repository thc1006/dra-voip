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
	"path/filepath"
	"slices"
	"testing"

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
	for _, tc := range []struct {
		name   string
		record []events.Event
		udps   []capture.UDP
		files  map[string]string // in place of the run's
		want   string
	}{
		{"quarantined", run, packet, nil, "void whether C still waits"},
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
		{"no moved counter", append(slices.Clone(window), state(3, 115, "Quarantined")), packet, nil, "void b-1 was quarantined, but not because"},
		{"no window", []events.Event{cleaningAt(1, 100), state(2, 115, "Quarantined")}, packet, nil, "void the record has no quiet window"},
		{"an event lost", append(slices.Clone(moves), state(5, 115.1, "Quarantined")), packet, nil, "void the record may lack an event"},
		{"forge.txt not whole", run, packet, map[string]string{"forge.txt": "sent 7 11"}, "void the forged packets are not all judged"},
		{"forge.txt cut in its last number", run, packet, map[string]string{"forge.txt": "sent 7 1120 2"}, "void the forged packets are not all judged: forge.txt ends within a line"},
		{"a broken line in forge.txt, then Cooling", append(slices.Clone(moves), state(4, 140, "Cooling")), packet, map[string]string{"forge.txt": "sent 6\nsent 7 1120 2\n"}, "fail after 1 forged packets"},
		{"no media range", run, packet, map[string]string{"endpointownerships.json": `{"items": []}`}, "void the forged packets are not all judged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The record goes on past the watch of C.
			dir := isolationRun(t, append(slices.Clone(tc.record), event(tc.record[len(tc.record)-1].Seq+1, 260, "external-lock", "{}")), tc.udps)
			files := map[string]string{"forge.txt": "# pid 5 77\nsent 6 960 1\nsent 7 1120 2\n"}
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
}
