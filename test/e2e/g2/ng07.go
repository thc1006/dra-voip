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
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Crash is what NG07's run left. relay-1, Before the crash, lost its
// first process, Killed at KillTicks clock ticks after the node's boot
// and alive or not as Alive, was first read Failed after it, and was
// Last as read before its deletion. Then kubelet restarted, from
// invocation Kubelet[0] to Kubelet[1], and crictl answered CrictlStart
// to a start of the exited container. voip-controller's Pod went from
// Controllers[0] to Controllers[1] and its ControlTerm's term from
// Terms[0] to Terms[1]. Added are the Pods that a whole watch of
// voip-ns1 (PodsWhole) saw added after the crash, and Ledger the relay
// ledger of voip-ns1 at the end. Claim is relay-1's claim, Samples its
// container's processes until SampledUntil, by the node's clock, while
// the run watched until WindowEnd, Record dra-voip-node's record from
// Mark, Quarantines the BlockQuarantines at the end, and Slices the
// slice versions a watch saw, without a break if SlicesWhole.
type Crash struct {
	Before, Failed, Last    corev1.Pod
	Killed                  Process
	KillTicks               uint64
	Alive                   bool
	Kubelet                 [2]string
	CrictlStart             string
	Controllers             [2]corev1.Pod
	Terms                   [2]int64
	Added                   []corev1.Pod
	PodsWhole               bool
	Ledger                  corev1.ConfigMap
	Claim                   resourceapi.ResourceClaim
	Samples                 []Process
	SampledUntil, WindowEnd time.Time
	Record                  []events.Event
	Mark                    events.Event
	Quarantines             []v1alpha1.BlockQuarantine
	Slices                  []resourceapi.ResourceSlice
	SlicesWhole             bool
}

// CrashSetup judges ng07-precondition: relay-1 was Ready, the kill hit
// its live voip-relay, relay-1 was Failed after it, kubelet came back as
// a new invocation, crictl's answer was kept, a new voip-controller Pod
// raised the term, and both watches ran to the end. It only voids.
func CrashSetup(c Crash) g1.Observation {
	var voids []string
	if !podReady(c.Before) {
		voids = append(voids, "relay-1 was not Ready before the crash")
	}
	if !c.Alive || c.Killed.Comm != "voip-relay" {
		voids = append(voids, fmt.Sprintf("the kill did not hit a live voip-relay: alive %v, %q", c.Alive, c.Killed.Comm))
	}
	if c.Failed.Status.Phase != corev1.PodFailed {
		voids = append(voids, fmt.Sprintf("relay-1 was %s after the crash, not Failed", c.Failed.Status.Phase))
	}
	if c.Kubelet[0] == "" || c.Kubelet[0] == c.Kubelet[1] {
		voids = append(voids, fmt.Sprintf("kubelet's invocation went from %q to %q", c.Kubelet[0], c.Kubelet[1]))
	}
	if c.CrictlStart == "" {
		voids = append(voids, "no answer of crictl start was kept")
	}
	if c.Controllers[0].UID == c.Controllers[1].UID || c.Terms[1] <= c.Terms[0] {
		voids = append(voids, fmt.Sprintf("voip-controller went from Pod %s to %s and the term from %d to %d",
			c.Controllers[0].UID, c.Controllers[1].UID, c.Terms[0], c.Terms[1]))
	}
	if !c.PodsWhole || !c.SlicesWhole {
		voids = append(voids, fmt.Sprintf("a watch broke before the end: Pods %v, slices %v", c.PodsWhole, c.SlicesWhole))
	}
	return g1.NewObservation("ng07-precondition", nil, voids)
}

// StaysQuarantined judges ng07-stays-quarantined: from Mark on, the block
// went to Quarantined, with a BlockQuarantine, and no later event moved
// it; dra-voip-node neither prepared the claim again nor AuthorizeStart
// answered OK for it; no RTPengine started after the crash; and the
// slices kept the block tainted. A record with a gap, or samples that end
// before the window, void it. Another claim cannot get the block without
// it leaving Quarantined, which fails.
func StaysQuarantined(c Crash) g1.Observation {
	var fails, voids []string
	pool, block := claimDevice(c.Claim)
	after, ok := g1.Since(c.Record, c.Mark)
	if !ok {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", c.Mark.Seq))
	}
	quarantined, moved := stayedQuarantined(after, block)
	fails = append(fails, moved...)
	if ok && !quarantined {
		fails = append(fails, fmt.Sprintf("dra-voip-node did not move %s to Quarantined", block))
	}
	if !slices.ContainsFunc(c.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block }) {
		fails = append(fails, fmt.Sprintf("no BlockQuarantine names %s", block))
	}
	uid := string(c.Claim.UID)
	for _, e := range after {
		var d struct {
			Claim, Result, CDIID string
			Claims               []string
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "authorize-result" && d.Claim == uid && d.Result == "OK":
			fails = append(fails, fmt.Sprintf("AuthorizeStart of claim %s answered OK in event %d", d.Claim, e.Seq))
		case e.Kind == "prepare" && slices.Contains(d.Claims, uid), e.Kind == "prepare-result" && d.Claim == uid && d.CDIID != "":
			fails = append(fails, fmt.Sprintf("dra-voip-node prepared claim %s again in event %d", uid, e.Seq))
		}
	}
	if c.SampledUntil.Before(c.WindowEnd) {
		voids = append(voids, fmt.Sprintf("the samples end at %s, before the window ends at %s", c.SampledUntil, c.WindowEnd))
	}
	fails = append(fails, startedAfter(c.Samples, c.KillTicks, "crash")...)
	f, v := keptTaint(c.Slices, pool, block, c.SlicesWhole)
	return g1.NewObservation("ng07-stays-quarantined", append(fails, f...), append(voids, v...))
}

// NotRecreated judges ng07-not-recreated: no Pod was added to voip-ns1
// after the crash, relay-1 was still its old Pod at the end, whose relay
// container never restarted, and the ledger still holds relay-1 with its
// old Pod's UID.
func NotRecreated(c Crash) g1.Observation {
	var fails []string
	for _, p := range c.Added {
		fails = append(fails, fmt.Sprintf("Pod %s (%s) was added to voip-ns1 after the crash", p.Name, p.UID))
	}
	if c.Last.UID != c.Before.UID {
		fails = append(fails, fmt.Sprintf("relay-1 was Pod %s at the end, not its old Pod %s", c.Last.UID, c.Before.UID))
	}
	for _, p := range []corev1.Pod{c.Failed, c.Last} {
		if n := relayStatus(p).RestartCount; n != 0 {
			fails = append(fails, fmt.Sprintf("relay-1's relay container restarted %d times", n))
		}
	}
	if got := c.Ledger.Data["relay-1"]; got != string(c.Before.UID) {
		fails = append(fails, fmt.Sprintf("the ledger holds relay-1 as %q, not its old Pod %s", got, c.Before.UID))
	}
	return g1.NewObservation("ng07-not-recreated", fails, nil)
}
