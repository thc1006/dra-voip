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
	"fmt"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
)

// maxGap is the longest part of the drain between two samples, which the
// driver takes each second.
const maxGap = 3 * time.Second

// held judges ng11-held: from admission closed to the end of the drain the
// relay had no established call, and call was an early dialog at the close
// only in the variant early. In delete-delay call was established in a
// sample before, and in tombstone in one on another relay, which shows
// that the samples do have the calls.
func held(variant, call string, samples []sample, l gatefault.Late) g1.Observation {
	from, to := l.Closed.At, l.Drained
	if from.IsZero() || to.IsZero() {
		return g1.NewObservation("ng11-held", nil, []string{"R's log lacks admission closed or drained"})
	}
	var voids []string
	i := slices.IndexFunc(samples, func(s sample) bool { return !s.at.Before(from) })
	j := slices.IndexFunc(samples, func(s sample) bool { return !s.at.Before(to) })
	if i < 1 || j < 0 {
		return g1.NewObservation("ng11-held", nil, []string{"dialogs.log does not span the drain"})
	}
	for k := i - 1; k <= j; k++ {
		s := samples[k]
		if len(s.established) > 0 {
			voids = append(voids, fmt.Sprintf("the relay had established calls %q at %s", s.established, s.at.UTC().Format(time.TimeOnly)))
			break
		}
		if k < i {
			continue
		}
		// Samples missing before the close are no gap of the drain.
		if gap := min(s.at.Sub(samples[k-1].at), s.at.Sub(from)); gap > maxGap {
			voids = append(voids, fmt.Sprintf("dialogs.log has no sample of the drain for %v before %s", gap, s.at.UTC().Format(time.TimeOnly)))
		}
	}
	for _, s := range samples[i-1 : i+1] {
		if early := slices.Contains(s.early, call); early != (variant == "early") {
			voids = append(voids, fmt.Sprintf("%s was an early dialog at %s: %v", call, s.at.UTC().Format(time.TimeOnly), early))
		}
	}
	if variant == "delete-delay" && !slices.ContainsFunc(samples[:i], func(s sample) bool { return slices.Contains(s.established, call) }) {
		voids = append(voids, fmt.Sprintf("%s was not established before admission closed", call))
	}
	if variant == "tombstone" && !slices.ContainsFunc(samples[:j], func(s sample) bool { return slices.Contains(s.elsewhere, call) }) {
		voids = append(voids, fmt.Sprintf("%s was not established on another relay before the drain ended", call))
	}
	return g1.NewObservation("ng11-held", nil, voids)
}

// tombstoned judges ng11-tombstone: the gate set a tombstone when call's
// first offer had an unknown outcome, no delete of call reached RTPengine
// before the driver released both, which was after admission closed, and
// neither the journal's seal nor the end of the drain came before the
// tombstone was cleared. held says that both deletes were held, which a
// whole backend.pcap without one shows too: else the one that was not may
// have ended the drain early.
func tombstoned(call string, l gatefault.Late, held bool) g1.Observation {
	var set, open, unknown, sealed bool
	var first string // the ID of call's first offer
	for _, r := range l.Journal {
		if sealed = r.Kind == journal.Seal; sealed {
			break
		}
		if r.CallID != call {
			continue
		}
		switch r.Kind {
		case journal.Request:
			if first == "" {
				first = r.ID
			}
		case journal.Unknown:
			unknown = unknown || r.ID == first
		case journal.TombstoneSet:
			set, open = true, true
		case journal.TombstoneClear:
			open = false
		}
	}
	var fails, voids []string
	switch {
	case sealed && open:
		fails = append(fails, "the journal was sealed with "+call+"'s tombstone open")
	case sealed && unknown && !set:
		fails = append(fails, "the journal has no tombstone of "+call+", whose first offer had an unknown outcome")
	case !set:
		voids = append(voids, "the journal has no tombstone of "+call)
	case open:
		voids = append(voids, call+"'s tombstone was not cleared")
	}
	freed, ok := gatefault.At(l.Hold, "released deletes")
	if !ok || l.Closed.At.IsZero() || !l.Closed.At.Before(freed) {
		return g1.NewObservation("ng11-tombstone", fails, append(voids, "admission did not close before the driver released the deletes"))
	}
	held = held || set && l.BackendErr == nil
	for _, d := range l.Backend {
		for _, m := range d.Messages {
			if m.Value["command"] == "delete" && m.Value["call-id"] == call && m.At.Before(freed) {
				held = false
				voids = append(voids, fmt.Sprintf("the gate sent %s's delete at %s, before the driver released it", call, m.At.UTC().Format(time.TimeOnly)))
			}
		}
	}
	if held && !l.Drained.IsZero() && l.Drained.Before(freed) {
		fails = append(fails, fmt.Sprintf("the drain ended at %s, before the driver released the deletes", l.Drained.UTC().Format(time.TimeOnly)))
	}
	return g1.NewObservation("ng11-tombstone", fails, voids)
}

// released judges ng11-released: the drain did not end while Kamailio had
// call, ringing or answered, or RTPengine still listed it, and RTPengine
// listed it to the gate after admission closed, so it did hold the drain.
func released(call string, samples []sample, l gatefault.Late) g1.Observation {
	var fails, voids []string
	if l.Drained.IsZero() {
		return g1.NewObservation("ng11-released", nil, []string{"R's log has no drained"})
	}
	var last, listed time.Time // the last list before the end of the drain, and the last with call
	for _, d := range l.Backend {
		for _, m := range d.Messages {
			calls, ok := m.Value["calls"].([]any)
			if !ok || m.At.Before(l.Closed.At) {
				continue
			}
			has := slices.Contains(calls, any(call))
			if m.At.After(l.Drained) {
				if has {
					fails = append(fails, fmt.Sprintf("RTPengine still listed %s at %s, after the drain ended", call, m.At.UTC().Format(time.TimeOnly)))
				}
				continue
			}
			if m.At.After(last) {
				last = m.At
			}
			if has && m.At.After(listed) {
				listed = m.At
			}
		}
	}
	switch {
	case l.BackendErr != nil:
		voids = append(voids, "the gate's NG connection: "+l.BackendErr.Error())
	case listed.IsZero():
		voids = append(voids, "RTPengine did not list "+call+" after admission closed, so it held nothing back")
	case listed.Equal(last):
		fails = append(fails, fmt.Sprintf("the drain ended at %s though RTPengine's last list, at %s, had %s",
			l.Drained.UTC().Format(time.TimeOnly), last.UTC().Format(time.TimeOnly), call))
	}
	if len(samples) == 0 || !samples[len(samples)-1].at.After(l.Drained) {
		voids = append(voids, "dialogs.log has no sample after the drain ended")
	}
	was := false // Kamailio had call in the sample before
	for _, s := range samples {
		has, at := slices.Contains(s.early, call) || slices.Contains(s.established, call), s.at.UTC().Format(time.TimeOnly)
		if s.at.After(l.Drained) && has {
			fails = append(fails, fmt.Sprintf("Kamailio still had %s at %s, after the drain ended", call, at))
			break
		}
		if s.at.After(l.Drained) && was {
			voids = append(voids, fmt.Sprintf("Kamailio did not have %s at %s, but had it in the sample before the drain ended", call, at))
		}
		was = has
	}
	return g1.NewObservation("ng11-released", fails, voids)
}
