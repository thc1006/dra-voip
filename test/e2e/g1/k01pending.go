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

package g1

import (
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
)

// Relay is a relay Pod and its claim.
type Relay struct {
	Pod   corev1.Pod
	Claim resourceapi.ResourceClaim
}

// Waiter is what the watches saw of the relay that waits for a block:
// each version of its Pod and of its claim. PodsWhole and ClaimsWhole say
// that the watch ran from before the Pod was created to the end, without a
// break. After is what the API held at the end, as far as it was read.
type Waiter struct {
	Pods        []corev1.Pod
	Claims      []resourceapi.ResourceClaim
	PodsWhole   bool
	ClaimsWhole bool
	After       Relay
}

// versions returns what the watches saw, with After as the last version of
// a watch that broke.
func (w Waiter) versions() ([]corev1.Pod, []resourceapi.ResourceClaim) {
	pods, claims := slices.Clone(w.Pods), slices.Clone(w.Claims)
	if !w.PodsWhole && w.After.Pod.Name != "" {
		pods = append(pods, w.After.Pod)
	}
	if !w.ClaimsWhole {
		claims = append(claims, w.After.Claim)
	}
	return pods, claims
}

// claimsOf returns the versions in claims of the claim made for the Pod
// name, by its UID in pods, or by its name when the watch saw no Pod.
func claimsOf(claims []resourceapi.ResourceClaim, pods []corev1.Pod, name string) []resourceapi.ResourceClaim {
	var out []resourceapi.ResourceClaim
	for _, cl := range claims {
		o := cl.OwnerReferences
		if len(o) > 0 && (len(pods) > 0 && o[0].UID == pods[0].UID || len(pods) == 0 && o[0].Name == name) {
			out = append(out, cl)
		}
	}
	return out
}

// PendingReason judges k01-pending-reason: the waiter stays Pending on no
// node, its claim unallocated, because no worker can allocate its claim
// and the control planes have taints; the running relays hold one
// device each, reserved for their own Pods.
func PendingReason(w Waiter, running []Relay, workers, controlPlanes int) Observation {
	c := check{kind: "k01-pending-reason"}
	watchBroke(&c, "the waiter's Pod", w.Pods, w.PodsWhole)
	watchBroke(&c, "the waiter's claim", w.Claims, w.ClaimsWhole)
	pods, claims := w.versions()
	for _, p := range pods {
		if p.Spec.NodeName != "" || p.Status.Phase != corev1.PodPending {
			c.fail("%s was %s on node %q at resourceVersion %s", p.Name, p.Status.Phase, p.Spec.NodeName, p.ResourceVersion)
		}
	}
	for _, cl := range claims {
		if cl.Status.Allocation != nil || len(cl.Status.ReservedFor) > 0 {
			c.fail("claim %s was allocated or reserved at resourceVersion %s", cl.UID, cl.ResourceVersion)
		}
	}
	// A watch that broke may have missed the last version.
	if (w.PodsWhole || w.After.Pod.Name != "") && len(pods) > 0 {
		var msg string
		for _, cond := range pods[len(pods)-1].Status.Conditions {
			if cond.Type == corev1.PodScheduled && cond.Reason == corev1.PodReasonUnschedulable {
				msg = cond.Message
			}
		}
		n := unschedulable(msg)
		taints := 0
		for reason, count := range n {
			if strings.HasPrefix(reason, "node(s) had untolerated taint") {
				taints += count
				delete(n, reason)
			}
		}
		if n["cannot allocate all claims"] != workers || taints != controlPlanes || len(n) != 1 {
			c.fail("the waiter's last PodScheduled is %q, want %d nodes that cannot allocate all claims and %d with taints", msg, workers, controlPlanes)
		}
	}
	devices := map[string]bool{}
	for _, r := range running {
		res := r.Claim.Status.ReservedFor
		if len(res) != 1 || res[0].Resource != "pods" || res[0].UID != r.Pod.UID || r.Claim.Status.Allocation == nil ||
			len(r.Claim.Status.Allocation.Devices.Results) != 1 {
			c.fail("claim %s of %s is not allocated one device and reserved for its Pod alone", r.Claim.UID, r.Pod.Name)
			continue
		}
		d := r.Claim.Status.Allocation.Devices.Results[0]
		if devices[d.Pool+"/"+d.Device] {
			c.fail("%s holds %s/%s, which another relay holds too", r.Pod.Name, d.Pool, d.Device)
		}
		devices[d.Pool+"/"+d.Device] = true
	}
	return c.done()
}

// unschedulable counts the nodes of each reason in a PodScheduled
// message, such as "0/3 nodes are available: 1 node(s) had untolerated
// taint(s), 2 cannot allocate all claims. preemption: ...". It returns
// nil for another form.
func unschedulable(msg string) map[string]int {
	_, rest, ok := strings.Cut(msg, " nodes are available: ")
	if !ok {
		return nil
	}
	rest, _, _ = strings.Cut(rest, ". preemption:")
	n := map[string]int{}
	for item := range strings.SplitSeq(strings.TrimSuffix(rest, "."), ", ") {
		count, reason, _ := strings.Cut(item, " ")
		c, err := strconv.Atoi(count)
		if err != nil {
			return nil
		}
		n[reason] += c
	}
	return n
}
