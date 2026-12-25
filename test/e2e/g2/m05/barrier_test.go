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

package m05

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// Lines of R's log as in a kind run of M10, with c5's Call-ID: c5's
// delete and the deletion RTPengine schedules, a list, c5's drop 30 s
// later, the gate's last list, the drain's end, and RTPengine's shutdown
// after it; and drops of c1, and of c5 in or after the last list's
// microsecond, and a query; and a drop and a list in adjacent seconds.
const (
	c5Delete    = `[1797839151.310034] INFO: [m05c5-a]: [control] Received command 'delete' from 127.0.0.1:57944`
	c5Scheduled = `[1797839151.310272] INFO: [m05c5-a]: [core] Scheduling deletion of entire call in 30 seconds`
	earlyList   = `[1797839170.726211] INFO: [control] Received command 'list' from 127.0.0.1:57944`
	c5Stats     = `[1797839182.243880] INFO: [m05c5-a]: [core] Final packet stats:`
	c5Tag       = `[1797839182.243896] INFO: [m05c5-a]: [core] --- Tag 'gsxT-8yBoF3tghLMBIC2VhjQzmIJ7RYA', created 2:31 ago for branch ''`
	lastList    = `[1797839182.756367] INFO: [control] Received command 'list' from 127.0.0.1:57944`
	drained     = `time=2026-12-21T07:46:22.758Z level=INFO msg=drained epoch=e1 seq=7`
	shutdown    = `[1797839183.522979] INFO: [core] Version mr26.0.1.30 git-b72a11e868e8a462c84d1129c0b741b752465639 shutting down`
	otherStats  = `[1797839182.243880] INFO: [m05c1-a]: [core] Final packet stats:`
	lateStats   = `[1797839182.756368] INFO: [m05c5-a]: [core] Final packet stats:`
	sameStats   = `[1797839182.756367] INFO: [m05c5-a]: [core] Final packet stats:`
	query       = `[1797839182.900000] INFO: [m05c1-a]: [control] Received command 'query' from 127.0.0.1:57944`
	edgeStats   = `[1797839181.700281] INFO: [m05c5-a]: [core] Final packet stats:`
	edgeList    = `[1797839182.023392] INFO: [control] Received command 'list' from 127.0.0.1:57944`
)

func TestM05C5Dropped(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		fail  string
	}{
		{"dropped before the last list", []string{c5Delete, c5Scheduled, c5Stats, c5Tag, lastList, drained, shutdown}, ""},
		{"dropped between two lists", []string{c5Delete, c5Scheduled, earlyList, c5Stats, lastList, drained}, ""},
		{"dropped in the second before the last list", []string{c5Delete, c5Scheduled, edgeStats, edgeList, drained}, ""},
		{"dropped after the last list", []string{c5Delete, c5Scheduled, lastList, lateStats, drained}, "not before the gate's last list"},
		{"dropped in the last list's microsecond", []string{c5Delete, c5Scheduled, lastList, sameStats, drained}, "not before the gate's last list"},
		{"dropped after the last list, before a query", []string{c5Delete, c5Scheduled, lastList, lateStats, query, drained}, "not before the gate's last list"},
		{"not dropped", []string{c5Delete, c5Scheduled, lastList, drained}, "not before the gate's last list"},
		{"another call dropped", []string{c5Delete, c5Scheduled, otherStats, lastList, drained}, "not before the gate's last list"},
		{"RTPengine shut down first", []string{c5Delete, c5Scheduled, c5Stats, lastList, shutdown, drained}, "shut down before the drain ended"},
	} {
		log := []byte(strings.Join(tc.lines, "\n") + "\n")
		want(t, tc.name, "m05-c5-dropped", dropped(call{ids: []string{"m05c5-a"}}, log, "e1", false), "fail", tc.fail)
	}
	for name, last := range map[string]string{"a log cut short": lastList, "a drained line of another epoch": strings.Replace(drained, "e1", "e2", 1)} {
		log := []byte(strings.Join([]string{c5Delete, c5Scheduled, c5Stats, last}, "\n") + "\n")
		want(t, name, "m05-c5-dropped", dropped(call{ids: []string{"m05c5-a"}}, log, "e1", false), "void", "no drained line of epoch e1")
	}
	log := []byte(strings.Join([]string{c5Stats, lastList, shutdown}, "\n") + "\n")
	if o := dropped(call{ids: []string{"m05c5-a"}}, log, "e1", false); o.Result != "fail" {
		t.Errorf("RTPengine shut down, no drained line: %+v, want fail", o)
	}
}

func TestM05Drain(t *testing.T) {
	want(t, "in order", "m05-drain", drain(nil, nil, nil), "fail", "")
	want(t, "no drain complete", "m05-drain", drain(errors.New("no drain complete"), nil, nil), "void", "no drain complete")
	quarantined := errors.Join(errors.New("block b1 went from Draining to Quarantined"), errors.New("BlockQuarantine q1 names block b1"))
	o := drain(nil, quarantined, errors.New("journal: not sealed"))
	if r := fmt.Sprint(o.Reasons); o.Kind != "m05-drain" || o.Result != "fail" || len(o.Reasons) != 3 || !strings.Contains(r, "to Quarantined") ||
		!strings.Contains(r, "names block b1") || !strings.Contains(r, "not sealed") {
		t.Errorf("drain of a quarantined block, out of order = %+v, want 3 fails, one a line", o)
	}
}

func TestM05Unended(t *testing.T) {
	step8 := []gatefault.HoldEvent{{What: "trigger 8"}, {What: "action 8"}}
	of := func(kind journal.Kind, id, result string) []journal.Record {
		return []journal.Record{{Kind: kind, ID: id, CallID: "m05c1-a", Result: result}}
	}
	for _, tc := range []struct {
		name    string
		trigger []gatefault.HoldEvent
		l       gatefault.Late
		want    string
	}{
		{"no action 8", step8[:1], gatefault.Late{Journal: of(journal.Gone, "", "")}, "did not wait"},
		{"accepted by RTPengine only", step8, gatefault.Late{Journal: of(journal.Reply, "r1", "ok")}, `waits for ["m05c1-a"]`},
		{"R's own delete refused", step8, gatefault.Late{Journal: of(journal.Reply, "", "error")}, `waits for ["m05c1-a"]`},
		{"R's own delete accepted", step8, gatefault.Late{Journal: of(journal.Reply, "", "ok")}, ""},
		{"gone", step8, gatefault.Late{Journal: of(journal.Gone, "", "")}, ""},
		{"dropped", step8, gatefault.Late{Journal: of(journal.Dropped, "", "")}, ""},
		{"tombstone", step8, gatefault.Late{Journal: of(journal.TombstoneSet, "", "")}, ""},
		{"deleted by Kamailio", step8, gatefault.Late{Gate: []capture.UDP{ngDatagram(80, "R", "1_4", "delete", "m05c1-a")}}, ""},
		{"deleted at RTPengine", step8, late(nil, []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"command": "delete", "call-id": "m05c1-a"}}}), ""},
		{"offered to RTPengine", step8, late(nil, []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"command": "offer", "call-id": "m05c1-a"}}}), `waits for ["m05c1-a"]`},
		{"another call deleted", step8, gatefault.Late{Gate: []capture.UDP{ngDatagram(55, "R", "2_3", "delete", "m05c2-a")}}, `waits for ["m05c1-a"]`},
	} {
		if err := unended(tc.trigger, tc.l, []string{"m05c1-a"}); (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: unended() = %v, want %q in it", tc.name, err, tc.want)
		}
	}
}
