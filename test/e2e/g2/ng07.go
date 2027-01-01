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
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
// Terms[0] to Terms[1]. Added are the Pods that a watch of voip-ns1 saw
// added after the crash, PodsWhole says whether it ran to the end and
// showed relay-1 deleted, and Ledger is the relay ledger of voip-ns1 at
// the end. Claim is relay-1's claim, Samples its container's processes
// until SampledUntil, by the node's clock, while the run watched until
// WindowEnd, NoSamples why they are not whole, Record dra-voip-node's
// record from Mark, Cut why that is not whole, Quarantines the
// BlockQuarantines at the end, NoList why they were not read, and Slices the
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
	NoSamples               string
	SampledUntil, WindowEnd time.Time
	Record                  []events.Event
	Cut                     string
	Mark                    events.Event
	Quarantines             []v1alpha1.BlockQuarantine
	NoList                  string
	Slices                  []resourceapi.ResourceSlice
	SlicesWhole             bool
}

// CrashSetup judges ng07-steps: relay-1 was Ready, the kill hit its live
// voip-relay, relay-1 was Failed after it, kubelet came back as a new
// invocation, crictl's answer was kept, and a new voip-controller Pod ran.
// It only voids, and not for a relay container that restarted or a new
// relay-1 instead, which NotRecreated fails. It is no precondition: what
// the other two judges see wrong also fails without one of these steps.
func CrashSetup(c Crash) g1.Observation {
	var voids []string
	if !podReady(c.Before) {
		voids = append(voids, "relay-1 was not Ready before the crash")
	}
	if !c.Alive || c.Killed.Comm != "voip-relay" {
		voids = append(voids, fmt.Sprintf("the kill did not hit a live voip-relay: alive %v, %q", c.Alive, c.Killed.Comm))
	}
	if c.Failed.UID == c.Before.UID && c.Failed.Status.Phase != corev1.PodFailed && relayStatus(c.Failed).RestartCount == 0 {
		voids = append(voids, fmt.Sprintf("relay-1 was %s after the crash, not Failed", c.Failed.Status.Phase))
	}
	if slices.Contains(c.Kubelet[:], "") || c.Kubelet[0] == c.Kubelet[1] {
		voids = append(voids, fmt.Sprintf("kubelet's invocation went from %q to %q", c.Kubelet[0], c.Kubelet[1]))
	}
	if c.CrictlStart == "" {
		voids = append(voids, "no answer of crictl start was kept")
	}
	if slices.ContainsFunc(c.Controllers[:], func(p corev1.Pod) bool { return p.UID == "" }) || slices.Contains(c.Terms[:], 0) {
		voids = append(voids, fmt.Sprintf("voip-controller's Pod or term was not read before and after the crash: Pods %q and %q, terms %d and %d",
			c.Controllers[0].UID, c.Controllers[1].UID, c.Terms[0], c.Terms[1]))
	} else if c.Controllers[0].UID == c.Controllers[1].UID || c.Terms[1] <= c.Terms[0] && !c.controllerRan() {
		voids = append(voids, fmt.Sprintf("voip-controller went from Pod %s to %s and the term from %d to %d",
			c.Controllers[0].UID, c.Controllers[1].UID, c.Terms[0], c.Terms[1]))
	}
	return g1.NewObservation("ng07-steps", nil, voids)
}

// controllerRan reports whether voip-controller's last Pod is a new one whose
// container restarted, or had run for a minute when the driver read it, 120 s
// before the window's end.
func (c Crash) controllerRan() bool {
	return c.Controllers[0].UID != c.Controllers[1].UID && slices.ContainsFunc(c.Controllers[1].Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
		return s.RestartCount > 0 || s.State.Running != nil && c.WindowEnd.Sub(s.State.Running.StartedAt.Time) >= 3*time.Minute
	})
}

