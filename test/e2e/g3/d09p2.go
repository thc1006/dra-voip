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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// pluginAway is when a node was without a connected plugin for too long in a
// handover: kubelet then deletes its ResourceSlices.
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

// PluginBack judges d09p2-plugin-back from kubelet's record on each worker:
// from the rollout's start on, the plugin went, was connected again within
// pluginAway each time, and kubelet deleted no ResourceSlices of the driver. A
// record that is not whole from start to end holds nothing, but can fail.
func PluginBack(records map[string]g1.PluginRecord, start, end time.Time) g1.Observation {
	var fails, voids []string
	for _, w := range slices.Sorted(maps.Keys(records)) {
		r, went := records[w], false
		for _, g := range r.Gaps {
			if g.To.Before(start) {
				continue
			}
			went = true
			switch away := g.To.Sub(g.From); {
			case away >= pluginAway:
				fails = append(fails, fmt.Sprintf("%s was without its plugin for %s from %s", w, away, utc(g.From)))
			case !g.Back:
				voids = append(voids, fmt.Sprintf("%s: the journal ends %s after the plugin went", w, away))
			}
		}
		for _, at := range r.Deleted {
			if !at.Before(start) {
				fails = append(fails, fmt.Sprintf("kubelet deleted the ResourceSlices of %s at %s", w, utc(at)))
			}
		}
		for _, v := range r.Voids {
			voids = append(voids, w+": "+v)
		}
		if r.First.IsZero() || r.First.After(start) || r.Last.Before(end.Add(-2*time.Second)) {
			voids = append(voids, fmt.Sprintf("%s: the journal goes from %s to %s, not from %s to %s", w, utc(r.First), utc(r.Last), utc(start), utc(end)))
		}
		if !went {
			voids = append(voids, w+": kubelet never lost the plugin")
		}
	}
	return g1.NewObservation("d09p2-plugin-back", fails, voids)
}

// rolloutWait is how long d09p2lab.sh waits for the rollout: each of two
// workers has 5 minutes for its new Pod.
const rolloutWait = 10 * time.Minute

// Rollout is what d09p2lab.sh saw of dra-voip-node's Pods while it rolled
// them: those before and after, the time of each mark, and what was seen of
// each worker meanwhile.
type Rollout struct {
	Before, After []corev1.Pod
	Marks         map[string]time.Time
	Return        map[string]*g1.Return // by worker
}

// RolledOut judges d09p2-rollout: each worker has one Pod of dra-voip-node,
// another than before, Ready and never restarted. A worker without it fails
// only when the wait ran its whole time and nothing seen of the worker
// explains it.
func RolledOut(r Rollout) g1.Observation {
	var fails, voids []string
	start, started := r.Marks["rollout"]
	stopped, late := r.Marks["rollout-not-done"]
	waited := started && late && stopped.Sub(start) >= rolloutWait
	if _, done := r.Marks["rollout-done"]; !done && !waited {
		voids = append(voids, "the wait for the rollout ended before its time")
	}
	if len(r.Before) != 2 {
		voids = append(voids, fmt.Sprintf("%d Pods of dra-voip-node before the rollout, not 2", len(r.Before)))
	}
	for _, old := range r.Before {
		w := old.Spec.NodeName
		now := slices.DeleteFunc(slices.Clone(r.After), func(p corev1.Pod) bool { return p.Spec.NodeName != w })
		why := ""
		switch {
		case len(now) != 1:
			why = fmt.Sprintf("%s has %d Pods of dra-voip-node after the rollout", w, len(now))
		case now[0].UID == old.UID:
			why = fmt.Sprintf("%s still has Pod %s", w, old.Name)
		case podReady(now[0]) != corev1.ConditionTrue:
			why = fmt.Sprintf("Pod %s on %s is not Ready", now[0].Name, w)
		}
		if why != "" {
			if gaps := r.Return[w].Gaps(); len(gaps) > 0 || !waited {
				voids = append(append(voids, why), gaps...)
			} else {
				fails = append(fails, why)
			}
		}
		for _, p := range now {
			for _, c := range p.Status.ContainerStatuses {
				if p.UID != old.UID && c.RestartCount > 0 {
					fails = append(fails, fmt.Sprintf("Pod %s on %s restarted %d times", p.Name, w, c.RestartCount))
				}
			}
		}
	}
	return g1.NewObservation("d09p2-rollout", fails, voids)
}

