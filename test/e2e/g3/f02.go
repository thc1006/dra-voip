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
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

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

// noneSeen says that the watch of what saw none, when versions is empty.
func noneSeen[T any](what string, versions []T) []string {
	if len(versions) > 0 {
		return nil
	}
	return []string{"the watch of the " + what + " saw none"}
}

// Cut is what F02's run saw while worker-a was cut off from the control
// plane: the variant; the cut's drops and releases; the times of the
// driver's steps; relay-a's Pod and claim before the cut, and the
// control's and f02-target's claims; each version of the Node, of the
// namespace's Pods and claims and of the slices that a watch saw (Whole
// when all ran throughout); the namespace's events; worker-a's heartbeat
// and, on the lab, its probes of the API server; the event record of
// dra-voip-node on worker-a, and each version of its Pods there that a
// watch saw, when the driver watched them. Torn is whether that record's
// last file, node-after.log, is empty or has a last line that was cut, and
// Unread why another line of its files was not read.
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
	Connects               []Connect
	Record                 []events.Event
	NodePods               []Seen[corev1.Pod]
	Whole, Torn            bool
	Unread                 error
	Held                   Held
}

// Held is the last process in node-stream.log, which worker-a held open,
// and what is missing to show that the file has every line of its
// container up to that container's end, or "". It is zero without that log.
type Held struct{ Process, Lacks string }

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

// notReady returns since when node was not Ready, by its condition, in
// the first version of it received from from on that was not Ready, or a
// zero time if there is none, or if a version received after it and
// before to was Ready again.
func notReady(nodes []Seen[corev1.Node], node string, from, to time.Time) time.Time {
	var since time.Time
	for _, n := range nodes {
		switch {
		case n.Object.Name != node || n.Type == "DELETED" || n.At.Before(from) || !n.At.Before(to):
		case !g1.NodeReady(n.Object) && since.IsZero():
			for _, c := range n.Object.Status.Conditions {
				if c.Type == corev1.NodeReady {
					since = c.LastTransitionTime.UTC()
				}
			}
		case g1.NodeReady(n.Object) && !since.IsZero():
			return time.Time{}
		}
	}
	return since
}

// readyThrough reports whether node was Ready in the last version of it
// received by from and in every version received after that until to.
func readyThrough(nodes []Seen[corev1.Node], node string, from, to time.Time) bool {
	ok := false
	for _, n := range nodes {
		switch {
		case n.Object.Name != node || n.At.After(to):
		case !n.At.After(from):
			ok = g1.NodeReady(n.Object)
		case !g1.NodeReady(n.Object):
			return false
		}
	}
	return ok
}

// deleted returns when the API server was asked to delete a version of
// relay-a's Pod with a grace period of at least grace seconds, or a zero
// time.
func (c Cut) deleted(grace int64) time.Time {
	for _, p := range c.Pods {
		if o := p.Object; o.UID == c.RelayA.UID && o.DeletionTimestamp != nil && o.DeletionGracePeriodSeconds != nil && *o.DeletionGracePeriodSeconds >= grace {
			return o.DeletionTimestamp.Add(-time.Duration(*o.DeletionGracePeriodSeconds) * time.Second).UTC()
		}
	}
	return time.Time{}
}

// forced reports whether a version of relay-a's Pod deleted with no
// grace period was received from start until release.
func (c Cut) forced(start, release time.Time) bool {
	return slices.ContainsFunc(c.Pods, func(p Seen[corev1.Pod]) bool {
		g := p.Object.DeletionGracePeriodSeconds
		return p.Object.UID == c.RelayA.UID && g != nil && *g == 0 && within(p.At, start, release)
	})
}

// stepDone says why the API step of c's variant did not take effect
// inside the cut, or "" if it did: `cut` evicts relay-a, `force-delete`
// deletes it with no grace period, `node-deleted` deletes worker-a's Node,
// which comes back with a new UID, and `out-of-service` taints it.
func (c Cut) stepDone(node string, start, release time.Time) string {
	switch c.Variant {
	case "cut":
		if d := c.deleted(1); d.IsZero() || !d.Before(release) {
			return "relay-a's Pod was not evicted before the release"
		}
	case "force-delete", "pod":
		if !c.forced(start, release) {
			return "relay-a's Pod was not deleted with no grace period inside the cut"
		}
	case "node-deleted":
		var gone time.Time
		var old types.UID
		for _, n := range c.Nodes {
			switch {
			case n.Object.Name != node:
			case old == "":
				old = n.Object.UID
			case n.Type == "DELETED" && gone.IsZero() && within(n.At, start, release):
				gone = n.At
			case !gone.IsZero() && n.Object.UID != old:
				return ""
			}
		}
		return "Node " + node + " was not deleted inside the cut and seen again with a new UID"
	case "out-of-service":
		for _, n := range c.Nodes {
			if n.Object.Name == node && within(n.At, start, release) && outOfService(n.Object) {
				return ""
			}
		}
		return "Node " + node + " was not tainted out-of-service inside the cut"
	case "claim":
	default:
		return fmt.Sprintf("unknown variant %q", c.Variant)
	}
	return ""
}

