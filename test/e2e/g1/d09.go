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
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Publishers is what D09-MVP measured on the first worker while a second
// publisher was tried there: at each poll, the UIDs of the Pods of the
// chart's dra-voip-node DaemonSet there that were not being deleted;
// each version of its slices a watch saw (Whole
// when it ran throughout); and the devices and owners of its slices
// before and after. Block is the block relay-1 holds, if a relay runs,
// and Kept whether relay-1 ran on with no new conflict in the record.
// Tainted is whether that block was published with its taint within 15 s
// of relay-1 being Ready, and Started whether a dra-voip-node had started
// there by then. Same is whether the variant needs the slices the same
// after: an upgrade publishes them again, with new times on their taints.
// Upgrade is what an upgrade measured of the Pods' containers.
type Publishers struct {
	Polls         [][]string
	Slices        []resourceapi.ResourceSlice
	Whole         bool
	Before, After []resourceapi.ResourceSlice
	Block         string
	Tainted       bool
	Started       bool
	Kept, Same    bool
	Upgrade       *Upgrade
}

// Upgrade is what D09-MVP's upgrade measured on the first worker: each
// version of the chart's dra-voip-node Pods there that a watch got, in
// its order (Whole when it ran throughout), the UID of the Pod before the
// upgrade, and, by the UID of each other Pod, the times of the register
// events and the events read from its containers' logs, oldest first, and
// whether some of them were not read. Ready is whether a new Pod became
// the only one there and Ready by End, when the wait for it ended.
type Upgrade struct {
	Pods      []corev1.Pod
	Whole     bool
	Old       string
	Registers map[string][]time.Time
	Records   map[string][]events.Event
	Unread    map[string]bool
	Ready     bool
	End       time.Time
}

// nodeRecord returns the events in log, the log of a container of a new
// dra-voip-node, and whether log is whole. dra-voip-node records its self
// check as soon as it runs, so a log without an event is not.
func nodeRecord(log []byte) ([]events.Event, bool) {
	record, err := ReadEvents(bytes.NewReader(log))
	return record, err == nil && len(record) > 0
}

// readyAfter is how long the new dra-voip-node has to be Ready. In earlier
// upgrades, by kubelet's times, it was Ready 6 s after its container's start.
const readyAfter = 60 * time.Second

// OnePublisher judges d09-one-publisher: never two dra-voip-node Pods of
// the chart on the node; relay-1's block, which the slices before the
// variant publish with its taint, never published without it; relay-1
// kept; and, if the variant needs it, the node's slices the same before
// and after.
func OnePublisher(p Publishers) Observation {
	c := check{kind: "d09-one-publisher"}
	if len(p.Polls) == 0 || !p.Whole || (p.Same && len(p.Before) == 0) {
		c.voidf("observation-requirement", "%d polls, slice watch whole %t, %d slices before", len(p.Polls), p.Whole, len(p.Before))
	}
	if len(p.Polls) > 0 && !slices.ContainsFunc(p.Polls, func(pods []string) bool { return len(pods) > 0 }) {
		c.voidf("observation-requirement", "no poll found a dra-voip-node Pod on the node")
	}
	for i, pods := range p.Polls {
		if len(pods) > 1 {
			c.fail("poll %d found %d dra-voip-node Pods on the node: %v", i, len(pods), pods)
		}
	}
	if p.Block != "" && len(p.Slices) == 0 {
		c.voidf("observation-requirement", "the slice watch saw no slice, so relay-1's block %s was not watched", p.Block)
	}
	published := p.Slices
	if p.Block != "" && (!p.Tainted || publishedState(p.Before, p.Block) == "") {
		if p.Started {
			c.fail("relay-1's block %s was not published with its dra.voip/state taint before the upgrade, 15 s after relay-1 was Ready", p.Block)
		} else {
			c.voidf("precondition", "no dra-voip-node had started on the node to publish relay-1's block %s", p.Block)
		}
		published = nil // the watch may begin with one from before the taint
	}
	for _, s := range published {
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
		p.Upgrade.ready(&c)
		p.Upgrade.overlap(&c)
		p.Upgrade.first(&c, p.Block)
	}
	return c.done()
}

// ready checks that a new dra-voip-node was Ready in time. When no
// container of one had started readyAfter before End, or the last version of
// one is Ready and so the old Pod stayed, the upgrade did not get far enough
// to tell.
func (u *Upgrade) ready(c *check) {
	if u.Ready {
		return
	}
	news := slices.DeleteFunc(slices.Clone(u.Pods), func(p corev1.Pod) bool { return string(p.UID) == u.Old })
	i := slices.IndexFunc(news, func(p corev1.Pod) bool {
		at := containerStartedAt(p)
		return !at.IsZero() && u.End.Sub(at) >= readyAfter
	})
	if i < 0 || ready(news[len(news)-1]) {
		c.voidf("precondition", "the upgrade did not replace the dra-voip-node Pod in time")
		return
	}
	c.fail("the new dra-voip-node Pod %s, started at %s, was not Ready by %s", news[i].UID, containerStartedAt(news[i]).Format(time.RFC3339), u.End.Format(time.RFC3339))
}

