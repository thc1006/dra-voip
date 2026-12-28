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
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// pluginAway is how long a node may be without its registered plugin in a
// handover: kubelet deletes the node's ResourceSlices after 30 s.
const pluginAway = 30 * time.Second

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

// PluginBack judges d09p2-plugin-back from the log of each worker: once a
// process unregistered the plugin, one registers it within pluginAway. A log
// that is not whole may lack that event, so it fails nothing.
func PluginBack(logs map[string]NodeLog) g1.Observation {
	var fails, voids []string
	for _, w := range slices.Sorted(maps.Keys(logs)) {
		es, lost := byBoottime(w, logs[w])
		if len(lost) > 0 {
			voids = append(voids, lost...)
			continue
		}
		var gone int64 // when the plugin went, 0 while it is there
		for _, e := range es {
			switch {
			case e.Kind == "unregistered":
				gone = e.Boottime
			case e.Kind == "register-result" && registered(e) && gone != 0:
				if away := time.Duration(e.Boottime - gone); away > pluginAway {
					fails = append(fails, fmt.Sprintf("%s was without its plugin for %s", w, away))
				}
				gone = 0
			}
		}
		if gone == 0 {
			continue
		}
		if away := time.Duration(es[len(es)-1].Boottime - gone); away > pluginAway {
			fails = append(fails, fmt.Sprintf("%s was without its plugin for %s, to the end of the log", w, away))
		} else {
			voids = append(voids, fmt.Sprintf("%s: the log ends %s after the plugin went", w, away))
		}
	}
	return g1.NewObservation("d09p2-plugin-back", fails, voids)
}

// registered reports whether e, a register-result, has no error.
func registered(e events.Event) bool {
	var r struct{ Error string }
	return json.Unmarshal(e.Data, &r) == nil && r.Error == ""
}