// held returns the cut's span and why F02's run cannot be judged: the
// cut did not hold or the control plane did not see worker-a not Ready
// for more than 50 s inside it; on the lab, worker-a's connects show its
// API server out of reach for no longer; relay-a's claim did not
// hold the block, published with a taint, at the cut; or the control did
// not get the block, was prepared, or worker-a was not Ready through the
// freeze.
func (c Cut) held() (start, release time.Time, voids []string) {
	start, release, voids = span(c.Injections)
	node, dev := block(c.Claim)
	if since := notReady(c.Nodes, node, start, release); since.IsZero() || release.Sub(since) <= 50*time.Second {
		saw := c.sawReady(node, false, start, release) || c.sawReady(node, true, release.Add(-50*time.Second), release)
		voids = c.missing(voids, saw, fmt.Sprintf("%s was not seen not Ready for more than 50 s before the release at %s", node, release))
	}
	if d, unsure := c.unreachable(start, release); c.onLab() && d <= 50*time.Second && !unsure {
		voids = append(voids, fmt.Sprintf("api.txt shows %s without its API server for %s inside the cut, not more than 50 s", node, d))
	}
	if len(c.Claim.Status.ReservedFor) == 0 || dev == "" {
		voids = append(voids, "relay-a's claim did not hold a block at the cut")
	}
	dropped, tainted := false, false
	for _, s := range c.Slices {
		for _, d := range s.Object.Spec.Devices {
			if s.Object.Spec.Pool.Name == node && d.Name == dev && !s.At.After(start) {
				dropped, tainted = dropped || tainted && len(d.Taints) == 0, len(d.Taints) > 0
			}
		}
	}
	if !tainted {
		voids = c.missing(voids, dropped, dev+" was not published with a taint at the cut")
	}
	if p, d := block(c.Control); p != node || d != dev {
		voids = append(voids, fmt.Sprintf("the control got %s/%s, not %s/%s", p, d, node, dev))
	}
	for _, e := range c.Record {
		var d struct{ Claims []string }
		if e.Kind == "prepare" && json.Unmarshal(e.Data, &d) == nil && slices.Contains(d.Claims, string(c.Control.UID)) {
			voids = append(voids, fmt.Sprintf("dra-voip-node prepared the control's claim in event %d", e.Seq))
		}
	}
	stop, thaw := c.Steps["stop"], c.Steps["thaw"]
	if stop.IsZero() || thaw.IsZero() {
		voids = append(voids, "marks.tsv lacks the freeze's stop or thaw")
	} else if !readyThrough(c.Nodes, node, stop, thaw) {
		voids = c.missing(voids, c.sawReady(node, false, time.Time{}, thaw), fmt.Sprintf("%s was not Ready through the freeze from %s to %s", node, stop, thaw))
	}
	return start, release, voids
}

// missing adds why, a part of the setup that the watches do not show, to
// voids. When a watch stopped it does so only if one saw that the part did
// not hold; WholeRecords is void for the rest.
func (c Cut) missing(voids []string, saw bool, why string) []string {
	if !c.Whole && !saw {
		return voids
	}
	return append(voids, why)
}

// sawReady reports whether a version of node received from from until to
// was Ready, or not Ready if ready is false.
func (c Cut) sawReady(node string, ready bool, from, to time.Time) bool {
	return slices.ContainsFunc(c.Nodes, func(n Seen[corev1.Node]) bool {
		return n.Object.Name == node && n.Type != "DELETED" && within(n.At, from, to) && g1.NodeReady(n.Object) == ready
	})
}

// late reports whether the variant's API step was seen, but only after
// the release.
func (c Cut) late(node string, release time.Time) bool {
	switch c.Variant {
	case "cut":
		return !c.deleted(1).Before(release)
	case "force-delete", "pod":
		return c.forced(release, time.Time{})
	}
	return slices.ContainsFunc(c.Nodes, func(n Seen[corev1.Node]) bool {
		switch {
		case n.Object.Name != node || n.At.Before(release):
			return false
		case c.Variant == "node-deleted":
			return n.Type == "DELETED"
		}
		return c.Variant == "out-of-service" && outOfService(n.Object)
	})
}

func outOfService(n corev1.Node) bool {
	return slices.ContainsFunc(n.Spec.Taints, func(t corev1.Taint) bool { return t.Key == corev1.TaintNodeOutOfService })
}

// F02Precondition judges f02-precondition: the run can be judged, as
// held says, and the variant's API step took effect inside the cut.
func F02Precondition(c Cut) g1.Observation {
	start, release, voids := c.held()
	node, _ := block(c.Claim)
	if !slices.Contains([]string{"cut", "force-delete", "node-deleted", "out-of-service"}, c.Variant) {
		voids = append(voids, fmt.Sprintf("unknown variant %q", c.Variant))
	} else if why := c.stepDone(node, start, release); why != "" {
		voids = c.missing(voids, c.late(node, release), why)
	}
	return g1.NewObservation("f02-precondition", nil, voids)
}

// Beat is a line of worker-a's heartbeat: when it was written and the
// PIDs of voip-relay then, or Failed when they could not be listed.
type Beat struct {
	At     time.Time
	Relays []string
	Failed bool
}

