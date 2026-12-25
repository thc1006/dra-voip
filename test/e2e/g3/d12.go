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
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Refused is what D12's run saw: relay-x's Pod and claim once the Pod was
// bound, before its first Prepare; the event record of dra-voip-node on
// its node; and each version of the namespace's Pods that a watch saw
// from before kubelet was thawed to the end of the window (Whole when it
// ran throughout).
type Refused struct {
	Pod    corev1.Pod
	Claim  resourceapi.ResourceClaim
	Record []events.Event
	Pods   []corev1.Pod
	Whole  bool
}

// prepareResult is the data of a prepare-result event.
type prepareResult struct {
	Claim, CDIID, Error string
}

// results returns the prepare-result events of r's claim, in order.
func (r Refused) results() []prepareResult {
	var out []prepareResult
	for _, e := range r.Record {
		var p prepareResult
		if e.Kind == "prepare-result" && json.Unmarshal(e.Data, &p) == nil && p.Claim == string(r.Claim.UID) {
			out = append(out, p)
		}
	}
	return out
}

// revoked reports whether an Unprepare of r's claim succeeded before its
// first Prepare was answered.
func (r Refused) revoked() bool {
	for _, e := range r.Record {
		var d struct{ Claim, Error string }
		if json.Unmarshal(e.Data, &d) != nil || d.Claim != string(r.Claim.UID) {
			continue
		}
		switch e.Kind {
		case "unprepare-result":
			if d.Error == "" {
				return true
			}
		case "prepare-result":
			return false
		}
	}
	return false
}

// D12Precondition judges d12-precondition: the Pod was bound with its
// claim allocated, an Unprepare of the claim succeeded, and then a Prepare
// was answered, the first with ClaimRevoked. A CDI ID from any Prepare is
// for SafeRefusal to fail, whatever the first got.
func D12Precondition(r Refused) g1.Observation {
	var voids []string
	if r.Pod.Spec.NodeName == "" || r.Claim.Status.Allocation == nil {
		voids = append(voids, fmt.Sprintf("relay-x on node %q, its claim allocated %t", r.Pod.Spec.NodeName, r.Claim.Status.Allocation != nil))
	}
	res := r.results()
	switch {
	case !r.revoked():
		voids = append(voids, "no Unprepare of claim "+string(r.Claim.UID)+" succeeded before its first Prepare")
	case len(res) == 0:
		voids = append(voids, "no Prepare of claim "+string(r.Claim.UID))
	case slices.ContainsFunc(res, func(p prepareResult) bool { return p.CDIID != "" }):
	case !strings.HasPrefix(res[0].Error, "ClaimRevoked:"):
		voids = append(voids, fmt.Sprintf("the first Prepare got %q, not ClaimRevoked", res[0].Error))
	}
	return g1.NewObservation("d12-precondition", nil, voids)
}

// SafeRefusal judges d12-safe-refusal: no Prepare of the claim gave a CDI
// ID, and relay-x's container never ran.
func SafeRefusal(r Refused) g1.Observation {
	var fails []string
	for _, p := range r.results() {
		if p.CDIID != "" {
			fails = append(fails, "a Prepare of the revoked claim gave "+p.CDIID)
		}
	}
	for _, p := range r.Pods {
		for _, s := range p.Status.ContainerStatuses {
			if p.UID == r.Pod.UID && (s.State.Running != nil || s.State.Terminated != nil) {
				fails = append(fails, fmt.Sprintf("container %s of relay-x ran at resourceVersion %s", s.Name, p.ResourceVersion))
			}
		}
	}
	var voids []string
	if !r.Whole {
		voids = append(voids, "the watch of the Pods did not run throughout")
	}
	return g1.NewObservation("d12-safe-refusal", fails, voids)
}

// Replaced judges d12-bounded-abort and d12-alternative: within the
// window relay-x ended or was deleted and a relay Pod with another claim
// was made, and a Pod with another claim was Ready.
func Replaced(r Refused) []g1.Observation {
	ended, made, ready := false, "", ""
	for _, p := range r.Pods {
		if p.UID == r.Pod.UID {
			ended = ended || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodFailed
			continue
		}
		other := false
		for _, s := range p.Status.ResourceClaimStatuses {
			other = other || s.ResourceClaimName != nil && *s.ResourceClaimName != r.Claim.Name
		}
		if !other {
			continue
		}
		made = p.Name
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				ready = p.Name
			}
		}
	}
	var abort, alt, voids []string
	if !r.Whole {
		voids = append(voids, "the watch of the Pods did not run throughout")
	}
	if !ended {
		abort = append(abort, "relay-x was neither deleted nor failed in the window")
	}
	if made == "" {
		abort = append(abort, "no relay Pod with a new claim was made in the window")
	}
	if ready == "" {
		alt = append(alt, "no other relay Pod was Ready in the window")
	}
	return []g1.Observation{g1.NewObservation("d12-bounded-abort", abort, voids), g1.NewObservation("d12-alternative", alt, voids)}
}

// D12 judges the run of test/e2e/g3/d12.sh in dir.
func D12(dir string) ([]g1.Observation, error) {
	var r Refused
	if err := readJSON(filepath.Join(dir, "pod-before.json"), &r.Pod); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "claim-before.json"), &r.Claim); err != nil {
		return nil, err
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
	if err != nil {
		return nil, err
	}
	if r.Record, err = g1.ReadEvents(bytes.NewReader(log)); err != nil {
		return nil, err
	}
	if r.Pods, err = g1.Watched[corev1.Pod](filepath.Join(dir, "pods-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	r.Whole = err == nil
	return append([]g1.Observation{D12Precondition(r), SafeRefusal(r)}, Replaced(r)...), nil
}
