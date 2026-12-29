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

package g3

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// byBoottime returns the events of worker's log l in the order they were
// written, and what keeps them from being every event of their processes.
func byBoottime(worker string, l NodeLog) (es []events.Event, voids []string) {
	es = slices.SortedStableFunc(slices.Values(l.Events), func(a, b events.Event) int { return cmp.Compare(a.Boottime, b.Boottime) })
	for _, v := range l.Voids {
		voids = append(voids, worker+": "+v)
	}
	seq := map[string]uint64{}
	for _, e := range es {
		if e.BootID != es[0].BootID {
			return es, append(voids, fmt.Sprintf("%s: the log holds boots %s and %s", worker, es[0].BootID, e.BootID))
		}
		if e.Seq != seq[e.Process]+1 {
			voids = append(voids, fmt.Sprintf("%s: process %s lost the events before its event %d", worker, e.Process, e.Seq))
		}
		seq[e.Process] = e.Seq
	}
	return es, voids
}

// LockPassed judges d09p2-one-holder from the log of each worker: a process
// of dra-voip-node writes its unlock before another one takes the lock. When
// another one took it first, the holder's next event or a later unlock shows
// it. Events missing before that next one may hold the unlock. Without a
// yield there was no handover to judge.
func LockPassed(logs map[string]NodeLog) g1.Observation {
	var fails, voids []string
	for _, w := range slices.Sorted(maps.Keys(logs)) {
		es, lost := byBoottime(w, logs[w])
		voids = append(voids, lost...)
		holder, seq := "", uint64(0) // seq is the holder's last event
		for i, e := range es {
			switch {
			case e.Kind == "unlock" && e.Process == holder:
				holder = ""
			case e.Kind != "lock":
			case holder == "":
				holder = e.Process
			case slices.ContainsFunc(es[i:], func(later events.Event) bool {
				return later.Process == holder && (later.Kind == "unlock" || later.Seq == seq+1)
			}):
				fails = append(fails, fmt.Sprintf("%s: process %s took the lock while process %s had it", w, e.Process, holder))
				holder = e.Process
			default:
				voids = append(voids, fmt.Sprintf("%s: no unlock of process %s before process %s took the lock", w, holder, e.Process))
				holder = e.Process
			}
			if e.Process == holder {
				seq = e.Seq
			}
		}
		if !slices.ContainsFunc(es, func(e events.Event) bool { return e.Kind == "lock" }) {
			voids = append(voids, w+": no process took the lock")
		}
		if !slices.ContainsFunc(es, func(e events.Event) bool { return e.Kind == "yield" }) {
			voids = append(voids, w+": no process yielded the lock")
		}
	}
	return g1.NewObservation("d09p2-one-holder", fails, voids)
}