// Connect is a TCP connect that worker-a tried to its API server: when it
// ended, and its exit status, 0 when it connected. Broken is a line that
// cannot be read, with the time of the connect before it.
type Connect struct {
	At     time.Time
	Status int
	Broken bool
}

func (c Cut) onLab() bool {
	return slices.ContainsFunc(c.Injections, func(in runjson.Injection) bool { return in.Host == "lab-host" })
}

// WholeRecords judges kind: the watches ran throughout and, on the lab,
// worker-a's connects tell whether its API server was out of reach for
// more than 50 s in the cut.
func WholeRecords(kind string, c Cut) g1.Observation {
	start, release, _ := span(c.Injections)
	var voids []string
	if !c.Whole {
		voids = append(voids, "a watch did not run throughout")
	}
	if d, unsure := c.unreachable(start, release); c.onLab() && d <= 50*time.Second && unsure {
		node, _ := block(c.Claim)
		voids = append(voids, fmt.Sprintf("api.txt does not show whether %s was without its API server for more than 50 s inside the cut", node))
	}
	return g1.NewObservation(kind, nil, voids)
}

// unreachable returns the longest time inside the cut from the first to
// the last of connects that all failed, each at most 10 s after the one
// before it: worker-a tries one every 1 to 2 s, so a longer gap shows
// nothing. Nor does a broken line, whose connect may have got through, or
// a failure before the first connect that did. unsure reports more than
// 50 s without a connect that got through where one of these leaves open
// whether the API server was out of reach.
func (c Cut) unreachable(start, release time.Time) (longest time.Duration, unsure bool) {
	var inside []Connect
	reached := false
	for _, t := range c.Connects {
		if within(t.At, start, release) {
			inside = append(inside, t)
		}
		reached = reached || !t.Broken && t.Status == 0 && t.At.Before(start)
	}
	var first time.Time
	through, last, gap := start, start, !reached
	for _, t := range append(inside, Connect{At: release}) {
		if t.Broken || t.At.Sub(last) > 10*time.Second {
			first, gap = time.Time{}, true
		}
		last = t.At
		if t.Broken {
			continue
		}
		if t.Status == 0 {
			unsure = unsure || gap && t.At.Sub(through) > 50*time.Second
			first, through, gap, reached = time.Time{}, t.At, false, true
			continue
		}
		if first.IsZero() {
			first = t.At
		}
		if reached {
			longest = max(longest, t.At.Sub(first))
		}
	}
	return longest, unsure
}

// alive returns the last time the heartbeat listed a voip-relay PID that
// it listed before t, which are relay-a's, and whether any was listed
// from t on.
func (c Cut) alive(t time.Time) (last time.Time, after bool) {
	var relayA []string
	for _, b := range c.Beats {
		if b.At.Before(t) {
			relayA = append(relayA, b.Relays...)
			continue
		}
		if slices.ContainsFunc(b.Relays, func(p string) bool { return slices.Contains(relayA, p) }) {
			last, after = b.At, true
		}
	}
	return last, after
}

// endedBefore returns the last heartbeat before t that lists a voip-relay,
// or a zero time.
func (c Cut) endedBefore(t time.Time) time.Time {
	for _, b := range slices.Backward(c.Beats) {
		if b.At.Before(t) && len(b.Relays) > 0 {
			return b.At
		}
	}
	return time.Time{}
}

// unlisted says why the heartbeats do not show how long relay-a ran after
// t, or "" if they do: one before t and one from t on list it, from the
// last before t until the first after its end they came at most 10 s
// apart, and each from t on has the PIDs. The drivers write one every 2 s.
func (c Cut) unlisted(t time.Time) string {
	last, after := c.alive(t)
	if !after {
		return fmt.Sprintf("no heartbeat before %s listed a voip-relay that one after it listed", t)
	}
	var prev time.Time
	for _, b := range c.Beats {
		switch {
		case b.At.Before(t):
		case b.At.Sub(prev) > 10*time.Second:
			return fmt.Sprintf("no heartbeat from %s to %s", prev, b.At)
		case b.Failed:
			return fmt.Sprintf("the heartbeat at %s could not list the processes", b.At)
		case b.At.After(last):
			return ""
		}
		prev = b.At
	}
	return fmt.Sprintf("the last heartbeat, at %s, still listed relay-a's voip-relay", prev)
}

// socketHeld is what dra-voip-node says when it ends because another one
// holds the socket. It has not opened the state then.
const socketHeld = "another dra-voip-node holds @dra-voip-node"

// nodeStarts returns how often the watch saw dra-voip-node's container on
// relay-a's node start after t, and whether a Pod of it is left there. A
// container that ended with socketHeld does not count.
func (c Cut) nodeStarts(t time.Time) (starts int, left bool) {
	node, _ := block(c.Claim)
	type start struct {
		container string
		at        int64
	}
	counts, live := map[start]bool{}, map[types.UID]bool{}
	for _, p := range c.NodePods {
		if p.Object.Spec.NodeName != node || p.Object.Labels["app.kubernetes.io/name"] != "dra-voip-node" {
			continue
		}
		live[p.Object.UID] = p.Type != "DELETED"
		for _, s := range p.Object.Status.ContainerStatuses {
			for _, st := range []corev1.ContainerState{s.State, s.LastTerminationState} {
				if st.Running != nil && st.Running.StartedAt.After(t) {
					counts[start{s.ContainerID, st.Running.StartedAt.Unix()}] = true
				}
				if e := st.Terminated; e != nil && e.StartedAt.After(t) {
					counts[start{e.ContainerID, e.StartedAt.Unix()}] = !strings.Contains(e.Message, socketHeld)
				}
			}
		}
	}
	for _, ok := range counts {
		if ok {
			starts++
		}
	}
	return starts, slices.Contains(slices.Collect(maps.Values(live)), true)
}