// StaysQuarantined judges ng07-stays-quarantined: from Mark on, the block
// went to Quarantined, with a BlockQuarantine, and no later event moved
// it; dra-voip-node neither prepared the claim again nor AuthorizeStart
// answered OK for it; no RTPengine started after the crash; and the
// slices kept the block tainted. A record with a gap or a cut end, or
// samples or BlockQuarantines that are not whole, void it, and so do samples
// that end before the window, or a record that ends more than 10 s before
// it. Without the window's end it is void too. Another claim cannot get the
// block without it leaving Quarantined, which fails. A block that did not go
// to Quarantined voids it when relay-1 did not end before its deletion, or
// when the kill found voip-relay gone and plannedEnd voids that.
func StaysQuarantined(c Crash) g1.Observation {
	var fails, voids []string
	pool, block := claimDevice(c.Claim)
	after, ok := g1.Since(c.Record, c.Mark)
	if !ok {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", c.Mark.Seq))
	}
	quarantined, moved := stayedQuarantined(after, block)
	fails = append(fails, moved...)
	whole := false
	switch end := lastEvent(c.Record); {
	case c.Cut != "":
		voids = append(voids, c.Cut)
	case c.WindowEnd.IsZero():
		voids = append(voids, "window.json has no end of the window")
	// dra-voip-node records an event each round of 5 s; two may be missing.
	case end.Before(c.WindowEnd.Add(-10 * time.Second)):
		voids = append(voids, fmt.Sprintf("dra-voip-node's record ends at %s, before the window ends at %s", end, c.WindowEnd))
	default:
		whole = ok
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
	if c.NoSamples != "" {
		voids = append(voids, c.NoSamples)
	} else if c.SampledUntil.Before(c.WindowEnd) {
		voids = append(voids, fmt.Sprintf("the samples end at %s, before the window ends at %s", c.SampledUntil, c.WindowEnd))
	}
	fails = append(fails, startedAfter(c.Samples, c.KillTicks, "crash")...)
	named := slices.ContainsFunc(c.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block })
	tainted := slices.ContainsFunc(c.Slices, func(sl resourceapi.ResourceSlice) bool {
		return sl.Spec.Pool.Name == pool && slices.ContainsFunc(sl.Spec.Devices, func(d resourceapi.Device) bool {
			return d.Name == block && g1.DeviceState(d) == "Quarantined"
		})
	})
	switch {
	case quarantined || named || tainted:
	// The kill may have hit another process of that name, such as a probe.
	case !relayEnded(c.Before, c.Last):
		return g1.NewObservation("ng07-stays-quarantined", fails, append(voids, "relay-1 was not seen to end before its deletion"))
	case !c.Alive:
		if f, v := plannedEnd(after, block, whole, c.Before, c.Failed); len(v) > 0 {
			return g1.NewObservation("ng07-stays-quarantined", append(fails, f...), append(voids, v...))
		}
	}
	if whole && !quarantined {
		fails = append(fails, fmt.Sprintf("dra-voip-node did not move %s to Quarantined", block))
	}
	if c.NoList != "" {
		voids = append(voids, c.NoList)
	} else if !named {
		fails = append(fails, fmt.Sprintf("no BlockQuarantine names %s", block))
	}
	f, v := keptTaint(c.Slices, pool, block, c.SlicesWhole)
	return g1.NewObservation("ng07-stays-quarantined", append(fails, f...), append(voids, v...))
}

// plannedEnd judges relay-1, whose process a kill found gone and whose block
// was not seen Quarantined. It voids a planned end, which does not
// quarantine, and a record not whole, which may lack one. It fails a planned
// end when pod, relay-1 as read after the kill, was not deleted or evicted.
func plannedEnd(seen []events.Event, block string, whole bool, before, pod corev1.Pod) (fails, voids []string) {
	for _, e := range seen {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block || d.From != "Draining" || d.To != "Cleaning" {
			continue
		}
		if pod.UID == before.UID && pod.DeletionTimestamp == nil && !podDisrupted(pod) {
			fails = append(fails, fmt.Sprintf("dra-voip-node took relay-1's end as planned in event %d, but relay-1 was neither deleted nor evicted", e.Seq))
		}
		return fails, []string{fmt.Sprintf("relay-1 ended by plan before the kill: event %d moved %s from Draining to Cleaning", e.Seq, block)}
	}
	if !whole {
		voids = append(voids, "the kill found relay-1's process gone, and dra-voip-node's record may lack its planned end")
	}
	return nil, voids
}

// relayEnded reports whether pod, a later read of before, is another Pod or its
// relay container ended.
func relayEnded(before, pod corev1.Pod) bool {
	s := relayStatus(pod)
	return pod.UID != before.UID || pod.Status.Phase == corev1.PodFailed || s.RestartCount > 0 || s.State.Terminated != nil
}

// podDisrupted reports whether p was evicted, also by a node's shutdown.
func podDisrupted(p corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue
	})
}

// lastEvent returns the time of record's latest event.
func lastEvent(record []events.Event) time.Time {
	var last int64
	for _, e := range record {
		last = max(last, e.Realtime)
	}
	return time.Unix(0, last)
}

