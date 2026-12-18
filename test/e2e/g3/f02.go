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
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Seen is a version of an object that a watch got at At, by an event of
// Type ADDED, MODIFIED or DELETED.
type Seen[T any] struct {
	At     time.Time
	Type   string
	Object T
}

// seen reads a watch file of a driver: on each line the time it got the
// event, in RFC 3339, a space, and the event as kubectl get --watch
// --output-watch-events -o json writes it, compact. An object's versions
// must come in the order of their resourceVersions.
func seen[T any](file string) ([]Seen[T], error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Seen[T]
	last := map[string]uint64{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for n := 1; sc.Scan(); n++ {
		at, line, _ := strings.Cut(sc.Text(), " ")
		var e struct {
			Type   string
			Object json.RawMessage
		}
		var meta struct{ Metadata metav1.ObjectMeta }
		var s Seen[T]
		t, err := time.Parse(time.RFC3339Nano, at)
		if err == nil {
			err = json.Unmarshal([]byte(line), &e)
		}
		if err == nil {
			err = errors.Join(json.Unmarshal(e.Object, &s.Object), json.Unmarshal(e.Object, &meta))
		}
		if err != nil {
			return out, fmt.Errorf("%s:%d: %w", file, n, err)
		}
		uid, v := string(meta.Metadata.UID), rv(meta.Metadata.ResourceVersion)
		if v < last[uid] {
			return out, fmt.Errorf("%s:%d: %s came at %s after resourceVersion %d", file, n, meta.Metadata.ResourceVersion, at, last[uid])
		}
		last[uid] = v
		s.At, s.Type = t.UTC(), e.Type
		out = append(out, s)
	}
	return out, sc.Err()
}

// Cut is what F02's run saw while worker-a was cut off from the control
// plane: the variant; the cut's drops and releases; the times of the
// driver's steps; relay-a's Pod and claim before the cut, and the
// control's and f02-target's claims; each version of the Node, of the
// namespace's Pods and claims and of the slices that a watch saw (Whole
// when all ran throughout); the namespace's events; worker-a's heartbeat;
// and the event record of dra-voip-node on worker-a.
type Cut struct {
	Variant                string
	Injections             []runjson.Injection
	Steps                  map[string]time.Time
	RelayA                 corev1.Pod
	Claim, Control, Target resourceapi.ResourceClaim
	Nodes                  []Seen[corev1.Node]
	Pods                   []Seen[corev1.Pod]
	Claims                 []Seen[resourceapi.ResourceClaim]
	Slices                 []Seen[resourceapi.ResourceSlice]
	Events                 []corev1.Event
	Beats                  []Beat
	Record                 []events.Event
	Whole                  bool
}

// block is the pool and device that claim c has.
func block(c resourceapi.ResourceClaim) (pool, device string) {
	if a := c.Status.Allocation; a != nil && len(a.Devices.Results) > 0 {
		return a.Devices.Results[0].Pool, a.Devices.Results[0].Device
	}
	return "", ""
}

// span returns when every drop of a cut in ins held and when the first
// was released, and why the cut cannot be used: a drop nft did not take,
// that counted nothing, or that has no release.
func span(ins []runjson.Injection) (start, release time.Time, voids []string) {
	off := map[runjson.ID]time.Time{}
	for _, in := range ins {
		if in.Kind == "unblock" && in.Observed && in.EMin != nil {
			off[in.ID] = *in.EMin
		}
	}
	drops := 0
	for _, in := range ins {
		if in.Kind == "unblock" {
			continue
		}
		drops++
		r, ok := off[in.ID+"-off"]
		switch {
		case !in.Observed || in.EMax == nil || in.NFTCounter == nil || in.NFTCounter.After == 0:
			voids = append(voids, fmt.Sprintf("drop %s was not taken or counted nothing", in.ID))
		case !ok:
			voids = append(voids, fmt.Sprintf("drop %s has no release", in.ID))
		default:
			if in.EMax.After(start) {
				start = *in.EMax
			}
			if release.IsZero() || r.Before(release) {
				release = r
			}
		}
	}
	if drops < 2 {
		voids = append(voids, fmt.Sprintf("the cut has %d drops, want one each way", drops))
	}
	return start, release, voids
}

// isReady reports whether n's Ready condition is True.
func isReady(n corev1.Node) bool {
	return slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
}

// notReady returns since when node was not Ready, by its condition, in
// the first version of it received from from on that was not Ready, or a
// zero time if there is none, or if a version received after it and
// before to was Ready again.
func notReady(nodes []Seen[corev1.Node], node string, from, to time.Time) time.Time {
	var since time.Time
	for _, n := range nodes {
		switch {
		case n.Object.Name != node || n.Type == "DELETED" || n.At.Before(from) || !n.At.Before(to):
		case !isReady(n.Object) && since.IsZero():
			for _, c := range n.Object.Status.Conditions {
				if c.Type == corev1.NodeReady {
					since = c.LastTransitionTime.UTC()
				}
			}
		case isReady(n.Object) && !since.IsZero():
			return time.Time{}
		}
	}
	return since
}

// held returns the cut's span and why F02's run cannot be judged: the
// cut did not hold or the control plane did not see worker-a not Ready
// for more than 50 s inside it.
func (c Cut) held() (start, release time.Time, voids []string) {
	start, release, voids = span(c.Injections)
	node, _ := block(c.Claim)
	if !c.Whole {
		voids = append(voids, "a watch did not run throughout")
	}
	if since := notReady(c.Nodes, node, start, release); since.IsZero() || release.Sub(since) <= 50*time.Second {
		voids = append(voids, fmt.Sprintf("%s was not seen not Ready for more than 50 s before the release at %s", node, release))
	}
	return start, release, voids
}

// F02Precondition judges f02-precondition: the run can be judged, as
// held says.
func F02Precondition(c Cut) g1.Observation {
	_, _, voids := c.held()
	return g1.NewObservation("f02-precondition", nil, voids)
}

// Beat is a line of worker-a's heartbeat: when it was written and the
// PIDs of voip-relay then.
type Beat struct {
	At     time.Time
	Relays []string
}