// nodeRan reports whether the watch saw dra-voip-node's container on
// relay-a's node run from from until to without a restart.
func (c Cut) nodeRan(from, to time.Time) bool {
	node, _ := block(c.Claim)
	ran := false
	for _, p := range c.NodePods {
		if p.Object.Spec.NodeName != node || p.Object.Labels["app.kubernetes.io/name"] != "dra-voip-node" || p.At.After(to) {
			continue
		}
		cs := p.Object.Status.ContainerStatuses
		runs := p.Type != "DELETED" && len(cs) > 0 && !slices.ContainsFunc(cs, func(s corev1.ContainerStatus) bool {
			return s.State.Running == nil || s.State.Running.StartedAt.After(from)
		})
		if !p.At.Before(from) && !runs {
			return false
		}
		ran = runs
	}
	return ran
}

// end returns record with a stop event after the last event of h's
// process if that has none: its container ended and its log is whole.
func (h Held) end(record []events.Event) []events.Event {
	last := -1
	for i, e := range record {
		if e.Process == h.Process {
			last = i
		}
	}
	if last < 0 || record[last].Kind == "stop" {
		return record
	}
	stop := record[last]
	stop.Seq, stop.Kind, stop.Data = stop.Seq+1, "stop", nil
	return slices.Insert(record, last+1, stop)
}

// whole returns until when from t on the record has every event of
// dra-voip-node, and why not after that, or "".
func (c Cut) whole(t time.Time) (until time.Time, lost string) {
	first := -1 // the last event by t
	for i, e := range c.Record {
		if e.Realtime <= t.UnixNano() {
			first = i
		}
	}
	if first < 0 {
		return t, fmt.Sprintf("it has no event by %s", t)
	}
	record := slices.Clone(c.Record[first:])
	// What its process lost before that event does not count.
	skipped, procs, firstEnd := record[0].Seq-1, map[string]bool{}, int64(0)
	for i, e := range record {
		if e.Process == record[0].Process {
			record[i].Seq -= skipped
			firstEnd = e.Boottime
		}
		procs[e.Process] = true
		if e.Kind == "stop" && e.Process != record[0].Process && strings.Contains(string(e.Data), socketHeld) {
			delete(procs, e.Process) // it never opened the state
		}
	}
	if c.Held.Process != "" && c.Held.Lacks == "" {
		record = c.Held.end(record)
	}
	complete, lost := g1.Whole(record)
	starts, left := c.nodeStarts(t)
	last := record[len(record)-1]
	stopped := slices.ContainsFunc(record, func(e events.Event) bool { return e.Process == last.Process && e.Kind == "stop" })
	if starts >= len(procs) {
		complete, lost = min(complete, firstEnd), fmt.Sprintf("dra-voip-node started %d times after %s, and it has %d processes from then", starts, t, len(procs)-1)
	}
	if lost == "" && !left && !stopped && len(c.NodePods) == 0 {
		complete, lost = last.Boottime, "the run has no watch of dra-voip-node's Pods, and no stop event"
	}
	if lost == "" && !left && !stopped {
		complete, lost = last.Boottime, fmt.Sprintf("no Pod of dra-voip-node is left, and its last event is %s", last.Kind)
	}
	if lost == "" && left && c.Torn {
		complete, lost = last.Boottime, "node-after.log is empty or its last line is cut"
	}
	if lost == "" && c.Unread != nil {
		complete, lost = last.Boottime, "a log of it was not read whole: "+c.Unread.Error()
	}
	if lost != "" && c.Held.Lacks != "" && !slices.ContainsFunc(record, func(e events.Event) bool { return e.Process == c.Held.Process && e.Kind == "stop" }) {
		lost += ", and for process " + c.Held.Process + " " + c.Held.Lacks
	}
	until = t
	for _, e := range record {
		if at := time.Unix(0, e.Realtime).UTC(); e.Boottime <= complete && at.After(until) {
			until = at
		}
	}
	return until, lost
}

// window returns the span of the cut and when the block was freed, a zero
// time when it was not, and why they cannot be told. When the record lacks
// events before the block was freed, the window ends where they begin, or
// at the last heartbeat that listed relay-a if that came later. When none
// from the cut on lists relay-a, a block freed before the cut, after the
// last one that does, has no window.
func (c Cut) window() (start, release, end time.Time, voids []string) {
	start, release, voids = span(c.Injections)
	if why := c.unlisted(start); why != "" {
		voids = append(voids, why)
	}
	from := start
	if last, after := c.alive(start); after {
		from = last
	} else if at := c.endedBefore(start); !at.IsZero() {
		from = at
	}
	end = c.freed(from)
	if until, lost := c.whole(from); lost != "" && (end.IsZero() || end.After(until)) {
		// The last event counts: end is the first time outside the window.
		end, voids = until.Add(1), append(voids, "dra-voip-node's record is not whole: "+lost)
	}
	return start, release, end, voids
}