// d09p2Files are the files that each observation of D09P2 is judged from.
// What a node log lacks is in its own voids.
var d09p2Files = map[string]g1.Files{
	"d09p2-precondition":     {Needs: []string{"marks.tsv"}},
	"d09p2-media-unaffected": {},
	"d09p2-state-retained":   {Needs: []string{"identity-before.txt", "identity-after.txt"}},
	"d09p2-rollout":          {Needs: []string{"node-pods-before.json", "node-pods-after.json"}, Reads: []string{"marks.tsv"}},
	"d09p2-one-holder":       {Reads: []string{"marks.tsv"}},
	"d09p2-plugin-back":      {Reads: []string{"marks.tsv", "kubelet-worker-a.log", "kubelet-worker-b.log"}},
}

// wholeLines returns the lines of file, and an error if it is empty or its
// last line was cut.
func wholeLines(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	s, ok := strings.CutSuffix(string(b), "\n")
	if !ok {
		return nil, fmt.Errorf("%s is empty or its last line was cut", filepath.Base(file))
	}
	return strings.Split(s, "\n"), nil
}

// D09P2 judges the run of d09p2lab.sh in dir.
func D09P2(dir string) ([]g1.Observation, error) {
	unread := g1.Unread{}
	call := callRun(filepath.Join(dir, "call-a", "run.json"))
	var r Rollout
	var err error
	r.Marks, err = marks(filepath.Join(dir, "marks.tsv"))
	unread.Note("marks.tsv", err)
	for name, pods := range map[string]*[]corev1.Pod{"node-pods-before.json": &r.Before, "node-pods-after.json": &r.After} {
		var l corev1.PodList
		unread.Note(name, readList(filepath.Join(dir, name), &l))
		*pods = l.Items
	}
	ident := Replacement{Marks: r.Marks}
	ident.Before, err = wholeLines(filepath.Join(dir, "identity-before.txt"))
	unread.Note("identity-before.txt", err)
	ident.After, err = wholeLines(filepath.Join(dir, "identity-after.txt"))
	unread.Note("identity-after.txt", err)

	end, done := r.Marks["rollout-done"]
	if !done {
		end = r.Marks["rollout-not-done"]
	}
	logs, records := map[string]NodeLog{}, map[string]g1.PluginRecord{}
	r.Return = map[string]*g1.Return{}
	for _, w := range []string{"worker-a", "worker-b"} {
		l, err := readNodeLogs(filepath.Join(dir, "node-log-"+w+".txt"))
		if err != nil {
			return nil, err
		}
		l.Voids = l.covers(r.Marks["rollout"], end)
		logs[w] = l
		journal, err := os.ReadFile(filepath.Join(dir, "kubelet-"+w+".log"))
		unread.Note("kubelet-"+w+".log", err)
		records[w] = g1.ReadPlugin(string(journal))
		if r.Return[w], err = readReturn(dir, w, true); err != nil {
			return nil, err
		}
	}
	obs := unread.Judge(d09p2Files, g1.NewObservation("d09p2-precondition", nil, duringCall(call, r.Marks, "rollout", "rollout-done")),
		lossless("d09p2-media-unaffected", call), stateRetained("d09p2-state-retained", ident), RolledOut(r), LockPassed(logs), PluginBack(records, r.Marks["rollout"], end))
	obs[0] = besideFail(obs[0], "d09p2-during-call", obs[1:])
	return obs, nil
}
