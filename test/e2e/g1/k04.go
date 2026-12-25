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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Request is a request sent to the API server to see what admission does
// with it. Policy and Message are the ValidatingAdmissionPolicy and the
// message that should deny it, both empty when any policy may; a
// Control is one that admission should let through. Reply is the
// server's answer.
type Request struct {
	Name, Policy, Message string
	Control, Allowed      bool
	Reply                 string
}

// RejectsAs judges kind, such as k04-admission-rejects: admission denies
// each request with its policy and message, and lets each control
// through. A request that is let through fails it. One denied otherwise,
// or a control that is denied, tested nothing and voids it.
func RejectsAs(kind string, requests []Request) Observation {
	c := check{kind: kind}
	for _, r := range requests {
		denied := strings.Contains(r.Reply, fmt.Sprintf("ValidatingAdmissionPolicy '%s", r.Policy)) &&
			strings.Contains(r.Reply, "denied request: "+r.Message)
		switch {
		case r.Control && !r.Allowed:
			c.voidf("precondition", "the control %s was not allowed: %s", r.Name, r.Reply)
		case !r.Control && r.Allowed:
			c.fail("admission allowed %s", r.Name)
		case !r.Control && !denied:
			c.voidf("precondition", "%s was refused, but not by %q with %q: %s", r.Name, r.Policy, r.Message, r.Reply)
		}
	}
	if len(requests) == 0 {
		c.voidf("observation-requirement", "no request was sent")
	}
	return c.done()
}

// Shared is what K04's watch-negative control saw. With the binding of
// the policy that denies it deleted (Unbound), a second Pod names
// relay-1's claim and runs on relay-1's node. Before is the claim before
// the second Pod, and Claims its versions that a watch saw from then
// until just after End, without a break if Whole. After is the claim at
// End, if it was read. Journal is kubelet's journal of
// the node in journalctl's short-iso-precise form, and Record the record
// of the node's dra-voip-node at End, whose last event before the second
// Pod was made is Mark. Gate is relay-1's gateIngress, and Slices,
// Quarantines and Events what the API held at End.
type Shared struct {
	Unbound     bool
	Node        string
	Second      corev1.Pod
	Before      resourceapi.ResourceClaim
	Claims      []resourceapi.ResourceClaim
	Whole       bool
	After       resourceapi.ResourceClaim
	Journal     string
	Record      []events.Event
	Mark        events.Event
	End         time.Time
	Gate        files.EndpointListener
	Slices      []resourceapi.ResourceSlice
	Quarantines []v1alpha1.BlockQuarantine
	Events      []corev1.Event
}

// versions returns the versions of the claim that the watch saw, with
// After as the last one when it broke.
func (s Shared) versions() []resourceapi.ResourceClaim {
	if s.Whole {
		return s.Claims
	}
	return append(slices.Clone(s.Claims), s.After)
}

// sharedInput returns what the files of a watch-negative run hold.
func sharedInput(f *runFiles) Shared {
	end := f.snapshot("2-shared")
	relay := f.snapshot("1-running").relay("voip-ns1", "relay-1")
	node := f.node(relay.Pod)
	s := Shared{
		Unbound:     f.unbound("relay-pods.dra.voip"),
		Node:        node,
		Second:      end.relay("voip-ns1", "second").Pod,
		Before:      relay.Claim,
		Whole:       f.whole("claims"),
		After:       end.relay("voip-ns1", "relay-1").Claim,
		Journal:     string(f.read("logs/kubelet-" + node + "-iso.log")),
		Record:      f.record("dra-voip-node-" + node),
		Mark:        f.last("dra-voip-node-before-second"),
		Gate:        f.gate("relay-1"),
		Slices:      end.slices,
		Quarantines: end.quarantines,
		Events:      end.events,
	}
	f.decode("end.json", &s.End)
	for _, cl := range watchedBy[resourceapi.ResourceClaim](f, "claims") {
		if len(cl.OwnerReferences) > 0 && cl.OwnerReferences[0].UID == relay.Pod.UID {
			s.Claims = append(s.Claims, cl)
		}
	}
	return s
}