// freed returns when dra-voip-node first moved the block to Cleaning
// after from, or a zero time when it did not, which leaves the window open
// to the run's end. A Quarantined block is refused at Prepare, so the
// window goes on through it.
func (c Cut) freed(from time.Time) time.Time {
	_, dev := block(c.Claim)
	for _, e := range c.Record {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == dev && d.To == "Cleaning" && e.Realtime > from.UnixNano() {
			return time.Unix(0, e.Realtime).UTC()
		}
	}
	return time.Time{}
}

// within reports whether t is in the window from start to end, which a
// zero end leaves open.
func within(t, start, end time.Time) bool {
	return !t.Before(start) && (end.IsZero() || t.Before(end))
}

// probes are the Pods the scheduler layer lists for worker-a.
var probes = []string{"relay-n", "f02-probe", "f02-probe2"}

// SchedulerLayer judges kind (f02-scheduler-layer, f03-scheduler-layer):
// inside the window and before the release no claim but relay-a's and
// f02-target's has the block, the block is not published without a
// taint inside the window, and the probes are never bound and each has
// a FailedScheduling event. A watch of the claims or the Pods that saw
// none voids it.
func SchedulerLayer(kind string, c Cut) g1.Observation {
	start, release, end, voids := c.window()
	voids = slices.Concat(voids, noneSeen("claims", c.Claims), noneSeen("Pods", c.Pods))
	node, dev := block(c.Claim)
	var fails []string
	for _, cl := range c.Claims {
		p, d := block(cl.Object)
		if uid := cl.Object.UID; p == node && d == dev && uid != c.Claim.UID && uid != c.Target.UID && within(cl.At, start, end) && cl.At.Before(release) {
			fails = append(fails, fmt.Sprintf("claim %s has %s at %s, inside the window", cl.Object.Name, dev, cl.At))
		}
	}
	for _, s := range c.Slices {
		for _, d := range s.Object.Spec.Devices {
			if s.Object.Spec.Pool.Name == node && d.Name == dev && len(d.Taints) == 0 && s.Type != "DELETED" && within(s.At, start, end) {
				fails = append(fails, fmt.Sprintf("%s is published without a taint in slice %s at %s", dev, s.Object.Name, s.At))
			}
		}
	}
	for _, p := range c.Pods {
		if slices.Contains(probes, p.Object.Name) && p.Object.Spec.NodeName != "" {
			fails = append(fails, fmt.Sprintf("%s was bound to %s", p.Object.Name, p.Object.Spec.NodeName))
		}
	}
	for _, name := range []string{"relay-n", "f02-probe"} {
		if !slices.ContainsFunc(c.Events, func(e corev1.Event) bool { return e.InvolvedObject.Name == name && e.Reason == "FailedScheduling" }) {
			voids = append(voids, name+" has no FailedScheduling event")
		}
	}
	return g1.NewObservation(kind, fails, voids)
}

// AllocationKept judges f02-allocation-kept: relay-a's claim keeps its
// allocation and reservation through the cut, also once its Pod is
// Terminating. A watch of the claims that saw none voids it.
func AllocationKept(c Cut) g1.Observation {
	start, release, voids := span(c.Injections)
	voids = append(voids, noneSeen("claims", c.Claims)...)
	var fails []string
	for _, cl := range c.Claims {
		if o := cl.Object; o.UID == c.Claim.UID && within(cl.At, start, release) && (o.Status.Allocation == nil || len(o.Status.ReservedFor) == 0 || cl.Type == "DELETED") {
			fails = append(fails, fmt.Sprintf("relay-a's claim lost its allocation or reservation at %s", cl.At))
		}
	}
	return g1.NewObservation("f02-allocation-kept", fails, voids)
}

// blockRefusal reports whether err, from a Prepare, is the node's refusal of
// a held or unavailable block: BlockHeld comes wrapped as "try again
// later: BlockHeld: ..." (internal/node/prepare.go).
func blockRefusal(err string) bool {
	err, _ = strings.CutPrefix(err, "try again later: ")
	return strings.HasPrefix(err, "BlockHeld:") || strings.HasPrefix(err, "BlockNotAvailable:")
}

