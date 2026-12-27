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

package ng11

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// at is s seconds into a run whose admission closed at 10 s.
func at(s float64) time.Time {
	return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC).Add(time.Duration(s * float64(time.Second)))
}

// list is RTPengine's answer to the gate's list at s seconds.
func list(s float64, calls ...any) ngstream.Message {
	return ngstream.Message{At: at(s), Value: map[string]any{"result": "ok", "calls": calls}}
}

// passing returns a run of early that passes: x1 rings until 30 s,
// RTPengine lists it until 60 s, and the drain ends at 61 s.
func passing() ([]sample, gatefault.Late) {
	var samples []sample
	for s := range 70 {
		x := sample{at: at(float64(s))}
		if s >= 5 && s < 30 {
			x.early = []string{"x1"}
		}
		samples = append(samples, x)
	}
	l := gatefault.Late{Closed: gatefault.Closed{At: at(10)}, Drained: at(61)}
	d := ngstream.Direction{Messages: []ngstream.Message{list(4), list(11, "x1"), list(59.5, "x1"), list(60.5)}}
	l.Backend = []ngstream.Direction{d}
	return samples, l
}

// check fails unless o has result and, if it does not hold, reason.
func check(t *testing.T, name string, o g1.Observation, result, reason string) {
	t.Helper()
	if string(o.Result) != result || !strings.Contains(fmt.Sprint(o.Reasons), reason) {
		t.Errorf("%s: %s %s %q, want %s with %q", name, o.Kind, o.Result, o.Reasons, result, reason)
	}
}

func TestHeld(t *testing.T) {
	// x1 is established from 5 s to 7 s, and never rings.
	hungUp := func(s []sample, _ *gatefault.Late) []sample {
		for i := range s {
			if s[i].early = nil; i >= 5 && i < 8 {
				s[i].established = []string{"x1"}
			}
		}
		return s
	}
	for _, tc := range []struct {
		name, variant string
		change        func(s []sample, l *gatefault.Late) []sample
		want, reason  string
	}{
		{"early", "early", func(s []sample, _ *gatefault.Late) []sample { return s }, "holds", ""},
		{"delete-delay", "delete-delay", hungUp, "holds", ""},
		{"tombstone", "tombstone", func(s []sample, _ *gatefault.Late) []sample {
			for i := range s {
				if s[i].early = nil; i >= 7 && i < 17 {
					s[i].elsewhere = []string{"x1"}
				}
			}
			return s
		}, "holds", ""},
		{"no call elsewhere in tombstone", "tombstone", func(s []sample, _ *gatefault.Late) []sample {
			for i := range s {
				s[i].early = nil
			}
			return s
		}, "void", "x1 was not established on another relay"},
		{"x1 rang on R in tombstone", "tombstone", func(s []sample, _ *gatefault.Late) []sample {
			s[12].elsewhere = []string{"x1"}
			return s
		}, "void", "x1 was an early dialog at 12:00:09: true"},
		{"no call in delete-delay", "delete-delay", func(s []sample, _ *gatefault.Late) []sample {
			for i := range s {
				s[i].early = nil
			}
			return s
		}, "void", "x1 was not established before admission closed"},
		{"x1 rang in delete-delay", "delete-delay", func(s []sample, _ *gatefault.Late) []sample { return s }, "void", "x1 was an early dialog at 12:00:09: true"},
		{"x1 gone at the close", "early", func(s []sample, _ *gatefault.Late) []sample { s[10].early = nil; return s }, "void", "x1 was an early dialog at 12:00:10: false"},
		{"an established call", "early", func(s []sample, _ *gatefault.Late) []sample { s[40].established = []string{"y1"}; return s }, "void", "established calls [\"y1\"] at 12:00:40"},
		{"one before the drain", "early", func(s []sample, _ *gatefault.Late) []sample { s[4].established = []string{"y1"}; return s }, "holds", ""},
		{"samples missing", "early", func(s []sample, _ *gatefault.Late) []sample { return slices.Delete(s, 20, 24) }, "void", "no sample of the drain for 5s before 12:00:24"},
		{"samples missing before the close", "early", func(s []sample, _ *gatefault.Late) []sample { return slices.Delete(s, 6, 10) }, "holds", ""},
		{"samples missing across the close", "early", func(s []sample, _ *gatefault.Late) []sample { return slices.Delete(s, 6, 14) }, "void", "no sample of the drain for 4s before 12:00:14"},
		{"samples end early", "early", func(s []sample, _ *gatefault.Late) []sample { return s[:50] }, "void", "does not span the drain"},
		{"samples start late", "early", func(s []sample, _ *gatefault.Late) []sample { return s[10:] }, "void", "does not span the drain"},
		{"no end of the drain", "early", func(s []sample, l *gatefault.Late) []sample { l.Drained = time.Time{}; return s }, "void", "R's log lacks"},
	} {
		samples, l := passing()
		check(t, tc.name, held(tc.variant, "x1", tc.change(samples, &l), l), tc.want, tc.reason)
	}
}