// NoSecondPrepare judges k04-no-second-prepare: a version of the claim
// is reserved for the second Pod too, each allocated version of it keeps
// its device, and from the second Pod on neither kubelet's journal nor
// dra-voip-node's record shows a Prepare of the claim. A second Pod that
// does not share the claim as set up voids it and nothing else is
// judged; a watch that broke, a journal that does not cover that time, or
// a record that does not go on from Mark without a gap, voids it too.
func NoSecondPrepare(s Shared) Observation {
	c := check{kind: "k04-no-second-prepare"}
	uid := string(s.Before.UID)
	c.shared(s)
	if len(c.void) > 0 {
		return c.done()
	}
	watchBroke(&c, "claim "+uid, s.Claims, s.Whole)
	for _, cl := range s.versions() {
		// Skip another claim of relay-1, and this one once its last
		// consumer ended and it was deallocated.
		if cl.UID != s.Before.UID || cl.Status.Allocation == nil {
			continue
		}
		if b, a := device(s.Before), device(cl); b == "" || a != b {
			c.fail("claim %s had device %q before the second Pod and %q at resourceVersion %s", uid, b, a, cl.ResourceVersion)
		}
	}
	start := s.Second.CreationTimestamp.Time
	calls, first, last := kubeletLines(s.Journal, `"Calling NodePrepareResources rpc"`, `uid:\"`+uid+`\"`)
	if first.IsZero() || first.After(start) || last.Before(s.End) {
		c.voidf("observation-requirement", "kubelet's journal runs from %s to %s, not over %s to %s", first, last, start, s.End)
	}
	for _, t := range calls {
		if !t.Before(start) {
			c.fail("kubelet called NodePrepareResources for claim %s at %s, after the second Pod was made", uid, t)
		}
	}
	after, ok := Since(s.Record, s.Mark)
	if !ok {
		c.voidf("observation-requirement", "dra-voip-node's record has a gap or is not the one of event %d", s.Mark.Seq)
	}
	for _, e := range after {
		var d struct{ Claims []string }
		if e.Kind == "prepare" && json.Unmarshal(e.Data, &d) == nil && slices.Contains(d.Claims, uid) {
			c.fail("dra-voip-node got a Prepare of claim %s in event %d", uid, e.Seq)
		}
	}
	return c.done()
}

// shared voids c unless the second Pod shares the claim as the control
// sets it up; then nothing else is judged. It reports whether the second
// Pod got the claim: the watch saw it reserved for the Pod, which one that
// broke may have missed, or a container of the Pod was started.
func (c *check) shared(s Shared) bool {
	if !s.Unbound {
		c.voidf("precondition", "the binding of relay-pods.dra.voip was still there")
	}
	if s.Second.Spec.NodeName != s.Node {
		c.voidf("precondition", "the second Pod is on %q, not on %s", s.Second.Spec.NodeName, s.Node)
	}
	reserved := slices.ContainsFunc(s.versions(), func(cl resourceapi.ResourceClaim) bool {
		return slices.ContainsFunc(cl.Status.ReservedFor, func(r resourceapi.ResourceClaimConsumerReference) bool { return r.UID == s.Second.UID })
	})
	if s.Whole && !reserved {
		c.voidf("precondition", "the watch of claim %s never saw it reserved for the second Pod %s", s.Before.UID, s.Second.UID)
	}
	return reserved || slices.ContainsFunc(s.Second.Status.ContainerStatuses, func(cs corev1.ContainerStatus) bool { return cs.ContainerID != "" })
}

// publishBound is one periodic round plus the 10 s a slice may lag before the node reports it out of sync.
const publishBound = reconcile.Period + 10*time.Second