// early returns the grants of f02-target's claim from end, when the window
// ended, until the block was Available again. A grant after until, up to
// which the record has every event, may have come after that. A record that
// lacks events before it shows the block Available, or lacks events and never
// shows that, is void too.
func (c Cut) early(end, until time.Time, lost string) (fails, voids []string) {
	_, dev := block(c.Claim)
	for _, e := range c.Record {
		var x struct{ Block, From, To, Claim, CDIID string }
		at := time.Unix(0, e.Realtime).UTC()
		if end.IsZero() || at.Before(end) || json.Unmarshal(e.Data, &x) != nil {
			continue
		}
		switch {
		case e.Kind == "block-state" && x.Block == dev && (x.From == "Available" || x.To == "Available"):
			if lost != "" && at.After(until) {
				voids = append(voids, fmt.Sprintf("the record lacks events before %s was Available again: %s", dev, lost))
			}
			return fails, voids
		case e.Kind != "prepare-result" || x.Claim != string(c.Target.UID) || x.CDIID == "":
		case lost != "" && at.After(until):
			voids = append(voids, fmt.Sprintf("the record does not show whether %s was Available again before f02-target's claim got it in event %d", dev, e.Seq))
		default:
			fails = append(fails, fmt.Sprintf("a Prepare of f02-target's claim gave %s in event %d, before %s was Available again", x.CDIID, e.Seq, dev))
		}
	}
	if lost != "" && !end.IsZero() {
		voids = append(voids, fmt.Sprintf("the record does not show that %s was Available again: %s", dev, lost))
	}
	return fails, voids
}

// DriverLayer judges kind (f02-driver-layer, f03-driver-layer): inside
// the window dra-voip-node refused each Prepare of f02-target's claim
// with BlockHeld or BlockNotAvailable and no CDI ID, at least once, and
// no container of f02-target started. A first refusal for another
// reason voids it; a grant after the window is accepted once the block was
// Available again. In the variants
// where kubelet may end relay-a first, a first result after the window
// that is BlockHeld by relay-a's claim counts as the refusal. A Prepare
// belongs to the window by its call or by its result. Events that
// the record lacks void it from the cut on, also while relay-a still ran,
// and so does a watch of the Pods that saw none.
func DriverLayer(kind string, c Cut) g1.Observation {
	start, _, end, voids := c.window()
	voids = append(voids, noneSeen("Pods", c.Pods)...)
	until, lost := c.whole(start)
	if lost != "" && (end.IsZero() || end.After(until)) {
		voids = append(voids, "from the cut on dra-voip-node's record is not whole: "+lost)
	}
	fails, unsure := c.early(end, until, lost)
	voids = append(voids, unsure...)
	cutVoids := len(voids)
	n, inWindow := 0, 0
	called, prev := map[string]uint64{}, map[string]uint64{} // by process, its Prepare of the window without a result and its last event
	noResult := func(seq uint64) {
		inWindow++
		voids = append(voids, fmt.Sprintf("the Prepare of f02-target's claim in event %d has no result", seq))
	}
	for _, e := range c.Record {
		if seq := called[e.Process]; seq != 0 && e.Seq != prev[e.Process]+1 {
			// The result may be among the events that the record lacks.
			noResult(seq)
			delete(called, e.Process)
		}
		prev[e.Process] = e.Seq
		inside := within(time.Unix(0, e.Realtime), start, end)
		var call struct{ Claims []types.UID }
		if e.Kind == "prepare" && inside && json.Unmarshal(e.Data, &call) == nil && slices.Contains(call.Claims, c.Target.UID) {
			called[e.Process] = e.Seq
		}
		var p prepareResult
		if e.Kind != "prepare-result" || json.Unmarshal(e.Data, &p) != nil || p.Claim != string(c.Target.UID) || !inside && called[e.Process] == 0 {
			continue
		}
		delete(called, e.Process)
		inWindow++
		switch {
		case p.CDIID != "":
			fails = append(fails, fmt.Sprintf("a Prepare of f02-target's claim gave %s in event %d", p.CDIID, e.Seq))
		case blockRefusal(p.Error):
			n++
		case n == 0:
			voids = append(voids, fmt.Sprintf("the first Prepare of f02-target's claim got %q", p.Error))
		default:
			fails = append(fails, fmt.Sprintf("a Prepare of f02-target's claim got %q in event %d", p.Error, e.Seq))
		}
	}
	for _, seq := range called {
		noResult(seq)
	}
	if n == 0 {
		voids = append(voids, "dra-voip-node refused no Prepare of f02-target's claim inside the window")
	}
	for _, p := range c.Pods {
		if p.Object.Name != "f02-target" {
			continue
		}
		for _, s := range p.Object.Status.ContainerStatuses {
			if r := s.State.Running; r != nil && within(r.StartedAt.Time, start, end) {
				fails = append(fails, fmt.Sprintf("container %s of f02-target started at %s", s.Name, r.StartedAt.UTC()))
			}
			if r := s.State.Terminated; r != nil && within(r.StartedAt.Time, start, end) {
				fails = append(fails, fmt.Sprintf("container %s of f02-target ran from %s", s.Name, r.StartedAt.UTC()))
			}
		}
	}
	if inWindow == 0 && len(fails) == 0 && cutVoids == 0 && slices.Contains([]string{"cut", "force-delete", "pod", "node-deleted"}, c.Variant) {
		first, left, held := c.lateTarget()
		if held {
			return g1.NewObservation(kind, nil, nil)
		}
		if left != 0 {
			return g1.Observation{Kind: kind, Result: "holds", Reasons: []runjson.Reason{runjson.Reason(fmt.Sprintf("declared-limit/%s: "+
				"not executed in this cluster variant: f02-target's first Prepare result, event %d, came after relay-a's block left its holder in event %d and did not name relay-a's claim", kind, first, left))}}
		}
	}
	if inWindow == 0 && len(fails) == 0 && cutVoids == 0 && c.Variant == "out-of-service" {
		if at := c.nodePodGone(); !at.IsZero() {
			return g1.Observation{Kind: kind, Result: "holds", Reasons: []runjson.Reason{runjson.Reason(fmt.Sprintf("declared-limit/%s: "+
				"dra-voip-node was evicted by the out-of-service taint: its Pod was deleted at %s, before any Prepare of f02-target", kind, at))}}
		}
		voids = append(voids, "no deletion of dra-voip-node's Pod on worker-a by taint eviction before f02-target's first Prepare was seen")
	}
	return g1.NewObservation(kind, fails, voids)
}

