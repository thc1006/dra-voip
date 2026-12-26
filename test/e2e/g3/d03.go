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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Crashed is what D03's run saw on the first worker: the fault points of
// faults.json, the lines of fault-hits.log, the restarts of dra-voip-node
// there, and each version of the worker's slices and of the relays' Pods
// that a watch saw (Whole when both ran throughout).
type Crashed struct {
	Points   []string
	Hits     []string
	Restarts int
	Slices   []resourceapi.ResourceSlice
	Pods     []corev1.Pod
	Whole    bool
}

// rv is the resourceVersion of an object as a number, which orders the
// versions of all objects of one etcd.
func rv(s string) uint64 {
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

// deleted is the resourceVersion at which relay-1 was first seen deleted,
// or 0.
func (c Crashed) deleted() uint64 {
	for _, p := range c.Pods {
		if p.Name == "relay-1" && p.DeletionTimestamp != nil {
			return rv(p.ResourceVersion)
		}
	}
	return 0
}

// last returns relay-1 as it was first seen deleted, Failed or Succeeded,
// or no Pod. From then on its block may go to relay-2.
func (c Crashed) last() corev1.Pod {
	for _, p := range c.Pods {
		if p.Name == "relay-1" && (p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded) {
			return p
		}
	}
	return corev1.Pod{}
}

// ended is the resourceVersion of relay-1's end, as last returns it, or 0.
func (c Crashed) ended() uint64 { return rv(c.last().ResourceVersion) }

// died reports whether relay-1 ended before it was deleted.
func (c Crashed) died() bool { return c.ended() != 0 && c.last().DeletionTimestamp == nil }

// placed returns the first watched version of the Pod named name that was
// on a node before the resourceVersion end.
func (c Crashed) placed(name string, end uint64) (corev1.Pod, bool) {
	i := slices.IndexFunc(c.Pods, func(p corev1.Pod) bool {
		return p.Name == name && p.Spec.NodeName != "" && rv(p.ResourceVersion) < end
	})
	if i < 0 {
		return corev1.Pod{}, false
	}
	return c.Pods[i], true
}

// D03Precondition judges d03-precondition: every fault point killed
// dra-voip-node once, it restarted at least as often, the watches ran
// throughout, and relay-1 was deleted.
func D03Precondition(c Crashed) g1.Observation {
	var voids []string
	if len(c.Points) == 0 {
		voids = append(voids, "faults.json names no fault point")
	}
	for _, p := range c.Points {
		if !slices.Contains(c.Hits, p+" kill") {
			voids = append(voids, "fault point "+p+" was not hit")
		}
	}
	if c.Restarts < len(c.Hits) {
		voids = append(voids, fmt.Sprintf("dra-voip-node restarted %d times for %d kills", c.Restarts, len(c.Hits)))
	}
	if c.deleted() == 0 {
		voids = append(voids, "relay-1 was not seen deleted")
	}
	if !c.Whole {
		voids = append(voids, "a watch did not run throughout")
	}
	return g1.NewObservation("d03-precondition", nil, voids)
}

// RelayReady judges d03-relay-ready: relay-1 was Ready, and did not end
// before it was deleted.
func RelayReady(c Crashed) g1.Observation {
	var voids []string
	switch {
	case !c.wasReady():
		voids = append(voids, "no watched version of relay-1 was Ready"+c.lastState())
	case c.died():
		voids = append(voids, "relay-1 was Ready, but ended before it was deleted"+c.lastState())
	}
	return g1.NewObservation("d03-relay-ready", nil, voids)
}

// lastState describes relay-1 as it was at its end: its phase and what
// its containers wait for.
func (c Crashed) lastState() string {
	if c.ended() == 0 {
		return ""
	}
	st := c.last().Status
	state := strings.TrimRight(fmt.Sprintf("; it ended %s %s %s", st.Phase, st.Reason, st.Message), " ")
	for _, cs := range slices.Concat(st.InitContainerStatuses, st.ContainerStatuses) {
		if w := cs.State.Waiting; w != nil {
			state += strings.TrimRight(fmt.Sprintf(", %s waits: %s %s", cs.Name, w.Reason, w.Message), " ")
		}
	}
	return state
}

// NotFreed judges d03-not-freed: a block is published with a taint before
// the end of relay-1, once Ready, not without one until then, and after
// that only once it was Cooling. Kubelet gives a claim back before it says
// that the Pod Failed or Succeeded, so a block that was Cooling when
// relay-1 died, and is then published without a taint, voids it.
func NotFreed(c Crashed) g1.Observation {
	end := c.ended()
	var fails, voids []string
	held := false
	// tainted has the last taint of each block.
	tainted, cooled := map[string]string{}, map[string]bool{}
	for _, s := range c.Slices {
		for _, d := range s.Spec.Devices {
			state := ""
			for _, t := range d.Taints {
				if t.Key == "dra.voip/state" {
					state = t.Value
				}
			}
			after := end > 0 && rv(s.ResourceVersion) > end
			switch {
			case state == "Cooling" && after:
				cooled[d.Name] = true
			case state != "":
				tainted[d.Name] = state
				held = held || !after
			case tainted[d.Name] != "" && !after:
				fails = append(fails, fmt.Sprintf("%s is published without a taint at resourceVersion %s, before relay-1's end at %d", d.Name, s.ResourceVersion, end))
			case tainted[d.Name] == "Cooling" && !cooled[d.Name] && c.died():
				voids = append(voids, fmt.Sprintf("%s was Cooling before relay-1 was seen to end at %d, not deleted", d.Name, end))
			case tainted[d.Name] != "" && !cooled[d.Name]:
				fails = append(fails, fmt.Sprintf("%s is published without a taint at resourceVersion %s, never Cooling after relay-1's end", d.Name, s.ResourceVersion))
			}
		}
	}
	if c.wasReady() && !held {
		fails = append(fails, fmt.Sprintf("relay-1 was Ready, but no block was published with a taint before relay-1's end at %d", end))
	}
	return g1.NewObservation("d03-not-freed", fails, voids)
}

// wasReady reports whether a watched version of relay-1 was Ready before
// its end. Later ones are of its shutdown or of another Pod of that name.
func (c Crashed) wasReady() bool {
	end := c.ended()
	for _, p := range c.Pods {
		if end > 0 && rv(p.ResourceVersion) > end {
			break
		}
		for _, cd := range p.Status.Conditions {
			if p.Name == "relay-1" && cd.Type == corev1.PodReady && cd.Status == corev1.ConditionTrue {
				return true
			}
		}
	}
	return false
}

// OneHolder judges d03-one-holder: relay-2, which waits for relay-1's
// block, is not placed on a node before relay-1's end, unless relay-1 was
// on none until then.
func OneHolder(c Crashed) g1.Observation {
	var fails []string
	_, both := c.placed("relay-1", c.ended())
	if p, ok := c.placed("relay-2", c.ended()); ok && both {
		fails = append(fails, fmt.Sprintf("relay-2 is on %s at resourceVersion %s, before relay-1's end at %d", p.Spec.NodeName, p.ResourceVersion, c.ended()))
	}
	return g1.NewObservation("d03-one-holder", fails, nil)
}

// readHits returns the lines of file, a copy of fault-hits.log, without a
// last one that is cut.
func readHits(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var hits []string
	for l := range strings.Lines(string(b)) {
		if h, whole := strings.CutSuffix(l, "\n"); whole {
			hits = append(hits, h)
		}
	}
	return hits, nil
}

// D03 judges the run of test/e2e/g3/d03.sh in dir.
func D03(dir string) ([]g1.Observation, error) {
	var c Crashed
	var faults []struct{ Point string }
	if err := readJSON(filepath.Join(dir, "faults.json"), &faults); err != nil {
		return nil, err
	}
	for _, f := range faults {
		c.Points = append(c.Points, f.Point)
	}
	var err error
	if c.Hits, err = readHits(filepath.Join(dir, "fault-hits.log")); err != nil {
		return nil, err
	}
	var nodes corev1.PodList
	if err := readJSON(filepath.Join(dir, "node-pods.json"), &nodes); err != nil {
		return nil, err
	}
	for _, p := range nodes.Items {
		for _, s := range p.Status.ContainerStatuses {
			c.Restarts += int(s.RestartCount)
		}
	}
	if c.Slices, err = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return nil, err
	}
	if c.Pods, err = g1.Watched[corev1.Pod](filepath.Join(dir, "pods-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	c.Whole = err == nil
	return []g1.Observation{D03Precondition(c), RelayReady(c), NotFreed(c), OneHolder(c)}, nil
}