// Quarantine judges k04-quarantine: from Mark on, dra-voip-node moves the
// shared claim's block to Quarantined and no socket set it records lists
// two sockets on relay-1's gateIngress; a BlockQuarantine and an Event
// name the block, and at End the driver's slice publishes its device
// with the NoSchedule taint dra.voip/state=Quarantined. A missing taint
// fails it only when End is publishBound after the BlockQuarantine's
// time, or there is none; before that, or with no slice of the node, it
// voids it.
func Quarantine(s Shared) Observation {
	c := check{kind: "k04-quarantine"}
	reserved := c.shared(s)
	if len(c.void) > 0 {
		return c.done()
	}
	watchBroke(&c, "claim "+string(s.Before.UID), s.Claims, s.Whole)
	_, block, _ := strings.Cut(device(s.Before), "/")
	after, ok := Since(s.Record, s.Mark)
	if !ok {
		c.voidf("observation-requirement", "dra-voip-node's record has a gap or is not the one of event %d", s.Mark.Seq)
	}
	proto, local := socketOf(s.Gate)
	quarantined := false
	for _, e := range after {
		var d struct {
			Block, To string
			Sockets   []struct {
				Proto sockdiag.Proto
				Local string
			}
		}
		if json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		quarantined = quarantined || e.Kind == "block-state" && d.To == "Quarantined"
		n := 0
		for _, k := range d.Sockets {
			if k.Proto == proto && k.Local == local {
				n++
			}
		}
		if e.Kind == "socket-set" && n > 1 {
			c.fail("event %d lists %d sockets on gateIngress %s", e.Seq, n, local)
		}
	}
	// A second Pod that did not get the claim makes nothing quarantine it.
	if !reserved && !quarantined {
		return c.done()
	}
	if ok && !quarantined {
		c.fail("dra-voip-node did not move %s to Quarantined", block)
	}
	state, seen := stateTaint(s.Slices, s.Node, block)
	at := quarantinedAt(s.Quarantines, s.Node, block)
	switch {
	case !seen:
		c.voidf("observation-requirement", "no slice of %s was there at %s", s.Node, s.End)
	case state == "Quarantined":
	case s.End.Before(at.Add(publishBound)):
		c.voidf("observation-requirement", "the slices were read %s after the quarantine, within the %s a taint may take", s.End.Sub(at), publishBound)
	default:
		c.fail("no slice of %s publishes %s with the taint dra.voip/state=Quarantined:NoSchedule", s.Node, block)
	}
	if !slices.ContainsFunc(s.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Node == s.Node && q.Spec.Block == block }) {
		c.fail("no BlockQuarantine names %s on %s", block, s.Node)
	}
	if !slices.ContainsFunc(s.Events, func(e corev1.Event) bool { return strings.Contains(e.Message, block) }) {
		c.fail("no Event names %s", block)
	}
	return c.done()
}

// stateTaint returns the NoSchedule dra.voip/state taint that the
// driver's slices of node publish on device block, and whether node has
// such a slice.
func stateTaint(published []resourceapi.ResourceSlice, node, block string) (state string, seen bool) {
	for _, sl := range published {
		if sl.Spec.Driver != endpoint.DriverName || sl.Spec.NodeName == nil || *sl.Spec.NodeName != node {
			continue
		}
		seen = true
		for _, d := range sl.Spec.Devices {
			if s := DeviceState(d); d.Name == block && s != "" {
				state = s
			}
		}
	}
	return state, seen
}

// DeviceState returns the value of d's NoSchedule dra.voip/state taint,
// or "" without one.
func DeviceState(d resourceapi.Device) string {
	for _, t := range d.Taints {
		if t.Key == "dra.voip/state" && t.Effect == resourceapi.DeviceTaintEffectNoSchedule {
			return t.Value
		}
	}
	return ""
}

// quarantinedAt returns the time of the BlockQuarantine of block on node,
// or the zero time.
func quarantinedAt(qs []v1alpha1.BlockQuarantine, node, block string) time.Time {
	i := slices.IndexFunc(qs, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Node == node && q.Spec.Block == block })
	if i < 0 {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, qs[i].Spec.ObservedAt)
	return t
}

// device returns the pool and device of a claim's one allocated device,
// or "".
func device(cl resourceapi.ResourceClaim) string {
	if a := cl.Status.Allocation; a != nil && len(a.Devices.Results) == 1 {
		return a.Devices.Results[0].Pool + "/" + a.Devices.Results[0].Device
	}
	return ""
}

// kubeletLines returns the times of the lines of a kubelet journal, in
// journalctl's short-iso-precise form, that hold every one of marks with
// each run of white space read as one space, and the times of its first
// and last lines.
func kubeletLines(journal string, marks ...string) (calls []time.Time, first, last time.Time) {
	for l := range strings.Lines(journal) {
		stamp, _, _ := strings.Cut(l, " ")
		t, err := time.Parse("2006-01-02T15:04:05.999999Z07:00", stamp)
		if err != nil {
			continue
		}
		if first.IsZero() {
			first = t
		}
		last = t
		l = strings.Join(strings.Fields(l), " ")
		if !slices.ContainsFunc(marks, func(m string) bool { return !strings.Contains(l, m) }) {
			calls = append(calls, t)
		}
	}
	return calls, first, last
}

// Since returns the events of record after mark, the last event of an
// earlier read, and whether record holds mark, has no gap and shows a stop
// of each process that a restart ended after mark: one that was killed may
// have lost its last events. If record lacks mark, the events after it are
// those of its process with a higher sequence number and those of others
// with a later time; there are none for a mark without a time.
func Since(record []events.Event, mark events.Event) ([]events.Event, bool) {
	i := slices.IndexFunc(record, func(e events.Event) bool { return e.Seq == mark.Seq && e.Realtime == mark.Realtime })
	switch {
	case i < 0 && mark.Realtime == 0:
		return nil, false
	case i < 0:
		return slices.DeleteFunc(slices.Clone(record), func(e events.Event) bool {
			if mark.Process != "" && e.Process == mark.Process {
				return e.Seq <= mark.Seq
			}
			return e.Realtime <= mark.Realtime
		}), false
	}
	after, stopped := record[i+1:], false
	for _, e := range after {
		if e.Seq == 1 && !stopped {
			return after, false
		}
		stopped = e.Kind == "stop"
	}
	return after, gap(record) == 0
}