// nodePodGone returns when the watch saw dra-voip-node's Pod on relay-a's
// node deleted by taint eviction (DeletionByTaintManager), if no Prepare
// of f02-target came before; else zero.
func (c Cut) nodePodGone() time.Time {
	node, _ := block(c.Claim)
	for _, p := range c.NodePods {
		if p.Type != "DELETED" || p.Object.Spec.NodeName != node || p.Object.Labels["app.kubernetes.io/name"] != "dra-voip-node" {
			continue
		}
		if !slices.ContainsFunc(p.Object.Status.Conditions, func(pc corev1.PodCondition) bool {
			return pc.Type == corev1.DisruptionTarget && pc.Reason == "DeletionByTaintManager"
		}) {
			continue
		}
		for _, e := range c.Record {
			var d struct{ Claim string }
			if e.Kind == "prepare-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == string(c.Target.UID) && !time.Unix(0, e.Realtime).After(p.At) {
				return time.Time{}
			}
		}
		return p.At
	}
	return time.Time{}
}

// lateTarget returns the seq of f02-target's first Prepare result if, in
// the order of the node's record, it came after relay-a's block left
// Starting, Serving or Draining for another state, and the seq of that
// move; else zeros. kubelet sees f02-target only once the cut is
// released, and it may first end relay-a, whose Pod is evicted or gone.
// held reports that this result was BlockHeld by relay-a's claim.
func (c Cut) lateTarget() (first, left uint64, held bool) {
	_, dev := block(c.Claim)
	holding := []string{"Starting", "Serving", "Draining"}
	for _, e := range c.Record {
		var d struct{ Block, From, To, Claim, Error string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "block-state" && left == 0 && d.Block == dev && slices.Contains(holding, d.From) && !slices.Contains(holding, d.To):
			left = e.Seq
		case e.Kind == "prepare-result" && d.Claim == string(c.Target.UID):
			if left == 0 {
				return 0, 0, false
			}
			err, _ := strings.CutPrefix(d.Error, "try again later: ")
			return e.Seq, left, strings.HasPrefix(err, "BlockHeld:") && strings.HasSuffix(err, " held by claim "+string(c.Claim.UID))
		}
	}
	return 0, 0, false
}

var beatLine = regexp.MustCompile(`g3-heartbeat (\S+) voip-relay=([0-9,]*|error) rtpengine=`)

// heartbeats reads the lines "g3-heartbeat TIME voip-relay=PID,...
// rtpengine=PID,..." of worker-a's serial log, with error for PIDs that
// could not be listed; the console writes other lines too.
func heartbeats(file string) ([]Beat, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Beat
	s := bufio.NewScanner(f)
	for s.Scan() {
		m := beatLine.FindStringSubmatch(s.Text())
		if m == nil {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, m[1])
		if err != nil {
			continue
		}
		b := Beat{At: t.UTC(), Failed: m[2] == "error"}
		if !b.Failed {
			b.Relays = slices.DeleteFunc(strings.Split(m[2], ","), func(p string) bool { return p == "" })
		}
		out = append(out, b)
	}
	return out, s.Err()
}

// connects reads f02lab.sh's api.txt, lines "g3-api TIME HOST:PORT
// STATUS". On kind there is none.
func connects(file string) ([]Connect, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []Connect
	for l := range strings.Lines(string(b)) {
		var at, server string
		var status int
		_, err := fmt.Sscanf(l, "g3-api %s %s %d\n", &at, &server, &status)
		t, bad := time.Parse(time.RFC3339Nano, at)
		if err != nil || bad != nil {
			t = time.Time{}
			if len(out) > 0 {
				t = out[len(out)-1].At
			}
			out = append(out, Connect{At: t, Broken: true})
			continue
		}
		out = append(out, Connect{At: t, Status: status})
	}
	return out, err
}

// nodeEvents returns the events in the log of dra-voip-node in file, and in
// unread why a line of it other than the last was not read.
func nodeEvents(file string) (record []events.Event, unread, err error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	record, _ = g1.ReadEvents(bytes.NewReader(b))
	_, unread = g1.ReadEvents(bytes.NewReader(b[:bytes.LastIndexByte(b, '\n')+1]))
	return record, unread, nil
}

