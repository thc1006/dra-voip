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
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// D03Points has the fault points of each variant of D03 that d03.sh or
// d03lab.sh runs, by the variant's name.
var D03Points = map[string][]string{
	"prepare":                      {"prepare/after-intent", "prepare/after-witness", "prepare/after-base-read", "prepare/after-cas"},
	"files":                        {"files/after-tmp-fsync", "files/after-rename", "files/after-dir-fsync", "prepare/before-reply"},
	"authorize":                    {"authorize/after-intent", "authorize/after-cas", "sync/after-cas", "heartbeat/after-cas"},
	"unprepare":                    {"unprepare/after-revoke", "unprepare/after-cdi-delete", "unprepare/after-config-delete"},
	"prepare-config-write":         {"prepare/config-write"},
	"prepare-cdi-write":            {"prepare/cdi-write"},
	"prepare-readback":             {"prepare/readback"},
	"prepare-before-commit":        {"prepare/before-commit"},
	"files-after-claims-dir-fsync": {"files/after-claims-dir-fsync"},
	"unprepare-revoke-write":       {"unprepare/revoke-write"},
	"store-commit-error-before":    {"store/commit-error-before"},
	"store-commit-error-after":     {"store/commit-error-after"},
	"wid-after-chunk-reseal":       {"wid/after-chunk-reseal"},
	"reconcile-row5-files":         {"prepare/after-cas", "reconcile/row5-files"},
	"confirm-before-write":         {"confirm/before-write"},
}

// Crashed is what D03's run of Variant saw on the first worker: the fault
// points of faults.json, the lines of fault-hits.log, the ends of dra-voip-node
// there, and each version of the worker's slices, of the relays' Pods and
// of the worker that a watch saw (Whole when the first two ran throughout
// and could be read). Early is fault-hits.log just before relay-1 was
// deleted, and EarlyErrs and Unread say why Early and Nodes are not wholly
// known. A relay-1 that was never Ready or that died needs both, a relay-2
// that is not Ready at the end needs Nodes. Lost says which other files are
// not whole, Uncounted that one of the kills' is not.
type Crashed struct {
	Variant   string
	Points    []string
	Hits      []string
	Early     []string
	EarlyErrs []string
	Ends
	Slices    []resourceapi.ResourceSlice
	Pods      []corev1.Pod
	Nodes     []corev1.Node
	Whole     bool
	Unread    []string
	Lost      []string
	Uncounted bool
}

