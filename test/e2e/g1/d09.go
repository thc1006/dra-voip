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
	"reflect"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
)

// Publishers is what D09-MVP measured on the first worker while a second
// publisher was tried there: at each poll, the UIDs of the Pods of the
// chart's dra-voip-node DaemonSet there that were not being deleted;
// each version of its slices a watch saw (Whole
// when it ran throughout); and the devices and owners of its slices
// before and after. Block is the block relay-1 holds, if a relay runs,
// and Kept whether relay-1 ran on with no new conflict in the record.
// Setup says why the variant's setup did not hold, if it did not. Same
// is whether the variant needs the slices the same after: an upgrade
// publishes them again, with new times on their taints. Upgrade is what
// an upgrade measured of the Pods' containers.
type Publishers struct {
	Setup         string
	Polls         [][]string
	Slices        []resourceapi.ResourceSlice
	Whole         bool
	Before, After []resourceapi.ResourceSlice
	Block         string
	Kept, Same    bool
	Upgrade       *Upgrade
}

// Upgrade is what D09-MVP's upgrade measured on the first worker: each
// version of the chart's dra-voip-node Pods there that a watch got, in
// its order (Whole when it ran throughout), the UID of the Pod before the
// upgrade, and, by the UID of each other Pod, the times of the register
// events in its containers' logs, when all of them were read.
type Upgrade struct {
	Pods      []corev1.Pod
	Whole     bool
	Old       string
	Registers map[string][]time.Time
}

// OnePublisher judges d09-one-publisher: never two dra-voip-node Pods of
// the chart on the node, relay-1's block never published without its taint,
// relay-1 kept, and, if the variant needs it, the node's slices the same
// before and after.
func OnePublisher(p Publishers) Observation {
	c := check{kind: "d09-one-publisher"}
	if p.Setup != "" {
		c.voidf("precondition", "%s", p.Setup)
		return c.done()
	}
	if len(p.Polls) == 0 || !p.Whole || (p.Same && len(p.Before) == 0) {
		c.voidf("observation-requirement", "%d polls, slice watch whole %t, %d slices before", len(p.Polls), p.Whole, len(p.Before))
	}
	for i, pods := range p.Polls {
		if len(pods) > 1 {
			c.fail("poll %d found %d dra-voip-node Pods on the node: %v", i, len(pods), pods)
		}
	}
	for _, s := range p.Slices {
		for _, d := range s.Spec.Devices {
			if p.Block != "" && d.Name == p.Block && len(d.Taints) == 0 {
				c.fail("%s is published without a taint in slice %s at resourceVersion %s", d.Name, s.Name, s.ResourceVersion)
			}
		}
	}
	if p.Block != "" && !p.Kept {
		c.fail("relay-1 did not run on, or the record has a new conflict")
	}
	if p.Same && len(p.Before) > 0 && !reflect.DeepEqual(content(p.Before), content(p.After)) {
		c.fail("the node's slices changed: %v, then %v", content(p.Before), content(p.After))
	}
	if p.Upgrade != nil {
		p.Upgrade.overlap(&c)
	}
	return c.done()
}

// overlap checks that no other dra-voip-node registered, and so began to
// publish, before the old one's container finished. A Pod the watch
// first saw after that was created after it. finishedAt has whole
// seconds, so a register within that second cannot be ordered.
func (u *Upgrade) overlap(c *check) {
	end := slices.IndexFunc(u.Pods, func(p corev1.Pod) bool { return string(p.UID) == u.Old && !finished(p).IsZero() })
	if !u.Whole || end < 0 {
		c.voidf("observation-requirement", "Pod watch whole %t, the end of the old Pod %s seen %t", u.Whole, u.Old, end >= 0)
		return
	}
	f := finished(u.Pods[end])
	seen := map[string]bool{u.Old: true}
	for _, p := range u.Pods[:end] {
		uid := string(p.UID)
		if seen[uid] {
			continue
		}
		seen[uid] = true
		regs, ok := u.Registers[uid]
		if !ok {
			c.voidf("observation-requirement", "Pod %s was there before the old one ended, and not all its logs were read", uid)
		}
		for _, r := range regs {
			switch {
			case r.Before(f):
				c.fail("Pod %s registered at %s, before the old dra-voip-node finished at %s", uid, r.Format(time.RFC3339Nano), f.Format(time.RFC3339))
			case r.Before(f.Add(time.Second)):
				c.voidf("observation-requirement", "Pod %s registered at %s, in the second the old one finished", uid, r.Format(time.RFC3339Nano))
			}
		}
	}
}

// finished returns when the last of p's containers finished, or the zero
// time while one has not.
func finished(p corev1.Pod) time.Time {
	var f time.Time
	for _, s := range p.Status.ContainerStatuses {
		if s.State.Terminated == nil {
			return time.Time{}
		}
		if t := s.State.Terminated.FinishedAt.Time; t.After(f) {
			f = t
		}
	}
	return f
}

// content returns the owners and devices of each slice, in order.
func content(ss []resourceapi.ResourceSlice) [][2]any {
	var out [][2]any
	for _, s := range ss {
		out = append(out, [2]any{s.OwnerReferences, s.Spec.Devices})
	}
	return out
}

// Second is what D09-MVP measured of a second dra-voip-node DaemonSet's
// Pod: whether it was scheduled on the first worker, how often its
// container ended, its log and the message its container ended with.
// Its Ready condition says nothing: with the host's network its probe
// reaches the first one's /readyz.
type Second struct {
	Scheduled    bool
	Exits        int
	Log, Message string
}

// SecondRefused judges d09-second-refused of a second DaemonSet: its
// dra-voip-node never registers, says in its log that the
// single-instance socket is held, and ends. A /readyz port held first
// leaves the socket untried.
func SecondRefused(s Second) Observation {
	c := check{kind: "d09-second-refused"}
	if !s.Scheduled {
		c.voidf("precondition", "the second dra-voip-node Pod did not run on the node")
		return c.done()
	}
	record, err := ReadEvents(strings.NewReader(s.Log))
	if err == nil && slices.ContainsFunc(record, func(e events.Event) bool { return e.Kind == "register" }) {
		c.fail("the second dra-voip-node registered with kubelet")
	}
	if s.Exits == 0 {
		c.fail("the second dra-voip-node did not end")
	}
	said := s.Log + "\n" + s.Message
	switch {
	case strings.Contains(said, "another dra-voip-node holds @dra-voip-node"):
	case strings.Contains(said, "for /readyz is held by"):
		c.voidf("observation-requirement", "the second dra-voip-node ended on the /readyz port before it reached the single-instance socket")
	case strings.TrimSpace(said) == "":
		c.voidf("observation-requirement", "neither the log nor the end of the second dra-voip-node was read")
	default:
		c.fail("the second dra-voip-node does not say that the single-instance socket is held")
	}
	return c.done()
}

// WritesRefused judges d09-second-refused of writes of a dra.voip slice
// by another identity: the slices' admission policy denies each. A write
// that RBAC or the schema refused never reached it.
func WritesRefused(errs []string) Observation {
	c := check{kind: "d09-second-refused"}
	if len(errs) == 0 {
		c.voidf("observation-requirement", "no write was tried")
	}
	for i, e := range errs {
		switch {
		case e == "":
			c.fail("write %d of a dra.voip slice by another identity succeeded", i+1)
		case !strings.Contains(e, "ValidatingAdmissionPolicy 'resourceslices.dra.voip'") || !strings.Contains(e, "denied request"):
			c.voidf("precondition", "write %d was refused before the slices' admission policy: %s", i+1, e)
		}
	}
	return c.done()
}