// containerStartedAt returns when p's current container started, or the zero time if
// it did not. kubelet gives a container that the runtime could not start
// the start time 0, in 1970.
func containerStartedAt(p corev1.Pod) time.Time {
	for _, s := range p.Status.ContainerStatuses {
		switch {
		case s.State.Running != nil:
			return s.State.Running.StartedAt.Time
		case s.State.Terminated != nil && s.State.Terminated.StartedAt.Unix() > 0:
			return s.State.Terminated.StartedAt.Time
		}
	}
	return time.Time{}
}

// overlap checks that no other dra-voip-node registered, and so began to
// publish, before the old one's last container finished. A Pod the watch
// first saw after that was created after it. finishedAt has whole
// seconds, so a register within that second cannot be ordered.
func (u *Upgrade) overlap(c *check) {
	var f time.Time // the old Pod's last end that the watch saw, first in version end
	end, ended := len(u.Pods), false
	for i, p := range u.Pods {
		if string(p.UID) != u.Old {
			continue
		}
		t := finished(p)
		ended = !t.IsZero()
		if t.After(f) {
			f, end = t, i
		}
	}
	if !u.Whole || !ended {
		c.voidf("observation-requirement", "Pod watch whole %t, the end of the old Pod %s seen %t", u.Whole, u.Old, ended)
		end = len(u.Pods) // each new Pod may have been beside the old one
	}
	seen := map[string]bool{u.Old: true}
	for _, p := range u.Pods[:end] {
		uid := string(p.UID)
		if seen[uid] {
			continue
		}
		seen[uid] = true
		regs, ok := u.Registers[uid]
		if !ok || u.Unread[uid] {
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

// first checks that a new dra-voip-node published block, and that each
// of its processes did so with the dra.voip/state taint the first time
// (design L231). An unchanged slice gets no new version, so only the
// process's own record shows that publication.
func (u *Upgrade) first(c *check, block string) {
	if block == "" {
		return
	}
	for _, uid := range slices.Sorted(maps.Keys(u.Unread)) {
		c.voidf("observation-requirement", "not all logs of Pod %s were read", uid)
	}
	seen := false
	for _, uid := range slices.Sorted(maps.Keys(u.Records)) {
		if uid == u.Old {
			continue
		}
		for _, proc := range byProcess(u.Records[uid]) {
			for i, e := range proc {
				var d struct{ Devices map[string]string }
				if e.Seq != uint64(i+1) {
					c.voidf("observation-requirement", "event %d of process %q of Pod %s is missing", i+1, e.Process, uid)
					break
				}
				if e.Kind != "publish-resources" {
					continue
				}
				if err := json.Unmarshal(e.Data, &d); err != nil {
					c.voidf("observation-requirement", "event %d of process %q of Pod %s: %v", e.Seq, e.Process, uid, err)
					break
				}
				t, ok := d.Devices[block]
				if !ok {
					continue
				}
				seen = true
				if !slices.ContainsFunc(strings.Split(t, ","), func(x string) bool {
					return strings.HasPrefix(x, "dra.voip/state=") && strings.HasSuffix(x, ":NoSchedule")
				}) {
					c.fail("process %q of Pod %s first published %s without its dra.voip/state taint, in event %d", e.Process, uid, block, e.Seq)
				}
				break
			}
		}
	}
	if !seen {
		c.voidf("observation-requirement", "no record of a new dra-voip-node shows it published %s", block)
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

// publishedState returns the value of the NoSchedule dra.voip/state
// taint with which a slice of ss publishes device block, or "".
func publishedState(ss []resourceapi.ResourceSlice, block string) string {
	for _, s := range ss {
		for _, d := range s.Spec.Devices {
			if v := DeviceState(d); d.Name == block && v != "" {
				return v
			}
		}
	}
	return ""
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
// Pod: whether it was scheduled on the first worker, how many of its
// containers ended, the IDs of those seen ended, the ID of one that still
// ran at the end of the watch and whether it had for 30 s, and by
// ID the logs read.
type Second struct {
	Scheduled bool
	Exits     int
	Ended     []string
	Running   string
	RanOn     bool
	Logs      map[string]string
}

// SecondRefused judges d09-second-refused of a second DaemonSet: two
// containers of its Pod ended, none registered, and each says in its log
// that the single-instance socket is held. A /readyz port held first
// leaves the socket untried.
func SecondRefused(s Second) Observation {
	c := check{kind: "d09-second-refused"}
	if !s.Scheduled {
		c.voidf("precondition", "the second dra-voip-node Pod did not run on the node")
		return c.done()
	}
	if s.Exits < 2 && s.RanOn {
		c.fail("container %d of the second dra-voip-node ran on", s.Exits+1)
	} else if s.Exits < 2 {
		c.voidf("observation-requirement", "%d containers of the second dra-voip-node ended, and no other one ran on", s.Exits)
	}
	if len(s.Ended) < s.Exits {
		c.voidf("observation-requirement", "%d containers of the second dra-voip-node ended, but only %q were seen", s.Exits, s.Ended)
	}
	for _, id := range append(slices.Clone(s.Ended), s.Running) {
		if id == "" {
			continue
		}
		log, ok := s.Logs[id]
		if !ok {
			c.voidf("observation-requirement", "the log of the second dra-voip-node's container %s was not read", id)
			continue
		}
		record, err := ReadEvents(strings.NewReader(log))
		if err != nil {
			c.voidf("observation-requirement", "the log of the second dra-voip-node's container %s: %v", id, err)
		}
		if slices.ContainsFunc(record, func(e events.Event) bool { return e.Kind == "register" }) {
			c.fail("the second dra-voip-node registered with kubelet")
		}
		switch {
		case id == s.Running:
		case strings.Contains(log, "another dra-voip-node holds @dra-voip-node"):
		case strings.Contains(log, "for /readyz is held by"):
			c.voidf("observation-requirement", "the second dra-voip-node ended on the /readyz port before it reached the single-instance socket")
		case strings.TrimSpace(log) == "":
			c.voidf("observation-requirement", "the log of the second dra-voip-node's container %s is empty", id)
		case err != nil: // The rest of the log may say it.
		default:
			c.fail("the second dra-voip-node does not say that the single-instance socket is held")
		}
	}
	return c.done()
}

// A Write is a write the slices' admission policy must deny: its error,
// "" if it went through, and the policy's message for it, "" for any.
type Write struct{ Err, Message string }

// triedWrites is how many writes the variant other-sa tries.
const triedWrites = 3

// WritesRefused judges d09-second-refused of writes of a dra.voip slice
// by another identity, and of another driver's slice by dra-voip-node:
// the slices' admission policy denies each, with its message. A write
// that RBAC or the schema refused never reached it.
func WritesRefused(writes []Write) Observation {
	c := check{kind: "d09-second-refused"}
	if len(writes) != triedWrites {
		c.voidf("observation-requirement", "%d writes were tried, not %d", len(writes), triedWrites)
	}
	for i, w := range writes {
		switch {
		case w.Err == "":
			c.fail("write %d, which the slices' admission policy covers, succeeded", i+1)
		case !strings.Contains(w.Err, "ValidatingAdmissionPolicy 'resourceslices.dra.voip'") || !strings.Contains(w.Err, "denied request"):
			c.voidf("precondition", "write %d was refused before the slices' admission policy: %s", i+1, w.Err)
		case !strings.Contains(w.Err, w.Message):
			c.fail("write %d was denied without %q: %s", i+1, w.Message, w.Err)
		}
	}
	return c.done()
}

// secondReadyzPort keeps D09-MVP's second dra-voip-node off the first one's /readyz port.
const secondReadyzPort = endpoint.NodeReadyzPort + 1

// readyzSource returns src, pkg/endpoint's collision.go, with
// NodeReadyzPort set to port.
func readyzSource(src []byte, port int) ([]byte, error) {
	old := fmt.Appendf(nil, "const NodeReadyzPort = %d\n", endpoint.NodeReadyzPort)
	if bytes.Count(src, old) != 1 {
		return nil, fmt.Errorf("collision.go does not declare %q once", old)
	}
	return bytes.Replace(src, old, fmt.Appendf(nil, "const NodeReadyzPort = %d\n", port), 1), nil
}

// secondDaemonSet returns a copy of dra-voip-node's DaemonSet ds that runs
// on node only, under a name and labels of its own, with image, its
// readiness probe on secondReadyzPort and no metrics listener, and its
// state and /run/dra-voip on other hostPaths if otherPath.
func secondDaemonSet(ds appsv1.DaemonSet, node, image string, otherPath bool) appsv1.DaemonSet {
	labels := map[string]string{"app.kubernetes.io/name": "dra-voip-node-second"}
	spec := *ds.Spec.DeepCopy()
	spec.Selector, spec.Template.Labels = &metav1.LabelSelector{MatchLabels: labels}, labels
	spec.Template.Spec.NodeSelector = map[string]string{corev1.LabelHostname: node}
	c := &spec.Template.Spec.Containers[0]
	c.Image = image
	if p := c.ReadinessProbe; p != nil && p.HTTPGet != nil {
		p.HTTPGet.Port = intstr.FromInt32(secondReadyzPort)
	}
	// The first one holds the port on the node's address, and the port's
	// hostPort would keep the copy from being scheduled.
	c.Args = slices.DeleteFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "--metrics-address=") })
	c.Ports = nil
	for _, v := range spec.Template.Spec.Volumes {
		if h := v.HostPath; otherPath && h != nil && (h.Path == "/var/lib/dra-voip" || h.Path == "/run/dra-voip") {
			h.Path, h.Type = h.Path+"-second", new(corev1.HostPathDirectoryOrCreate)
		}
	}
	return appsv1.DaemonSet{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DaemonSet"},
		ObjectMeta: metav1.ObjectMeta{Name: "dra-voip-node-second", Namespace: ds.Namespace}, Spec: spec}
}