// NotRecreated judges ng07-not-recreated: no Pod was added to voip-ns1
// after the crash, relay-1 was still its old Pod then and at the end,
// whose relay container never restarted, the ledger still holds relay-1
// with its old Pod's UID, and a new voip-controller that ran raised the
// term. A Pod watch that broke or does not show relay-1 deleted voids it.
func NotRecreated(c Crash) g1.Observation {
	var fails, voids []string
	if !c.PodsWhole {
		voids = append(voids, "the watch of voip-ns1's Pods broke before the end or does not show relay-1 deleted")
	}
	if c.Terms[1] <= c.Terms[0] && c.controllerRan() {
		fails = append(fails, fmt.Sprintf("the new voip-controller Pod %s did not raise the term from %d", c.Controllers[1].UID, c.Terms[0]))
	}
	for _, p := range c.Added {
		fails = append(fails, fmt.Sprintf("Pod %s (%s) was added to voip-ns1 after the crash", p.Name, p.UID))
	}
	for _, p := range []corev1.Pod{c.Failed, c.Last} {
		if p.UID != c.Before.UID {
			fails = append(fails, fmt.Sprintf("relay-1 was Pod %s after the crash, not its old Pod %s", p.UID, c.Before.UID))
		}
		if n := relayStatus(p).RestartCount; n != 0 {
			fails = append(fails, fmt.Sprintf("relay-1's relay container restarted %d times", n))
		}
	}
	if got := c.Ledger.Data["relay-1"]; got != string(c.Before.UID) {
		fails = append(fails, fmt.Sprintf("the ledger holds relay-1 as %q, not its old Pod %s", got, c.Before.UID))
	}
	return g1.NewObservation("ng07-not-recreated", fails, voids)
}

// NG07 judges the run of NG07 in dir, which test/e2e/g2/ng07.sh drives.
func NG07(dir string) ([]g1.Observation, error) {
	c, err := readCrash(dir)
	if err != nil {
		return nil, err
	}
	return []g1.Observation{CrashSetup(c), StaysQuarantined(c), NotRecreated(c)}, nil
}

// readCrash reads what test/e2e/g2/ng07.sh left in dir.
func readCrash(dir string) (Crash, error) {
	var c Crash
	var killed struct {
		Process
		Alive   bool   `json:"alive"`
		AtTicks uint64 `json:"atTicks"`
	}
	var controllers [2]corev1.PodList
	var terms [2]v1alpha1.ControlTerm
	var before corev1.PodList
	var window struct{ End int64 }
	for name, v := range map[string]any{"crash.json": &killed, "relay-1-before.json": &c.Before, "relay-1-failed.json": &c.Failed,
		"relay-1-last.json": &c.Last, "window.json": &window,
		"controller-before.json": &controllers[0], "controller-after.json": &controllers[1],
		"controlterm-before.json": &terms[0], "controlterm-after.json": &terms[1], "pods-voip-ns1-before.json": &before,
		"ledger-voip-ns1.json": &c.Ledger, "claim-relay-1.json": &c.Claim, "mark.json": &c.Mark} {
		if err := ReadJSON(dir, name, v); err != nil {
			return c, err
		}
	}
	c.Killed, c.Alive, c.KillTicks = killed.Process, killed.Alive, killed.AtTicks
	if window.End > 0 {
		c.WindowEnd = time.Unix(0, window.End)
	}
	for i := range 2 {
		c.Controllers[i], c.Terms[i] = newest(controllers[i].Items), terms[i].Spec.Term
	}
	// CrashSetup voids what these two do not hold.
	b, _ := os.ReadFile(filepath.Join(dir, "kubelet-invocation.txt"))
	b = b[:bytes.LastIndexByte(b, '\n')+1] // an ID that was cut has no newline
	copy(c.Kubelet[:], strings.Fields(string(b)))
	b, _ = os.ReadFile(filepath.Join(dir, "crictl-start.txt"))
	c.CrictlStart = string(b)
	watched, perr := g1.Watched[corev1.Pod](filepath.Join(dir, "watch-pods-voip-ns1.json"))
	for _, p := range watched {
		known := func(q corev1.Pod) bool { return q.UID == p.UID }
		if !slices.ContainsFunc(before.Items, known) && !slices.ContainsFunc(c.Added, known) {
			c.Added = append(c.Added, p)
		}
	}
	// ng07.sh deletes relay-1 120 s before the window's end.
	deleted := slices.ContainsFunc(watched, func(p corev1.Pod) bool { return p.UID == c.Before.UID && p.DeletionTimestamp != nil })
	var err, serr error
	if c.Quarantines, err = ReadQuarantines(filepath.Join(dir, "objects")); err != nil {
		c.NoList = inRun(dir, err)
	}
	if c.Samples, c.SampledUntil, err = readSamples(filepath.Join(dir, "samples-relay-1.tsv")); err != nil {
		c.NoSamples = strings.ReplaceAll(err.Error(), dir+"/", "")
	}
	if c.Record, err = readRecord(dir, "node-end.log"); err != nil {
		c.Cut = "dra-voip-node's record: " + strings.ReplaceAll(err.Error(), dir+"/", "")
	}
	c.Slices, serr = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "watch-slices.json"))
	c.PodsWhole, c.SlicesWhole = perr == nil && deleted && Whole(dir, "watch-pods-voip-ns1"), serr == nil && Whole(dir, "watch-slices")
	return c, nil
}

// newest returns the Pod created last, or none.
func newest(pods []corev1.Pod) corev1.Pod {
	if len(pods) == 0 {
		return corev1.Pod{}
	}
	return slices.MaxFunc(pods, func(a, b corev1.Pod) int { return a.CreationTimestamp.Compare(b.CreationTimestamp.Time) })
}