func TestTombstoned(t *testing.T) {
	rec := func(kind journal.Kind, call, id string) journal.Record {
		return journal.Record{Kind: kind, CallID: call, ID: id}
	}
	set, clear, seal := rec(journal.TombstoneSet, "x1", "o1"), rec(journal.TombstoneClear, "x1", ""), journal.Record{Kind: journal.Seal}
	offer, unknown := rec(journal.Request, "x1", "o1"), rec(journal.Unknown, "x1", "o1")
	good := []journal.Record{offer, unknown, set, clear, seal}
	release := func(s float64) []gatefault.HoldEvent {
		return []gatefault.HoldEvent{{At: at(s), What: "released deletes"}}
	}
	del := func(s float64) []ngstream.Direction {
		return []ngstream.Direction{{Messages: []ngstream.Message{{At: at(s), Value: map[string]any{"command": "delete", "call-id": "x1"}}}}}
	}
	for _, tc := range []struct {
		name         string
		journal      []journal.Record
		hold         []gatefault.HoldEvent
		backend      []ngstream.Direction
		held         bool
		lost         error
		want, reason string
	}{
		{"cleared, then sealed", good, release(16), del(16.1), true, nil, "holds", ""},
		{"sealed first", []journal.Record{set, seal, clear}, release(16), nil, true, nil, "fail", "sealed with x1's tombstone open"},
		{"sealed, another call cleared", []journal.Record{set, rec(journal.TombstoneClear, "y1", ""), seal}, release(16), nil, true, nil, "fail", "sealed with x1's tombstone open"},
		{"set again", []journal.Record{set, clear, set, seal}, release(16), nil, true, nil, "fail", "sealed with x1's tombstone open"},
		{"sealed first, not held nor released", []journal.Record{set, seal}, nil, nil, false, nil, "fail", "sealed with x1's tombstone open"},
		{"never cleared nor sealed", []journal.Record{set}, release(16), nil, true, nil, "void", "was not cleared"},
		{"no tombstone after an unknown offer", []journal.Record{offer, unknown, seal}, release(16), nil, true, nil, "fail", "whose first offer had an unknown outcome"},
		{"no tombstone nor seal", []journal.Record{offer, unknown}, release(16), nil, true, nil, "void", "no tombstone of x1"},
		{"only a delete unknown", []journal.Record{offer, rec(journal.Request, "x1", "d1"), rec(journal.Unknown, "x1", "d1"), seal}, release(16), nil, true, nil, "void", "no tombstone of x1"},
		{"released before the close", good, release(9), nil, true, nil, "void", "did not close before"},
		{"not released", good, nil, nil, true, nil, "void", "did not close before"},
		{"drained before the release", good, release(62), nil, true, nil, "fail", "drain ended at 12:01:01, before"},
		{"drained early, no hits", good, release(62), nil, false, nil, "fail", "drain ended at 12:01:01, before"},
		{"drained early, no hits nor tombstone", good[:1], release(62), nil, false, nil, "void", "no tombstone of x1"},
		{"drained early, no hits, a packet lost", good, release(62), nil, false, errors.New("1 dropped"), "holds", ""},
		{"drained early after a delete", good, release(62), del(60), true, nil, "void", "sent x1's delete at 12:01:00"},
	} {
		_, l := passing()
		l.Journal, l.Hold, l.Backend, l.BackendErr = tc.journal, tc.hold, tc.backend, tc.lost
		check(t, tc.name, tombstoned("x1", l, tc.held), tc.want, tc.reason)
	}
}

