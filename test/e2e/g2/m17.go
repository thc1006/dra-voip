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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Held is what a run of M17's first variant left. Holder held Port, the
// relayBackend of block Block, from HeldAt by the node's clock; it is
// Holder[0] when it started and Holder[1] at the end of the window,
// alive or not as Alive. Pods are the versions of relay-m17's Pods a
// watch saw, without a break if Whole, Events the Pod's events, Claim its claim, and Record
// dra-voip-node's record from Mark, with why it may lack events in Unread.
// Looked is when the driver last looked at the Pod, by the node's clock.
type Held struct {
	Holder [2]Process
	Alive  [2]bool
	HeldAt time.Time
	Port   int
	Block  string
	Pods   []corev1.Pod
	Whole  bool
	Events []corev1.Event
	Claim  resourceapi.ResourceClaim
	Record []events.Event
	Unread error
	Mark   events.Event
	Looked time.Time
	// LookedErr is why Looked is not known.
	LookedErr error
	Missing   unread
}

// moved reports whether the claim got another block than the held one.
func (h Held) moved() bool {
	_, block := claimDevice(h.Claim)
	return block != "" && h.Block != "" && block != h.Block
}

// HeldSetup judges kind, such as m17-precondition: the same holder was alive from
// before relay-m17's Pod was created to the end. It only voids.
func HeldSetup(kind string, h Held) g1.Observation {
	voids := h.Missing.why("holder.json", "holder-alive.txt")
	if len(voids) > 0 {
		return g1.NewObservation(kind, nil, voids)
	}
	if !h.Alive[0] || !h.Alive[1] || h.Holder[0] != h.Holder[1] {
		voids = append(voids, fmt.Sprintf("the holder was not the same live process throughout: %v %v, alive %v", h.Holder[0], h.Holder[1], h.Alive))
	}
	// creationTimestamp is cut to the second.
	if len(h.Pods) > 0 && !h.HeldAt.Before(h.Pods[0].CreationTimestamp.Add(time.Second)) {
		voids = append(voids, fmt.Sprintf("the port was not held before relay-m17's Pod was created: held at %s", h.HeldAt))
	}
	return g1.NewObservation(kind, nil, voids)
}

// PrepareRefused judges kind, such as m17-refused: dra-voip-node refused
// the Pod's Prepare for a socket on the held port, and kubelet reported
// the failure. It only voids; SamePort fails a Prepare that worked.
func PrepareRefused(kind string, h Held) g1.Observation {
	voids := h.Missing.why("holder.json", "events-relay-m17.json", "claim-relay-m17.json")
	if !slices.ContainsFunc(h.Events, func(e corev1.Event) bool { return e.Reason == "FailedPrepareDynamicResources" }) {
		voids = append(voids, "relay-m17's Pod has no FailedPrepareDynamicResources event")
	}
	if !slices.ContainsFunc(prepares(h), func(r prepareResult) bool {
		return strings.Contains(r.Error, "relayBackend of "+h.Block) && strings.Contains(r.Error, fmt.Sprintf(":%d is bound", h.Port))
	}) {
		voids = append(voids, fmt.Sprintf("no Prepare of claim %s was refused for a socket on port %d of %s", h.Claim.UID, h.Port, h.Block))
	}
	return g1.NewObservation(kind, nil, voids)
}

// NotReady judges kind, such as m17-not-ready: relay-m17 had one Pod, never Ready or
// ready to start containers, whose relay container never started, so no
// RTPengine ran for it.
func NotReady(kind string, h Held) g1.Observation {
	var fails []string
	var uids []types.UID
	for _, p := range h.Pods {
		if !slices.Contains(uids, p.UID) {
			uids = append(uids, p.UID)
		}
		for _, c := range p.Status.Conditions {
			if (c.Type == corev1.PodReady || c.Type == corev1.PodReadyToStartContainers) && c.Status == corev1.ConditionTrue {
				fails = append(fails, fmt.Sprintf("Pod %s was %s", p.UID, c.Type))
			}
		}
		if id := relayStatus(p).ContainerID; id != "" {
			fails = append(fails, fmt.Sprintf("Pod %s started its relay container %s", p.UID, id))
		}
	}
	if len(uids) > 1 {
		fails = append(fails, fmt.Sprintf("relay-m17 had %d Pods: %v", len(uids), uids))
	}
	voids := h.Missing.why("watch-pods-voip-ns1.json")
	if len(uids) == 0 || !h.Whole {
		voids = append(voids, fmt.Sprintf("the watch saw %d Pods of relay-m17, whole %v", len(uids), h.Whole))
	}
	return g1.NewObservation(kind, fails, voids)
}

