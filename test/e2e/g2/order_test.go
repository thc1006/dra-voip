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

package g2

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
)

// watchOf is a watch of RelayEpochs, re-1 in each of phases.
func watchOf(phases ...string) []byte {
	var b strings.Builder
	for _, p := range phases {
		j, _ := json.MarshalIndent(map[string]any{"type": "MODIFIED", "object": epochOf("re-1", "u1", "e1", p)}, "", "    ")
		b.Write(j)
		b.WriteString("\n")
	}
	return []byte(b.String())
}

// says reports whether err has want in it, or is nil for "".
func says(err error, want string) bool {
	return want == "" && err == nil || want != "" && err != nil && strings.Contains(err.Error(), want)
}

func TestOrdered(t *testing.T) {
	re := epochOf("re-1", "u1", "e1", "Ended")
	drained := "time=2026-12-17T12:00:40.000Z level=INFO msg=drained epoch=e1 seq=7\n"
	// An earlier relay drained the block before e1 was ready.
	record := []events.Event{at(moved("b0", "Draining", "Cleaning"), -time.Minute), ready("e1", "b0"), at(moved("b0", "Serving", "Draining"), 0), at(moved("b0", "Draining", "Cleaning"), 31*time.Second)}
	for _, tc := range []struct {
		name     string
		seq      uint64 // of the seal
		relayLog string
		watch    []byte
		want     string // in the fail; "" for none
		void     string // likewise
	}{
		{name: "passes", seq: 7, relayLog: drained, watch: watchOf("Registrable", "Registrable", "Draining", "DrainComplete", "Ended")},
		{name: "phases skipped", seq: 7, relayLog: drained, watch: watchOf("Registrable", "Ended")},
		{name: "phases out of order", seq: 7, relayLog: drained, watch: watchOf("Draining", "Registrable", "Ended"),
			want: "RelayEpoch re-1 went from Draining back to Registrable"},
		{name: "not ended", seq: 7, relayLog: drained, watch: watchOf("Registrable", "Draining"), want: `went through ["Registrable" "Draining"] in the watch, want Ended last`},
		{name: "another seal", seq: 8, relayLog: drained, watch: watchOf("Ended"),
			want: "the relay reported its drain complete at seq 7, but the journal's seal is at seq 8"},
		{name: "no drain complete", seq: 7, relayLog: "time=2026-12-17T12:00:20.000Z level=INFO msg=draining epoch=e1\n", watch: watchOf("Ended"),
			void: "the relay's log has no drain complete of epoch e1"},
		{name: "no drain complete, not ended", seq: 7, watch: watchOf("Draining"), want: "want Ended last", void: "no drain complete of epoch e1"},
		{name: "cleaning before the drain complete", seq: 7, relayLog: strings.Replace(drained, "12:00:40", "12:00:45", 1), watch: watchOf("Ended"),
			want: "block b0 went to Cleaning at 12:00:41, not after the drain complete at 12:00:45"},
		{name: "unreadable watch", seq: 7, relayLog: drained, watch: []byte("{]"), want: "the watch of RelayEpochs: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fail, void := Ordered(re, journal.Record{Kind: journal.Seal, Seq: tc.seq}, []byte(tc.relayLog), record, tc.watch)
			if !says(fail, tc.want) || !says(void, tc.void) {
				t.Errorf("Ordered() = %v, %v; want %q and %q in them", fail, void, tc.want, tc.void)
			}
		})
	}
}