func TestReleased(t *testing.T) {
	lists := func(ms ...ngstream.Message) func([]sample, *gatefault.Late) {
		return func(_ []sample, l *gatefault.Late) { l.Backend = []ngstream.Direction{{Messages: ms}} }
	}
	cut := errors.New("a segment cut")
	for _, tc := range []struct {
		name         string
		change       func(s []sample, l *gatefault.Late)
		want, reason string
	}{
		{"after x1 was gone", func([]sample, *gatefault.Late) {}, "holds", ""},
		{"while RTPengine listed x1", lists(list(11), list(60, "x1")), "fail", "last list, at 12:01:00, had x1"},
		{"x1 listed after it", lists(list(11, "x1"), list(60), list(62, "x1")), "fail", "still listed x1 at 12:01:02"},
		{"x1 listed after it, a segment cut", func(s []sample, l *gatefault.Late) {
			lists(list(62, "x1"))(s, l)
			l.BackendErr = cut
		}, "fail", "still listed x1 at 12:01:02"},
		{"while x1 rang", func(s []sample, _ *gatefault.Late) { s[62].early = []string{"x1"} }, "fail", "still had x1 at 12:01:02"},
		{"while x1 was answered", func(s []sample, _ *gatefault.Late) { s[62].established = []string{"x1"} }, "fail", "still had x1 at 12:01:02"},
		{"x1 hung up as the drain ended", func(s []sample, _ *gatefault.Late) { s[61].established = []string{"x1"} }, "void", "did not have x1 at 12:01:02"},
		{"x1 stopped ringing as the drain ended", func(s []sample, _ *gatefault.Late) { s[61].early = []string{"x1"} }, "void", "did not have x1 at 12:01:02"},
		{"x1 stopped ringing a sample before", func(s []sample, _ *gatefault.Late) { s[60].early = []string{"x1"} }, "holds", ""},
		{"x1 never listed", lists(list(4, "x1"), list(11), list(60)), "void", "held nothing back"},
		{"no list", lists(), "void", "held nothing back"},
		{"a segment cut", func(_ []sample, l *gatefault.Late) { l.BackendErr = cut }, "void", "a segment cut"},
		{"the last list may be cut", func(s []sample, l *gatefault.Late) {
			lists(list(11, "x1"))(s, l)
			l.BackendErr = cut
		}, "void", "a segment cut"},
		{"no end of the drain", func(_ []sample, l *gatefault.Late) { l.Drained = time.Time{} }, "void", "no drained"},
	} {
		samples, l := passing()
		tc.change(samples, &l)
		check(t, tc.name, released("x1", samples, l), tc.want, tc.reason)
	}
	samples, l := passing()
	check(t, "samples end early", released("x1", samples[:62], l), "void", "no sample after the drain ended")
}

// In M10's kind run, call A kept R's drain open until its session was gone
// from RTPengine, so an end five seconds earlier is a failure.
func TestReleasedKindRun(t *testing.T) {
	const dir = "../gatefault/testdata/m10"
	b, err := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	epoch, eerr := gatefault.ReadLine(filepath.Join(dir, "r-epoch"))
	call, aerr := gatefault.ReadLine(filepath.Join(dir, "a-call-id"))
	if err := errors.Join(err, eerr, aerr); err != nil {
		t.Fatal(err)
	}
	l := gatefault.Late{Drained: gatefault.DrainedAt(b, epoch)}
	if l.Closed, err = gatefault.ReadClosed(b, epoch); err != nil {
		t.Fatal(err)
	}
	if l.Backend, err = gatefault.CountedBackend(dir); err != nil {
		t.Fatal(err)
	}
	after := []sample{{at: l.Drained.Add(time.Second)}}
	check(t, "as run", released(call, after, l), "holds", "")
	l.Drained = l.Drained.Add(-5 * time.Second)
	check(t, "5 s early", released(call, after, l), "fail", "last list")
}