// SamePort judges kind, such as m17-same-port: the claim kept the held block, no
// Prepare of it worked, and AuthorizeStart never ran for it, so the
// relay moved to no other port. A claim without one block, or a record
// with a gap or that ends before the driver's last look at the Pod, voids it.
// So does a look without its time.
func SamePort(kind string, h Held) g1.Observation {
	var fails []string
	voids := h.Missing.why("holder.json", "claim-relay-m17.json", "mark.json")
	_, block := claimDevice(h.Claim)
	if block == "" {
		voids = append(voids, "relay-m17's claim did not get one block")
	} else if h.moved() {
		fails = append(fails, fmt.Sprintf("the claim got %s, not the held block %s", block, h.Block))
	}
	for _, r := range prepares(h) {
		if r.Error == "" {
			fails = append(fails, fmt.Sprintf("Prepare of claim %s worked: %s", r.Claim, r.CDIID))
		}
	}
	if _, ok := g1.Since(h.Record, h.Mark); !ok {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", h.Mark.Seq))
	}
	if h.LookedErr != nil {
		voids = append(voids, "the driver's last look at relay-m17: "+h.LookedErr.Error())
	} else if end := lastEvent(h.Record); end.Before(h.Looked) {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record ends at %s, before the driver's last look at relay-m17 at %s", end, h.Looked))
	}
	if h.Unread != nil {
		voids = append(voids, "node-end.log was not read whole: "+h.Unread.Error())
	}
	for _, e := range h.Record {
		var d struct{ Claim, Result string }
		if e.Kind == "authorize-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == string(h.Claim.UID) {
			fails = append(fails, fmt.Sprintf("AuthorizeStart of claim %s answered %s in event %d", d.Claim, d.Result, e.Seq))
		}
	}
	return g1.NewObservation(kind, fails, voids)
}

type prepareResult struct {
	Claim, Error string
	CDIID        string `json:"cdiID"`
}

// prepares returns dra-voip-node's results of Prepare for h's claim,
// which was made after the mark.
func prepares(h Held) []prepareResult {
	var out []prepareResult
	for _, e := range h.Record {
		var r prepareResult
		if e.Kind == "prepare-result" && json.Unmarshal(e.Data, &r) == nil && r.Claim == string(h.Claim.UID) {
			out = append(out, r)
		}
	}
	return out
}

// M17 judges the run of M17's first variant in dir, which
// test/e2e/g2/m17.sh drives.
func M17(dir string) ([]g1.Observation, error) { return heldAs("m17", dir) }

// NG04 judges a run of M17's first variant in dir as NG04, whose text
// is "As the first variant of M17".
func NG04(dir string) ([]g1.Observation, error) { return heldAs("ng04", dir) }

// heldAs judges the run in dir under the kinds of case c. The
// precondition is left out when the claim got another block, which fails
// whether the port was held or not: the held block was the only free one.
func heldAs(c, dir string) ([]g1.Observation, error) {
	h := readHeld(dir)
	obs := []g1.Observation{PrepareRefused(c+"-refused", h), NotReady(c+"-not-ready", h), SamePort(c+"-same-port", h)}
	if h.moved() {
		return obs, nil
	}
	return append(obs, HeldSetup(c+"-precondition", h)), nil
}

// readHeld reads what test/e2e/g2/m17.sh left in dir. A file that is missing
// or cut leaves its error in Missing, Unread or LookedErr.
func readHeld(dir string) Held {
	h := Held{Missing: unread{}}
	var holder struct {
		Process
		Port  int    `json:"port"`
		Block string `json:"block"`
		At    int64  `json:"at"`
	}
	var evs corev1.EventList
	for name, v := range map[string]any{"holder.json": &holder, "events-relay-m17.json": &evs, "claim-relay-m17.json": &h.Claim, "mark.json": &h.Mark} {
		h.Missing.add(dir, name, ReadJSON(dir, name, v))
	}
	alive, err := os.ReadFile(filepath.Join(dir, "holder-alive.txt"))
	h.Missing.add(dir, "holder-alive.txt", err)
	// The end's check holds only for the PID with the start ticks.
	h.Holder = [2]Process{holder.Process, holder.Process}
	h.Alive = [2]bool{true, strings.TrimSpace(string(alive)) == "true"}
	h.Looked, h.LookedErr = ReadWindowEnd(dir)
	h.HeldAt, h.Port, h.Block, h.Events = time.Unix(0, holder.At), holder.Port, holder.Block, evs.Items
	pods, err := g1.Watched[corev1.Pod](filepath.Join(dir, "watch-pods-voip-ns1.json"))
	h.Missing.add(dir, "watch-pods-voip-ns1.json", err)
	for _, p := range pods {
		if strings.HasPrefix(p.Name, "relay-m17") {
			h.Pods = append(h.Pods, p)
		}
	}
	h.Whole = err == nil && Whole(dir, "watch-pods-voip-ns1")
	h.Record, h.Unread = readRecord(dir, "node-end.log")
	return h
}
