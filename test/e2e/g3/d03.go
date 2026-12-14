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

// ended is the resourceVersion at which relay-1 was first seen deleted,
// or 0.
func (c Crashed) ended() uint64 {
	for _, p := range c.Pods {
		if p.Name == "relay-1" && p.DeletionTimestamp != nil {
			return rv(p.ResourceVersion)
		}
	}
	return 0
}

// D03Precondition judges d03-precondition: every fault point killed
// dra-voip-node once, it restarted as often, and relay-1 was deleted.
func D03Precondition(c Crashed) g1.Observation {
	var voids []string
	for _, p := range c.Points {
		if !slices.Contains(c.Hits, p+" kill") {
			voids = append(voids, "fault point "+p+" was not hit")
		}
	}
	if c.Restarts < len(c.Hits) {
		voids = append(voids, fmt.Sprintf("dra-voip-node restarted %d times for %d kills", c.Restarts, len(c.Hits)))
	}
	if c.ended() == 0 {
		voids = append(voids, "relay-1 was not seen deleted")
	}
	if !c.Whole {
		voids = append(voids, "a watch did not run throughout")
	}
	return observation("d03-precondition", nil, voids)
}

// NotFreed judges d03-not-freed: once a block is published with a taint,
// it is not published without one until relay-1 is deleted, and after
// that only once it was Cooling.
func NotFreed(c Crashed) g1.Observation {
	end := c.ended()
	var fails []string
	tainted, cooled := map[string]bool{}, map[string]bool{}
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
				tainted[d.Name] = true
			case tainted[d.Name] && !after:
				fails = append(fails, fmt.Sprintf("%s is published without a taint at resourceVersion %s, before relay-1's end at %d", d.Name, s.ResourceVersion, end))
			case tainted[d.Name] && !cooled[d.Name]:
				fails = append(fails, fmt.Sprintf("%s is published without a taint at resourceVersion %s, never Cooling after relay-1's end", d.Name, s.ResourceVersion))
			}
		}
	}
	return observation("d03-not-freed", fails, nil)
}

// OneHolder judges d03-one-holder: relay-2, which waits for relay-1's
// block, is not placed on a node before relay-1 is deleted.
func OneHolder(c Crashed) g1.Observation {
	end := c.ended()
	var fails []string
	for _, p := range c.Pods {
		if p.Name == "relay-2" && p.Spec.NodeName != "" && end > 0 && rv(p.ResourceVersion) < end {
			fails = append(fails, fmt.Sprintf("relay-2 is on %s at resourceVersion %s, before relay-1's end at %d", p.Spec.NodeName, p.ResourceVersion, end))
			break
		}
	}
	return observation("d03-one-holder", fails, nil)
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
	hits, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	if err != nil {
		return nil, err
	}
	for l := range strings.Lines(string(hits)) {
		c.Hits = append(c.Hits, strings.TrimSuffix(l, "\n"))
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
	if c.Slices, err = watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return nil, err
	}
	if c.Pods, err = watched[corev1.Pod](filepath.Join(dir, "pods-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-cut"))
	c.Whole = err != nil
	return []g1.Observation{D03Precondition(c), NotFreed(c), OneHolder(c)}, nil
}