// rv is the resourceVersion of an object as a number, which orders the
// versions of all objects of one etcd.
func rv(s string) uint64 {
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

// deleted is the resourceVersion at which relay-1 was first seen deleted,
// or 0.
func (c Crashed) deleted() uint64 {
	for _, p := range c.Pods {
		if p.Name == "relay-1" && p.DeletionTimestamp != nil {
			return rv(p.ResourceVersion)
		}
	}
	return 0
}

// last returns relay-1 as it was first seen deleted, Failed or Succeeded,
// or no Pod. From then on its block may go to relay-2.
func (c Crashed) last() corev1.Pod {
	for _, p := range c.Pods {
		if p.Name == "relay-1" && over(p) {
			return p
		}
	}
	return corev1.Pod{}
}

// over reports whether p was deleted, Failed or Succeeded.
func over(p corev1.Pod) bool {
	return p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded
}

// ended is the resourceVersion of relay-1's end, as last returns it, or 0.
func (c Crashed) ended() uint64 { return rv(c.last().ResourceVersion) }

// died reports whether relay-1 ended before it was deleted.
func (c Crashed) died() bool { return c.ended() != 0 && c.last().DeletionTimestamp == nil }

// placed returns the first watched version of the Pod named name that was
// on a node before the resourceVersion end.
func (c Crashed) placed(name string, end uint64) (corev1.Pod, bool) {
	i := slices.IndexFunc(c.Pods, func(p corev1.Pod) bool {
		return p.Name == name && p.Spec.NodeName != "" && rv(p.ResourceVersion) < end
	})
	if i < 0 {
		return corev1.Pod{}, false
	}
	return c.Pods[i], true
}

// D03Precondition judges d03-precondition: the worker never had more than
// one block.
func D03Precondition(c Crashed) g1.Observation {
	var voids []string
	if slices.ContainsFunc(c.Slices, func(s resourceapi.ResourceSlice) bool { return len(s.Spec.Devices) > 1 }) {
		voids = append(voids, "the worker has more than one block")
	}
	return g1.NewObservation("d03-precondition", nil, voids)
}

// Ends says how often dra-voip-node's container ended and was restarted.
// Other is its last end, unless that was a SIGKILL as at a fault point.
type Ends struct {
	Restarts, Ended int
	Other           string
}

// add counts the container of dra-voip-node's Pod p. One that waits for its
// restart has ended once more than it was restarted.
func (e *Ends) add(p corev1.Pod) {
	for _, s := range p.Status.ContainerStatuses {
		e.Restarts += int(s.RestartCount)
		e.Ended += int(s.RestartCount)
		last := cmp.Or(s.State.Terminated, s.LastTerminationState.Terminated)
		if last == nil {
			continue
		}
		if s.State.Running == nil {
			e.Ended++
		}
		if last.ExitCode != 137 || last.Reason == "OOMKilled" {
			e.Other = fmt.Sprintf("%s, exit code %d", last.Reason, last.ExitCode)
		}
	}
}

// beyond judges the ends of dra-voip-node, n of which the run made, each by
// SIGKILL.
func (e Ends) beyond(n int) (fails, voids []string) {
	switch {
	case e.Other != "":
		return []string{fmt.Sprintf("dra-voip-node ended %d times, the last time with %s", e.Ended, e.Other)}, nil
	case e.Ended > n:
		return nil, []string{fmt.Sprintf("dra-voip-node ended %d times, and the run is known to have ended it %d times", e.Ended, n)}
	}
	return nil, nil
}

// Kills judges d03-kills: the fault points are those of the variant, each
// killed dra-voip-node once, and it restarted as often. One more end fails
// it when the last was no SIGKILL, and voids it otherwise. Such a last end
// also fails it when the kills could not be counted, since only a SIGKILL is
// the run's. A point that was not hit does not count when d03-relay-ready
// fails: a relay-1 that stops may not reach it.
func Kills(c Crashed) g1.Observation {
	if c.Uncounted {
		fails, _ := c.beyond(0)
		return g1.NewObservation("d03-kills", fails, c.killGaps())
	}
	var voids []string
	if want := D03Points[c.Variant]; len(want) == 0 || !slices.Equal(c.Points, want) {
		voids = append(voids, fmt.Sprintf("faults.json names the fault points %q, and variant %q has %q", c.Points, c.Variant, want))
	}
	stuck := RelayReady(c).Result == "fail"
	for _, p := range c.Points {
		if !stuck && !slices.Contains(c.Hits, p+" kill") {
			voids = append(voids, "fault point "+p+" was not hit")
		}
	}
	fails, more := c.beyond(len(c.Hits))
	return g1.NewObservation("d03-kills", fails, slices.Concat(voids, c.killGaps(), more))
}

// killGaps says why not every kill is known to have had its restart.
func (c Crashed) killGaps() []string {
	switch {
	case c.Uncounted:
		return []string{"the kills could not be counted"}
	case c.Restarts < len(c.Hits):
		return []string{fmt.Sprintf("dra-voip-node restarted %d times for %d kills", c.Restarts, len(c.Hits))}
	}
	return nil
}

// unseen says what of relay-1's life the watches did not see.
func (c Crashed) unseen() []string {
	switch {
	case !c.Whole:
		return []string{"a watch did not run throughout, or could not be read"}
	case c.deleted() == 0:
		return []string{"relay-1 was not seen deleted"}
	}
	return nil
}

// before says what came before relay-1's end.
func before(end uint64) string {
	if end == 0 {
		return "with no end of relay-1 seen"
	}
	return fmt.Sprintf("before relay-1's end at %d", end)
}

// RelayReady judges d03-relay-ready: relay-1 was Ready, and did not end
// before it was deleted. Another relay-1 fails it when a kill hit its
// start: it was on the worker, relay-2 was not, and a prepare, files, authorize
// or confirm point was hit, all before relay-1 was deleted; sync and
// heartbeat need no grant. dra-voip-node must have restarted at least as
// often as it was killed, and the watches run throughout, with the worker
// Ready and holding relay-1's images. What is missing voids it, as does a
// reason for which the Pod Failed, such as an eviction, or an image that
// kubelet does not get.
func RelayReady(c Crashed) g1.Observation {
	const kind = "d03-relay-ready"
	state, other := podState(c.last())
	unready := "no watched version of relay-1 was Ready" + state
	switch {
	case c.wasReady() && !c.died() && c.deleted() == 0:
		return g1.NewObservation(kind, nil, []string{"relay-1 was Ready, but not seen deleted"})
	case c.wasReady() && !c.died():
		return g1.NewObservation(kind, nil, nil)
	case c.wasReady():
		unready = "relay-1 was Ready, but ended before it was deleted" + state
	}
	missing := slices.Concat(c.EarlyErrs, c.Unread, other, c.killGaps())
	if !c.Whole {
		missing = append(missing, "a watch did not run throughout")
	}
	p, ok := c.placed("relay-1", c.ended())
	switch {
	case c.deleted() == 0:
		missing = append(missing, "relay-1 was not seen deleted")
	case ok:
		missing = append(missing, c.workerGaps(p, c.ended())...)
	default:
		missing = append(missing, "relay-1 was on no node before its end")
	}
	if _, ok := c.placed("relay-2", c.deleted()); ok {
		missing = append(missing, "relay-2 was on a node before relay-1 was deleted, and the kills may have hit its start")
	}
	if !slices.ContainsFunc(c.Points, func(p string) bool {
		group, _, _ := strings.Cut(p, "/")
		return slices.Contains([]string{"prepare", "files", "authorize", "confirm"}, group) && slices.Contains(c.Early, p+" kill")
	}) {
		missing = append(missing, "no fault point of prepare, files, authorize or confirm was hit before relay-1 was deleted")
	}
	if len(missing) > 0 {
		return g1.NewObservation(kind, nil, append([]string{unready}, missing...))
	}
	return g1.NewObservation(kind, []string{unready + ", and a kill of dra-voip-node hit its start"}, nil)
}

// NextReady judges d03-next-ready: relay-2 is Ready at the end of the run,
// which waits 600 s for it. Another relay-2 fails it when each kill had its
// restart and the watches ran throughout, with the worker Ready and holding
// the relays' images. What is missing voids it, as does a reason that voids
// d03-relay-ready for relay-1, or a block that ended Quarantined or Frozen
// with relay-2 on no node.
func NextReady(c Crashed) g1.Observation {
	const kind = "d03-next-ready"
	var next corev1.Pod
	for _, p := range c.Pods {
		if p.Name == "relay-2" {
			next = p
		}
	}
	if podReady(next) == corev1.ConditionTrue {
		return g1.NewObservation(kind, nil, c.unseen())
	}
	state, other := podState(next)
	missing := slices.Concat(c.unseen(), c.Unread, other, c.killGaps())
	if p, ok := c.placed("relay-1", c.ended()); ok {
		missing = append(missing, c.workerGaps(p, math.MaxUint64)...)
	} else {
		missing = append(missing, "relay-1 was on no node before its end")
	}
	if n := len(c.Slices); n > 0 && next.Spec.NodeName == "" {
		for _, d := range c.Slices[n-1].Spec.Devices {
			for _, t := range d.Taints {
				if t.Key == "dra.voip/state" && (t.Value == "Quarantined" || t.Value == "Frozen") {
					missing = append(missing, fmt.Sprintf("relay-2 was on no node, and %s ended %s", d.Name, t.Value))
				}
			}
		}
	}
	unready := "relay-2 was not Ready at the end of the run" + state
	if len(missing) > 0 {
		return g1.NewObservation(kind, nil, append([]string{unready}, missing...))
	}
	return g1.NewObservation(kind, []string{unready}, nil)
}

// podState describes p, if any, and its containers, and returns what then
// kept it from running that no kill causes: a reason of the whole Pod, such as
// an eviction, or an image that a container waits for.
func podState(p corev1.Pod) (state string, other []string) {
	if p.Name == "" {
		return "", nil
	}
	st, verb := p.Status, "was"
	if over(p) {
		verb = "ended"
	}
	state = strings.TrimRight(fmt.Sprintf("; it %s %s %s %s", verb, st.Phase, st.Reason, st.Message), " ")
	if st.Phase == corev1.PodFailed && st.Reason != "" {
		other = append(other, p.Name+" Failed as a Pod: "+st.Reason)
	}
	for _, cs := range slices.Concat(st.InitContainerStatuses, st.ContainerStatuses) {
		if e := cs.State.Terminated; e != nil {
			state += fmt.Sprintf(", %s ended: %s, exit code %d", cs.Name, e.Reason, e.ExitCode)
		}
		if w := cs.State.Waiting; w != nil {
			state += strings.TrimRight(fmt.Sprintf(", %s waits: %s %s", cs.Name, w.Reason, w.Message), " ")
			if strings.Contains(w.Reason, "Image") {
				other = append(other, "container "+cs.Name+" of "+p.Name+" waits for its image")
			}
		}
	}
	return state, other
}

// workerGaps returns what the watch of relay-1's node does not show: the
// node Ready from before p, relay-1 as first placed, until the
// resourceVersion end, and p's images on it before p, by the names that p
// gives them. A node lists its 50 largest images.
func (c Crashed) workerGaps(p corev1.Pod, end uint64) []string {
	node := p.Spec.NodeName
	var gaps, images []string
	from := false
	for _, n := range c.Nodes {
		if n.Name != node || rv(n.ResourceVersion) > end {
			continue
		}
		if !g1.NodeReady(n) {
			gaps = append(gaps, fmt.Sprintf("node %s was not Ready at resourceVersion %s", node, n.ResourceVersion))
		}
		if rv(n.ResourceVersion) <= rv(p.ResourceVersion) {
			from, images = true, nil
			for _, i := range n.Status.Images {
				images = append(images, i.Names...)
			}
		}
	}
	if !from {
		gaps = append(gaps, "node "+node+" was not watched from before relay-1 was placed")
	}
	for _, ct := range slices.Concat(p.Spec.InitContainers, p.Spec.Containers) {
		if !slices.Contains(images, ct.Image) {
			gaps = append(gaps, "image "+ct.Image+" was not seen on node "+node+" before relay-1 was placed")
		}
	}
	return gaps
}

// given is the resourceVersion at which relay-2 was first seen with its
// claim prepared, or 0. Kubelet starts the sandbox only after Prepare.
func (c Crashed) given() uint64 {
	for _, p := range c.Pods {
		if p.Name == "relay-2" && slices.ContainsFunc(p.Status.Conditions, func(cd corev1.PodCondition) bool {
			return cd.Type == corev1.PodReadyToStartContainers && cd.Status == corev1.ConditionTrue
		}) {
			return rv(p.ResourceVersion)
		}
	}
	return 0
}

// slicesWith returns the slices with a copy of the last one before the
// resourceVersion at added at that version.
func (c Crashed) slicesWith(at uint64) []resourceapi.ResourceSlice {
	i := 0
	for i < len(c.Slices) && rv(c.Slices[i].ResourceVersion) < at {
		i++
	}
	if i == 0 {
		return c.Slices
	}
	s := c.Slices[i-1]
	s.ResourceVersion = strconv.FormatUint(at, 10)
	return slices.Insert(slices.Clone(c.Slices), i, s)
}

// NotFreed judges d03-not-freed: a block has a taint before the end of a
// Ready relay-1, and keeps one until then. After that a block with a taint
// goes free, or to relay-2, only straight from a later Cooling, and a free
// one may go to relay-2 at once. A last Cooling from before relay-1 died
// voids it, as kubelet gives a claim back before it says that the Pod
// Failed or Succeeded. A watch that did not run throughout shows no fail
// that rests on what it did not see.
func NotFreed(c Crashed) g1.Observation {
	type version struct {
		state string // of the taint, "" for none
		at    uint64
	}
	type block struct {
		last     version
		known    version // the last one before a use that may be relay-1's or relay-2's
		released bool    // by relay-1, since its end
		taken    bool    // by relay-2
	}
	end, given := c.ended(), c.given()
	if n := len(c.Slices); !c.Whole && (n == 0 || rv(c.Slices[n-1].ResourceVersion) < given) {
		given = 0
	}
	var fails []string
	voids := c.unseen()
	held := false
	blocks := map[string]*block{}
	for _, s := range c.slicesWith(given) {
		at := rv(s.ResourceVersion)
		after, has := end > 0 && at > end, given > 0 && at >= given
		for _, d := range s.Spec.Devices {
			now, is := version{at: at}, "published without a taint"
			for _, t := range d.Taints {
				if t.Key == "dra.voip/state" {
					now.state = t.Value
				}
			}
			// Only an Available block is published Frozen.
			if now.state == "Frozen" {
				now.state, is = "", "published Frozen"
			}
			b := blocks[d.Name]
			if b == nil {
				b = &block{}
				blocks[d.Name] = b
			}
			idle := slices.Contains([]string{"Cleaning", "Cooling", "Quarantined"}, now.state)
			used := now.state != "" && !idle
			takes, from := after && !b.taken && (has || used && b.released), b.last
			if takes {
				from, is = b.known, "relay-2's"
			}
			b.taken = b.taken || has || takes
			switch {
			case now.state != "" && !takes, from.state == "", after && from.state == "Cooling" && from.at > end:
			case end == 0 && from.state == "Cooling":
				// Right if relay-1 had ended by then, which no watch saw.
			case !after:
				fails = append(fails, fmt.Sprintf("%s is %s at resourceVersion %d, %s", d.Name, is, at, before(end)))
			case from.state == "Cooling" && c.died():
				voids = append(voids, fmt.Sprintf("%s was Cooling before relay-1 was seen to end at %d, not deleted", d.Name, end))
			default:
				fails = append(fails, fmt.Sprintf("%s is %s at resourceVersion %d, straight after %s at %d and not Cooling since relay-1's end at %d", d.Name, is, at, from.state, from.at, end))
			}
			held = held || now.state != "" && !after
			b.released = b.released || after && idle
			b.last = now
			if !used || !after || b.taken {
				b.known = now
			}
		}
	}
	if c.wasReady() && !held && c.Whole {
		fails = append(fails, "relay-1 was Ready, but no block was published with a taint "+before(end))
	}
	return g1.NewObservation("d03-not-freed", fails, voids)
}

// wasReady reports whether a watched version of relay-1 was Ready before
// its end. Later ones are of its shutdown or of another Pod of that name.
func (c Crashed) wasReady() bool {
	end := c.ended()
	for _, p := range c.Pods {
		if end > 0 && rv(p.ResourceVersion) > end {
			break
		}
		for _, cd := range p.Status.Conditions {
			if p.Name == "relay-1" && cd.Type == corev1.PodReady && cd.Status == corev1.ConditionTrue {
				return true
			}
		}
	}
	return false
}

// OneHolder judges d03-one-holder: relay-2, which waits for relay-1's
// block, is not placed on a node before relay-1's end, unless relay-1 was
// on none until then.
func OneHolder(c Crashed) g1.Observation {
	end := c.ended()
	if end == 0 {
		end = math.MaxUint64
	}
	var fails []string
	_, both := c.placed("relay-1", end)
	if p, ok := c.placed("relay-2", end); ok && both {
		fails = append(fails, fmt.Sprintf("relay-2 is on %s at resourceVersion %s, %s", p.Spec.NodeName, p.ResourceVersion, before(c.ended())))
	}
	return g1.NewObservation("d03-one-holder", fails, c.unseen())
}

// readHits returns the lines of file, a copy of fault-hits.log, without a
// last one that is cut, and an error when file is empty or cut.
func readHits(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var hits []string
	for l := range strings.Lines(string(b)) {
		if h, whole := strings.CutSuffix(l, "\n"); whole {
			hits = append(hits, h)
		}
	}
	if !strings.HasSuffix(string(b), "\n") {
		return hits, errors.New(filepath.Base(file) + " is empty or cut")
	}
	return hits, nil
}

// lostFiles says which of the lab driver's files for the record in dir
// are not whole. d03.sh on kind keeps neither, and ends with a snapshot.
func lostFiles(dir string) (lost []string) {
	if _, err := os.Stat(filepath.Join(dir, "summary", "2-end.json")); err == nil {
		return nil
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-killed.log"))
	if err == nil {
		err = g1.LogCut(log)
	}
	if err != nil {
		lost = append(lost, "node-killed.log: "+err.Error())
	}
	if err := recordsIn(dir, "endpointownerships-after.json"); err != nil {
		lost = append(lost, err.Error())
	}
	return lost
}

// recordsIn reads dir's file name, a list of the EndpointOwnerships, which
// is never empty.
func recordsIn(dir, name string) error {
	var records v1alpha1.EndpointOwnershipList
	err := readList(filepath.Join(dir, name), &records)
	if err == nil && len(records.Items) == 0 {
		err = errors.New(name + " has no EndpointOwnership")
	}
	return err
}

// watchedIn reads the watch in dir's file name, which is never empty.
func watchedIn[T any](dir, name string) ([]T, error) {
	out, err := g1.Watched[T](filepath.Join(dir, name))
	if err == nil && len(out) == 0 {
		err = errors.New(name + " is empty")
	}
	return out, err
}

// D03 judges the run of test/e2e/g3/d03.sh, d03lab.sh or, whose runs have a
// file variant, d03keptlab.sh in dir, which is named after the variant.
func D03(dir string) ([]g1.Observation, error) {
	if _, err := os.Stat(filepath.Join(dir, "variant")); err == nil {
		return d03Kept(dir)
	}
	c := Crashed{Variant: filepath.Base(dir), Lost: lostFiles(dir)}
	var faults []struct{ Point string }
	var nodes corev1.PodList
	hits, hitErr := readHits(filepath.Join(dir, "fault-hits.log"))
	faultErr, nodeErr := readJSON(filepath.Join(dir, "faults.json"), &faults), readJSON(filepath.Join(dir, "node-pods.json"), &nodes)
	c.Hits, c.Uncounted = hits, hitErr != nil || faultErr != nil || nodeErr != nil || len(nodes.Items) == 0
	for _, f := range faults {
		c.Points = append(c.Points, f.Point)
	}
	var err error
	if c.Early, err = readHits(filepath.Join(dir, "fault-hits-relay-1.log")); err != nil {
		c.EarlyErrs = append(c.EarlyErrs, err.Error())
	}
	if c.Nodes, err = g1.Watched[corev1.Node](filepath.Join(dir, "node-watch.json")); err != nil {
		c.Unread = append(c.Unread, err.Error())
	}
	if _, err := os.Stat(filepath.Join(dir, "node-watch-whole")); err != nil {
		c.Unread = append(c.Unread, err.Error())
	}
	for _, p := range nodes.Items {
		c.add(p)
	}
	var sliceErr, podErr error
	c.Slices, sliceErr = watchedIn[resourceapi.ResourceSlice](dir, "slices-watch.json")
	c.Pods, podErr = watchedIn[corev1.Pod](dir, "pods-watch.json")
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	c.Whole = err == nil && sliceErr == nil && podErr == nil
	for _, err := range []error{hitErr, faultErr, nodeErr, sliceErr, podErr} {
		if err != nil {
			c.Lost = append(c.Lost, err.Error())
		}
	}
	return []g1.Observation{D03Precondition(c), Kills(c), RelayReady(c), NotFreed(c), OneHolder(c), g1.NewObservation("d03-files", nil, c.Lost), NextReady(c)}, nil
}