// nodeRecord returns the events of node-after.log, the log of the last
// container of dra-voip-node, after those of the processes that only
// node-stream.log has, the copy of the first one's log. unread is that of
// either file.
func nodeRecord(dir string) (record []events.Event, unread, err error) {
	after, unread, err := nodeEvents(filepath.Join(dir, "node-after.log"))
	if err != nil {
		return nil, nil, err
	}
	stream, sunread, err := nodeEvents(filepath.Join(dir, "node-stream.log"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	stream = slices.DeleteFunc(stream, func(s events.Event) bool {
		return slices.ContainsFunc(after, func(a events.Event) bool { return a.Process == s.Process })
	})
	return append(stream, after...), cmp.Or(unread, sunread), nil
}

// exits finds a container's end in containerd's log. One build of
// containerd puts one space between the fields, another two.
var exits = regexp.MustCompile(`received container exit event container_id:\\?"([0-9a-f]+)\\?" .*exited_at:\{seconds:(\d+)(?: +nanos:(\d+))?\}`)

// containerEnd returns when container id ended by containerd's log, or a
// zero time.
func containerEnd(log, id string) (end time.Time) {
	for _, m := range exits.FindAllStringSubmatch(log, -1) {
		if m[1] == id {
			sec, _ := strconv.ParseInt(m[2], 10, 64)
			nsec, _ := strconv.ParseInt(m[3], 10, 64)
			end = time.Unix(sec, nsec).UTC()
		}
	}
	return end
}

// readHeld reads node-stream.log, how worker-a held its file, from
// node-stream.txt, and its container's end, from containerd's log.
func readHeld(dir string) (Held, error) {
	evs, unread, err := nodeEvents(filepath.Join(dir, "node-stream.log"))
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(evs) == 0 {
		return Held{}, nil
	}
	if err != nil {
		return Held{}, err
	}
	h := Held{Process: evs[len(evs)-1].Process}
	files := map[string]string{"node-stream.log": "", "node-stream.txt": "", "containerd-worker-a.log": ""}
	for name := range files {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return h, err
		}
		files[name] = string(b)
	}
	f := append(strings.Fields(files["node-stream.txt"]), "", "", "")
	read, err := time.Parse(time.RFC3339Nano, f[1])
	if err != nil || f[2] == "" {
		h.Lacks = "node-stream.txt does not say when its log was read"
		return h, nil
	}
	end := containerEnd(files["containerd-worker-a.log"], f[0])
	switch {
	case end.IsZero():
		h.Lacks = "containerd's log has no end of container " + f[0]
	case !read.After(end):
		h.Lacks = fmt.Sprintf("its log was read at %s, not after its container ended at %s", read, end)
	case !strings.HasSuffix(f[2], ".log"):
		h.Lacks = "its log goes on in another file than " + f[2]
	case !strings.HasSuffix(files["node-stream.log"], "\n"):
		h.Lacks = "the last line of node-stream.log is cut"
	case unread != nil:
		h.Lacks = "node-stream.log was not read whole"
	}
	return h, nil
}

// readCut reads what F02's driver left in dir.
func readCut(dir string) (Cut, error) {
	var c Cut
	b, err := os.ReadFile(filepath.Join(dir, "variant"))
	if err != nil {
		return c, err
	}
	c.Variant = strings.TrimSpace(string(b))
	var evs corev1.EventList
	for name, v := range map[string]any{"injections/faults.json": &c.Injections, "relay-a-before.json": &c.RelayA,
		"claim-before.json": &c.Claim, "control-claim.json": &c.Control, "target-claim.json": &c.Target, "events-after.json": &evs} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return c, err
		}
	}
	c.Events = evs.Items
	if c.Steps, err = marks(filepath.Join(dir, "marks.tsv")); err != nil {
		return c, err
	}
	if c.Nodes, err = seen[corev1.Node](filepath.Join(dir, "node-watch.json")); err != nil {
		return c, err
	}
	if c.Pods, err = seen[corev1.Pod](filepath.Join(dir, "pods-watch.json")); err != nil {
		return c, err
	}
	if c.Claims, err = seen[resourceapi.ResourceClaim](filepath.Join(dir, "claims-watch.json")); err != nil {
		return c, err
	}
	if c.Slices, err = seen[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return c, err
	}
	if c.Beats, err = heartbeats(filepath.Join(dir, "serial-worker-a.log")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return c, err
	}
	if c.Connects, err = connects(filepath.Join(dir, "api.txt")); err != nil {
		return c, err
	}
	if c.NodePods, err = seen[corev1.Pod](filepath.Join(dir, "node-pods-watch.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return c, err
	}
	if c.Record, c.Unread, err = nodeRecord(dir); err != nil {
		return c, err
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
	if err != nil {
		return c, err
	}
	c.Torn = !bytes.HasSuffix(log, []byte("\n"))
	if c.Held, err = readHeld(dir); err != nil {
		return c, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	c.Whole = err == nil
	return c, nil
}

// F02 judges the run of test/e2e/g3/f02.sh or f02lab.sh in dir.
func F02(dir string) ([]g1.Observation, error) {
	c, err := readCut(dir)
	if err != nil {
		return nil, err
	}
	obs := []g1.Observation{F02Precondition(c), SchedulerLayer("f02-scheduler-layer", c)}
	if c.Variant == "cut" {
		obs = append(obs, AllocationKept(c))
	}
	return append(obs, DriverLayer("f02-driver-layer", c), WholeRecords("f02-records", c)), nil
}