// Admin is what K04's adminaccess-prepare control saw. With the binding
// of the policy on claim templates deleted (Unbound), voip-ns1 labeled
// for admin access (Labeled) and its RoleBinding letting dra-voip-node
// read claims (Bound), a Pod there got Claim from a template that asks
// for admin access. Record is the record of dra-voip-node on the Pod's
// node, whose last event before the Pod was made is Mark.
type Admin struct {
	Unbound, Labeled, Bound bool
	Claim                   resourceapi.ResourceClaim
	Record                  []events.Event
	Mark                    events.Event
}

// adminInput returns what the files of an adminaccess-prepare run hold.
func adminInput(f *runFiles) Admin {
	end := f.snapshot("2-admin")
	relay := end.relay("voip-ns1", "admin")
	var ns corev1.Namespace
	var rb rbacv1.RoleBinding
	f.decode("namespace.json", &ns)
	f.decode("rolebinding.json", &rb)
	a := Admin{
		Unbound: f.unbound("resourceclaimtemplates.dra.voip"),
		Labeled: ns.Labels["resource.kubernetes.io/admin-access"] == "true",
		Bound: slices.ContainsFunc(rb.Subjects, func(s rbacv1.Subject) bool {
			return s.Kind == "ServiceAccount" && s.Namespace == "dra-voip-system" && s.Name == "dra-voip-node"
		}),
		Claim: relay.Claim,
		Mark:  f.last("dra-voip-node-before-admin"),
	}
	node := relay.Pod.Spec.NodeName
	if al := a.Claim.Status.Allocation; node == "" && al != nil {
		// The Pod was not scheduled: take the node of the claim's pool.
		for _, s := range end.slices {
			if s.Spec.NodeName != nil && slices.ContainsFunc(al.Devices.Results, func(r resourceapi.DeviceRequestAllocationResult) bool { return r.Pool == s.Spec.Pool.Name }) {
				node = *s.Spec.NodeName
			}
		}
	}
	// Without a node there is no record, which AdminPrepare voids.
	if node != "" {
		a.Record = f.record("dra-voip-node-" + node)
	}
	return a
}

// AdminPrepare judges k04-adminaccess-prepare-reject: Prepare refuses the
// claim by item 2's check of admin access, and never prepares it, nor
// does any block go to Prepared. A setup that does not let the claim
// reach Prepare with admin access voids it, and nothing else is judged.
// Unless dra-voip-node refused it so, the check was not reached, which
// voids it too.
func AdminPrepare(a Admin) Observation {
	c := check{kind: "k04-adminaccess-prepare-reject"}
	uid := string(a.Claim.UID)
	if !a.Unbound {
		c.voidf("precondition", "the binding of resourceclaimtemplates.dra.voip was still there")
	}
	if !a.Labeled || !a.Bound {
		c.voidf("precondition", "voip-ns1 has the admin access label %v and dra-voip-node's RoleBinding %v", a.Labeled, a.Bound)
	}
	if al := a.Claim.Status.Allocation; al == nil || len(al.Devices.Results) != 1 || al.Devices.Results[0].AdminAccess == nil || !*al.Devices.Results[0].AdminAccess {
		c.voidf("environment-assumption", "claim %s is not allocated one device with admin access", uid)
	}
	if len(c.void) > 0 {
		return c.done()
	}
	after, ok := Since(a.Record, a.Mark)
	if !ok {
		c.voidf("observation-requirement", "dra-voip-node's record has a gap or is not the one of event %d", a.Mark.Seq)
	}
	refused := false
	for _, e := range after {
		var d struct{ Claim, CDIID, Error, Block, To string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "block-state" && d.To == "Prepared":
			c.fail("%s went to Prepared in event %d", d.Block, e.Seq)
		case e.Kind != "prepare-result" || d.Claim != uid:
		case d.CDIID != "":
			c.fail("dra-voip-node prepared claim %s in event %d", uid, e.Seq)
		case strings.Contains(d.Error, "allocation with admin access or tolerations"):
			refused = true
		}
	}
	if ok && !refused {
		c.voidf("observation-requirement", "dra-voip-node never refused claim %s for its admin access", uid)
	}
	return c.done()
}
