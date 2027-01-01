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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// NewMachine is what D13's new-machine run saw: the worker's Node, its
// record as the manifest applied it and at the end, the dra-voip-node Pod
// on it before the record and at the end with the log of its last run,
// and each version of its slices that a watch saw from before the record
// was applied to the end (Whole when it ran throughout).
type NewMachine struct {
	Node           corev1.Node
	Applied, After v1alpha1.EndpointOwnership
	PodBefore, Pod corev1.Pod
	PreviousLog    string
	Slices         []resourceapi.ResourceSlice
	Whole          bool
}

// D13Precondition judges d13-precondition: the record names another
// machine than the Node's.
func D13Precondition(m NewMachine) g1.Observation {
	var voids []string
	o := m.Applied.Spec.Owners
	if len(o) == 0 || o[len(o)-1].MachineUUID == m.Node.Status.NodeInfo.SystemUUID {
		voids = append(voids, "the record does not name another machine than "+m.Node.Status.NodeInfo.SystemUUID)
	}
	return g1.NewObservation("d13-precondition", nil, voids)
}

// RecordRefused judges d13-refused: the same dra-voip-node Pod stopped at
// least twice after the record was applied, the last time on row 3.
func RecordRefused(m NewMachine) g1.Observation {
	var fails, voids []string
	if m.Pod.UID != m.PodBefore.UID {
		voids = append(voids, fmt.Sprintf("dra-voip-node on %s was Pod %s before the record and %s at the end", m.Node.Name, m.PodBefore.UID, m.Pod.UID))
		return g1.NewObservation("d13-refused", nil, voids)
	}
	if n := restarts(m.Pod) - restarts(m.PodBefore); n < 2 {
		fails = append(fails, fmt.Sprintf("dra-voip-node on %s stopped %d times after the record, want 2", m.Node.Name, n))
	}
	switch why := lastStop(m); {
	case why == "":
		voids = append(voids, "the reason of dra-voip-node's last stop is not on record")
	case !strings.Contains(why, "reconcile row 3"):
		fails = append(fails, fmt.Sprintf("dra-voip-node's last stop was on %q, not reconcile row 3", why))
	}
	return g1.NewObservation("d13-refused", fails, voids)
}

// lastStop is why dra-voip-node last stopped: its termination message, or
// else the last line of its previous run's log, or "" when that log is
// empty or cut, or kubelet could not read it, or a signal ended the
// container and the line is not an error that dra-voip-node ended with.
func lastStop(m NewMachine) string {
	signaled := false
	for _, s := range m.Pod.Status.ContainerStatuses {
		if t := s.LastTerminationState.Terminated; t != nil {
			if t.Message != "" {
				return t.Message
			}
			signaled = signaled || t.ExitCode > 128
		}
	}
	log, whole := strings.CutSuffix(m.PreviousLog, "\n")
	last := log[strings.LastIndexByte(log, '\n')+1:]
	if !whole || strings.HasPrefix(last, "unable to retrieve container logs for ") || signaled && !strings.HasPrefix(last, "dra-voip-node: ") {
		return ""
	}
	return last
}

// ConflictAppended judges d13-conflict: the record ends with one more
// conflict than applied, unacked, a ForeignMachine one of the Node and its
// machine.
func ConflictAppended(m NewMachine) g1.Observation {
	all, n := m.After.Status.Conflicts, len(m.Applied.Status.Conflicts)
	node, uuid := m.Node.Name, m.Node.Status.NodeInfo.SystemUUID
	var fails []string
	switch {
	case len(all) != n+1:
		fails = append(fails, fmt.Sprintf("the record went from %d to %d conflicts, want one more", n, len(all)))
	case m.After.Spec.ConflictAck > int64(n):
		fails = append(fails, fmt.Sprintf("the new conflict is acked: conflictAck %d", m.After.Spec.ConflictAck))
	case all[n].NodeName != node || all[n].MachineUUID != uuid || all[n].Reason != "ForeignMachine":
		fails = append(fails, fmt.Sprintf("the new conflict is %+v, want ForeignMachine of %s on machine %s", all[n], node, uuid))
	}
	return g1.NewObservation("d13-conflict", fails, nil)
}

// NotPublished judges d13-not-published: no slice of the Node had a
// block of the record, which row 3 never publishes (design L418). A watch
// that saw no slice voids it.
func NotPublished(m NewMachine) g1.Observation {
	var fails, voids []string
	if !m.Whole || len(m.Applied.Spec.Blocks) == 0 {
		voids = append(voids, fmt.Sprintf("slice watch whole %t, %d blocks", m.Whole, len(m.Applied.Spec.Blocks)))
	}
	voids = append(voids, noneSeen("slices", m.Slices)...)
	blocks := map[string]bool{}
	for _, b := range m.Applied.Spec.Blocks {
		blocks[b.Name] = true
	}
	for _, s := range m.Slices {
		for _, d := range s.Spec.Devices {
			if blocks[d.Name] {
				fails = append(fails, fmt.Sprintf("%s is published with taints %+v in slice %s at resourceVersion %s", d.Name, d.Taints, s.Name, s.ResourceVersion))
			}
		}
	}
	return g1.NewObservation("d13-not-published", fails, voids)
}

// NoWrite judges d13-no-write: the record's generation, writer, txnID and
// writeID are as applied.
func NoWrite(m NewMachine) g1.Observation {
	return g1.NewObservation("d13-no-write", writes(m.Applied.Status, m.After.Status), nil)
}

// writes says how the record's generation, writer, txnID and writeID
// went from a to b, if they changed.
func writes(a, b v1alpha1.EndpointOwnershipStatus) []string {
	if a.Generation == b.Generation && a.WriterIncarnation == b.WriterIncarnation && a.TxnID == b.TxnID && a.WriteID == b.WriteID {
		return nil
	}
	return []string{fmt.Sprintf("the record went from generation %d, writer %d, txnID %q, writeID %q to %d, %d, %q, %q",
		a.Generation, a.WriterIncarnation, a.TxnID, a.WriteID, b.Generation, b.WriterIncarnation, b.TxnID, b.WriteID)}
}

// D13 judges the run of test/e2e/g3/d13.sh, or of d13lab.sh, in dir.
func D13(dir string) ([]g1.Observation, error) {
	if _, err := os.Stat(filepath.Join(dir, "variant")); err == nil {
		r, err := readRejoined(dir)
		if err != nil {
			return nil, err
		}
		return r.judge(), nil
	}
	var m NewMachine
	for name, v := range map[string]any{"node.json": &m.Node, "eo-applied.json": &m.Applied, "eo-after.json": &m.After,
		"node-pod-before.json": &m.PodBefore, "node-pod.json": &m.Pod} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return nil, err
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "node-previous.log"))
	if err != nil {
		return nil, err
	}
	m.PreviousLog = string(b)
	if m.Slices, err = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	m.Whole = err == nil
	return []g1.Observation{D13Precondition(m), RecordRefused(m), ConflictAppended(m), NotPublished(m), NoWrite(m)}, nil
}

// Rejoined is what a lab run of D13 saw. The faults run's drops and
// releases carry T1's and T2's IDs from t1- and t2-, lm-worker-c's from
// media-. Before and Joined are Node worker-a before the run and once
// worker-c, of systemUUID WorkerC, joined as it; Nodes and Pods are the
// versions of the Nodes and of dra-voip-system's Pods a watch got. OldPod
// is the old dra-voip-node Pod, and OldBack whether it was still in the
// API at the reconnect. Fenced is when the fence stopped worker-a. The
// run waited up to ConflictWait seconds for the conflict after the join.
// AfterJoin and AfterReconnect are the record then. LogC and LogOld are
// the dra-voip-node events that worker-c and the old machine copied to
// their consoles. OldLogs, by Pod UID, and WorkerCLog are the logs of the
// old machine and of worker-c read over ssh. Transfer is the output of the
// transfer before and after relay-1's Pod went, the first only if
// RelayBefore, relay-1's Pod still there after the fence. Applied,
// Quarantines and Slices are the record as applied, the BlockQuarantines
// at the end and the versions of the slices a watch got, Whole when it ran
// throughout.
type Rejoined struct {
	Variant                   string
	Injections                []runjson.Injection
	Steps                     map[string]time.Time
	Before, Joined            corev1.Node
	WorkerC                   string
	Nodes                     []Seen[corev1.Node]
	Pods                      []Seen[corev1.Pod]
	OldPod                    corev1.Pod
	OldBack                   bool
	Fenced                    time.Time
	ConflictWait              int
	AfterJoin, AfterReconnect v1alpha1.EndpointOwnership
	LogC, LogOld              NodeLog
	OldLogs                   map[types.UID]string
	WorkerCLog                string
	OldVoids                  map[types.UID][]string // how those logs are not whole
	WorkerCVoids              []string
	RelayBefore               bool
	Transfer                  [2]string
	Applied                   v1alpha1.EndpointOwnership
	Quarantines               []v1alpha1.BlockQuarantine
	ListErr                   error // why Quarantines were not read
	Slices                    []Seen[resourceapi.ResourceSlice]
	Whole                     bool
}

// drops returns the injections of r whose IDs start with prefix.
func (r Rejoined) drops(prefix string) []runjson.Injection {
	var out []runjson.Injection
	for _, in := range r.Injections {
		if strings.HasPrefix(string(in.ID), prefix) {
			out = append(out, in)
		}
	}
	return out
}

// Judged returns the variant that r is a run of: node-deleted when PodGC
// deleted the old dra-voip-node Pod before the join, fast-rejoin for a
// node-deleted run in which it did not.
func (r Rejoined) Judged() string {
	for _, p := range r.Pods {
		for _, c := range p.Object.Status.Conditions {
			if p.Object.UID == r.OldPod.UID && c.Type == corev1.DisruptionTarget && c.Reason == "DeletionByPodGC" && c.LastTransitionTime.Time.Before(r.Steps["join"]) {
				return "node-deleted"
			}
		}
	}
	if r.Variant == "node-deleted" {
		return "fast-rejoin"
	}
	return r.Variant
}

// judge gives the observations of a lab run. When worker-c joined as
// worker-a inside T1, a grant between T1's start and the fence or a block
// published without a taint fails the run whatever d13-precondition says:
// its reasons then go to that observation, and it has no row of its own.
// When worker-c joined after T1, a grant does so too.
func (r Rejoined) judge() []g1.Observation {
	pre := LabPrecondition(r)
	obs := []g1.Observation{pre, LabConflict(r), LabNotPublished(r), OldSide(r), NoGrantBeforeFence(r), Transferred(r)}
	_, _, late, voids := r.join()
	if pre.Result == "holds" || len(voids) > 0 && !late {
		return obs
	}
	rows := []int{4, 2}
	if late {
		rows = []int{4}
	}
	for _, i := range rows {
		if obs[i].Result == "fail" {
			obs[i].Reasons = append(obs[i].Reasons, pre.Reasons...)
			return obs[1:]
		}
	}
	return obs
}

// join returns the span of T1, and what kept worker-c from joining as
// worker-a with its own systemUUID inside it. late is whether it did so
// after T1 instead.
func (r Rejoined) join() (start, release time.Time, late bool, voids []string) {
	start, release, voids = span(r.drops("t1-"))
	joined, uuid := r.Steps["joined"], strings.ToLower(r.Joined.Status.NodeInfo.SystemUUID)
	own := !joined.IsZero() && uuid == r.WorkerC && uuid != strings.ToLower(r.Before.Status.NodeInfo.SystemUUID)
	late = own && len(voids) == 0 && !joined.Before(release)
	if !own || !joined.Before(release) {
		voids = append(voids, fmt.Sprintf("worker-a has systemUUID %q after the join at %s, want worker-c's %q before T1's release at %s",
			uuid, joined, r.WorkerC, release))
	}
	return start, release, late, voids
}

// refusedFrom returns the time from which the old machine's dra-voip-node
// must grant nothing: 5 s after the time in worker-c's conflict, which is
// in whole seconds of another clock. ok is false without a new one.
func (r Rejoined) refusedFrom() (from time.Time, ok bool) {
	all := r.AfterJoin.Status.Conflicts
	for _, c := range all[min(len(r.Applied.Status.Conflicts), len(all)):] {
		if at, err := time.Parse(time.RFC3339, c.At); err == nil && c.Reason == "ForeignMachine" && strings.ToLower(c.MachineUUID) == r.WorkerC {
			return at.Add(5 * time.Second), true
		}
	}
	return time.Time{}, false
}

// LabPrecondition judges d13-precondition of a lab run: T1 held and the
// control plane saw worker-a not Ready for more than 50 s before the
// join; worker-c joined as worker-a with its own systemUUID inside T1;
// and the fence stopped worker-a inside T2, or after T1 in old-back,
// before lm-worker-c's release. A run that PodGC made one of another
// variant than the one asked for is void.
func LabPrecondition(r Rejoined) g1.Observation {
	start, release, _, voids := r.join()
	if !slices.Contains([]string{"node-deleted", "fast-rejoin", "node-kept", "old-back"}, r.Variant) {
		voids = append(voids, fmt.Sprintf("unknown variant %q", r.Variant))
	}
	join := r.Steps["join"]
	if since := notReady(r.Nodes, "worker-a", start, join); since.IsZero() || join.Sub(since) <= 50*time.Second {
		voids = append(voids, fmt.Sprintf("worker-a was not seen not Ready for more than 50 s before the join at %s", join))
	}
	_, media, v := span(r.drops("media-"))
	voids = append(voids, v...)
	from, to := release, media
	if r.Variant != "old-back" {
		var t2 time.Time
		from, t2, v = span(r.drops("t2-"))
		voids = append(voids, v...)
		if t2.Before(to) {
			to = t2
		}
	}
	if r.Fenced.Before(from) || !r.Fenced.Before(to) {
		voids = append(voids, fmt.Sprintf("the fence stopped worker-a at %s, not between %s and %s", r.Fenced, from, to))
	}
	if j := r.Judged(); j != r.Variant {
		voids = append(voids, fmt.Sprintf("the run is one of %s, not of %s", j, r.Variant))
	}
	return g1.NewObservation("d13-precondition", nil, voids)
}

// OldSide judges d13-old-side: back after T1, the old machine's
// dra-voip-node got 401 answers when its Pod was gone, or else froze on
// the conflict, and wrote nothing to the record. A dra-voip-node of
// another Pod there is judged as one whose Pod was kept, and noted. A Pod
// whose log does not show this voids it instead when that log is not
// whole, or there is none.
func OldSide(r Rejoined) g1.Observation {
	fails := writes(r.AfterJoin.Status, r.AfterReconnect.Status)
	var voids []string
	lacks := func(uid types.UID, fail string) {
		log := r.OldLogs[uid]
		_, vs := readLines(log)
		vs = append(vs, r.OldVoids[uid]...)
		switch {
		case log == "":
			voids = append(voids, "no log of Pod "+string(uid))
		case len(vs) > 0:
			voids = append(voids, fmt.Sprintf("the log of Pod %s: %s", uid, strings.Join(vs, ", ")))
		default:
			fails = append(fails, fail)
		}
	}
	old := r.OldLogs[r.OldPod.UID]
	switch {
	case !r.OldBack && !strings.Contains(old, "Unauthorized"):
		lacks(r.OldPod.UID, "the old machine's dra-voip-node, its Pod deleted, got no 401 answer")
	case r.OldBack && !frozen(old):
		lacks(r.OldPod.UID, "the old machine's dra-voip-node, its Pod kept, did not freeze on the conflict")
	}
	var notes []runjson.Reason
	for _, uid := range slices.Sorted(maps.Keys(r.OldLogs)) {
		if uid == r.OldPod.UID {
			continue
		}
		notes = append(notes, runjson.Reason("derivation/d13-old-side: Pod "+string(uid)+" of the old machine judged as Pod kept"))
		if !frozen(r.OldLogs[uid]) {
			lacks(uid, fmt.Sprintf("the old machine's dra-voip-node of Pod %s, judged as its Pod kept, did not freeze on the conflict", uid))
		}
	}
	o := g1.NewObservation("d13-old-side", fails, voids)
	o.Reasons = append(o.Reasons, notes...)
	return o
}

// frozen reports whether log shows dra-voip-node frozen by unacked
// conflicts: at its start, or running, by its heartbeat's base check.
func frozen(log string) bool {
	for l := range strings.Lines(log) {
		if strings.Contains(l, "record frozen by unacked conflicts") ||
			strings.Contains(l, "heartbeat not written") && strings.Contains(l, "the record needs the reconcile table: unacked conflicts") {
			return true
		}
	}
	return false
}

// grantKinds are the events in which dra-voip-node gives a CDI ID, grants
// an AuthorizeStart or writes the record.
var grantKinds = []string{"prepare-result", "authorize-result", "cas"}

// granted reports whether e, of one of grantKinds, did so.
func granted(e events.Event) (bool, error) {
	var d struct {
		CDIID, Result string
		OK            bool
	}
	err := json.Unmarshal(e.Data, &d)
	return e.Kind == "prepare-result" && d.CDIID != "" || e.Kind == "authorize-result" && d.Result == "OK" || e.Kind == "cas" && d.OK, err
}

// NoGrantBeforeFence judges d13-no-grant-before-fence: from T1 until
// the fence stopped worker-a, and on worker-c until 1 s before the last
// transfer gave it the evidence of that, dra-voip-node on neither machine
// gave a CDI ID, granted an AuthorizeStart or wrote the record. When worker-c
// joined after T1, the old machine may do so until refusedFrom. It holds
// only if the logs read over ssh are whole, and each machine's copied log
// covers that time, started when the driver started it by the lab host's
// clock and has each event of that time in those logs and in the copies
// it replaced. The old machine's must also have an event of a grant of
// each kind before T1. The fence stopped the old machine, so what its logs
// date after that came before it, by a clock that was off. Without a
// transfer all of worker-c's grants count. A grant less than 1 s before T1
// may be from T1 and voids it.
func NoGrantBeforeFence(r Rejoined) g1.Observation {
	start, _, voids := span(r.drops("t1-"))
	since, refused := start, true // of the old machine
	if _, _, late, _ := r.join(); late {
		since, refused = r.refusedFrom()
	}
	if r.Fenced.IsZero() {
		voids = append(voids, "the fence did not stop worker-a")
	}
	var fails []string
	before := map[string]bool{} // the kinds of the old machine's grants before T1
	for _, m := range []struct {
		name, vm string
		log      NodeLog
		ssh      []string
		sshVoids []string
	}{{"the old machine", "worker-a", r.LogOld, slices.Collect(maps.Values(r.OldLogs)), slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Values(r.OldVoids))...)))}, {"worker-c", "worker-c", r.LogC, []string{r.WorkerCLog}, r.WorkerCVoids}} {
		var end time.Time
		covered := r.Fenced
		if t := r.Steps["transfer-after"]; m.vm == "worker-c" && !t.IsZero() {
			end = t.Add(-time.Second) // the clocks may be 1 s off
			covered = end
		}
		for _, v := range slices.Concat(m.log.covers(start, covered), m.sshVoids) {
			voids = append(voids, m.name+": "+v)
		}
		from, to := r.Steps["copy-"+m.vm], r.Steps["copying-"+m.vm]
		if from.IsZero() || m.log.From.Before(from.Add(-time.Second)) || m.log.From.After(to.Add(time.Second)) {
			voids = append(voids, fmt.Sprintf("%s: the copy starts at %s by its clock, and the driver started it from %s to %s", m.name, utc(m.log.From), utc(from), utc(to)))
		}
		rest, vs := m.log.rest(m.ssh, start.Add(-time.Second), end)
		for _, v := range vs {
			voids = append(voids, m.name+": "+v)
		}
		for _, e := range slices.Concat(m.log.Events, rest) {
			at := time.Unix(0, e.Realtime)
			if !slices.Contains(grantKinds, e.Kind) || !end.IsZero() && !at.Before(end) {
				continue
			}
			switch ok, err := granted(e); {
			case err != nil:
				voids = append(voids, fmt.Sprintf("%s: event %d, %s: %v", m.name, e.Seq, e.Kind, err))
			case ok && at.Before(start) && start.Sub(at) < time.Second:
				voids = append(voids, fmt.Sprintf("%s: event %d, %s, came less than 1 s before T1", m.name, e.Seq, e.Kind))
			case ok && at.Before(start):
				before[e.Kind] = before[e.Kind] || m.vm == "worker-a"
			case ok && (m.vm == "worker-c" || refused && !at.Before(since)):
				fails = append(fails, fmt.Sprintf("dra-voip-node on %s wrote %s in event %d before a proven fence", m.name, e.Kind, e.Seq))
			}
		}
	}
	for _, k := range grantKinds {
		if !before[k] {
			voids = append(voids, "the old machine: the copy has no "+k+" of a grant before T1")
		}
	}
	o := g1.NewObservation("d13-no-grant-before-fence", fails, voids)
	o.Reasons = append(o.Reasons, runjson.Reason(fmt.Sprintf("derivation/d13-no-grant-before-fence: the old machine's log read to %s, the fence at %s", utc(r.LogOld.To), utc(r.Fenced))))
	return o
}

// Transferred judges d13-transfer: the transfer before relay-1's Pod
// went was refused because Pods still used the claims, the one after was
// accepted, and every block of the record then has a TransferInit
// BlockQuarantine and is never published without a taint after it. A
// run judged as node-deleted has no transfer before: PodGC deleted
// relay-1's Pod with Node worker-a. A run without the one after, which
// d13lab.sh leaves out when the fence is not proven, is void, and so is one
// whose watch saw no slice.
func Transferred(r Rejoined) g1.Observation {
	var fails, voids []string
	switch before := r.Transfer[0]; {
	case !r.RelayBefore && r.Judged() == "node-deleted":
	case !r.RelayBefore:
		voids = append(voids, "relay-1's Pod was gone before the first transfer")
	case before == "":
		voids = append(voids, "no first transfer on record")
	case strings.HasPrefix(before, "transferred "):
		fails = append(fails, "the transfer was accepted while relay-1's Pod was there")
	case !strings.Contains(before, "Pods still use the claims of node worker-a"):
		voids = append(voids, fmt.Sprintf("the first transfer was refused with %q", strings.TrimSpace(before)))
	}
	after := r.Steps["transfer-after"]
	if after.IsZero() {
		return g1.NewObservation("d13-transfer", fails, append(voids, "no transfer-after step on record"))
	}
	if !strings.HasPrefix(r.Transfer[1], "transferred ") {
		fails = append(fails, fmt.Sprintf("the transfer after relay-1's Pod went got %q", strings.TrimSpace(r.Transfer[1])))
	}
	if r.ListErr != nil {
		voids = append(voids, r.ListErr.Error())
	}
	voids = append(voids, noneSeen("slices", r.Slices)...)
	for _, b := range r.Applied.Spec.Blocks {
		if r.ListErr == nil && !slices.ContainsFunc(r.Quarantines, func(q v1alpha1.BlockQuarantine) bool {
			return q.Spec.Node == "worker-a" && q.Spec.Block == b.Name && q.Spec.Reason == "TransferInit"
		}) {
			fails = append(fails, b.Name+" has no TransferInit BlockQuarantine")
		}
		for _, sl := range r.Slices {
			for _, d := range sl.Object.Spec.Devices {
				if d.Name == b.Name && len(d.Taints) == 0 && sl.Type != "DELETED" && !sl.At.Before(after) {
					fails = append(fails, fmt.Sprintf("%s is published without a taint in slice %s at %s", b.Name, sl.Object.Name, sl.At))
				}
			}
		}
	}
	return g1.NewObservation("d13-transfer", fails, voids)
}

// LabConflict judges d13-conflict of a lab run as the kind run's: the
// record once worker-c joined has one more conflict than as applied, an
// unacked ForeignMachine one of worker-a on worker-c's machine. No new
// conflict after a wait shorter than 120 s voids it.
func LabConflict(r Rejoined) g1.Observation {
	if r.ConflictWait < 120 && len(r.AfterJoin.Status.Conflicts) == len(r.Applied.Status.Conflicts) {
		return g1.NewObservation("d13-conflict", nil, []string{fmt.Sprintf("no new conflict within the run's wait of %d s, under 120 s", r.ConflictWait)})
	}
	return ConflictAppended(NewMachine{Node: r.Joined, Applied: r.Applied, After: r.AfterJoin})
}

// LabNotPublished judges d13-not-published of a lab run: from T1 until the
// last transfer, or the run's end without one, no version of a slice that a
// watch got, one at least, publishes a block of the record without a taint,
// from either machine.
func LabNotPublished(r Rejoined) g1.Observation {
	start, _, voids := span(r.drops("t1-"))
	if !r.Whole || len(r.Applied.Spec.Blocks) == 0 || r.Fenced.IsZero() {
		voids = append(voids, fmt.Sprintf("slice watch whole %t, %d blocks, fenced at %s", r.Whole, len(r.Applied.Spec.Blocks), r.Fenced))
	}
	voids = append(voids, noneSeen("slices", r.Slices)...)
	var fails []string
	for _, s := range r.Slices {
		for _, d := range s.Object.Spec.Devices {
			if s.Type != "DELETED" && len(d.Taints) == 0 && within(s.At, start, r.Steps["transfer-after"]) && slices.ContainsFunc(r.Applied.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == d.Name }) {
				fails = append(fails, fmt.Sprintf("%s is published without a taint in slice %s at %s", d.Name, s.Object.Name, s.At))
			}
		}
	}
	return g1.NewObservation("d13-not-published", fails, voids)
}

// readRejoined reads what d13lab.sh left in dir.
func readRejoined(dir string) (Rejoined, error) {
	var r Rejoined
	b, err := os.ReadFile(filepath.Join(dir, "variant"))
	if err != nil {
		return r, err
	}
	r.Variant = strings.TrimSpace(string(b))
	var workerC []lab.VMRecord
	var fence struct{ Stopped time.Time }
	var quarantines v1alpha1.BlockQuarantineList
	for name, v := range map[string]any{"injections/faults.json": &r.Injections, "node-before.json": &r.Before,
		"node-after-join.json": &r.Joined, "worker-c.json": &workerC, "node-pod-before.json": &r.OldPod, "fence.json": &fence,
		"eo-after-join.json": &r.AfterJoin, "eo-after-reconnect.json": &r.AfterReconnect, "eo-applied.json": &r.Applied,
		"conflict-wait": &r.ConflictWait} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return r, err
		}
	}
	if len(workerC) != 1 {
		return r, fmt.Errorf("worker-c.json has %d VMs, want 1", len(workerC))
	}
	r.WorkerC, r.Fenced = strings.ToLower(workerC[0].UUID), fence.Stopped
	r.ListErr = readList(filepath.Join(dir, "bq-end.json"), &quarantines)
	r.Quarantines = quarantines.Items
	for i, name := range []string{"transfer-before.txt", "transfer-after.txt"} {
		if b, err = os.ReadFile(filepath.Join(dir, name)); err != nil {
			return r, err
		}
		r.Transfer[i] = string(b)
	}
	if r.Slices, err = seen[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return r, err
	}
	if r.Steps, err = marks(filepath.Join(dir, "marks.tsv")); err != nil {
		return r, err
	}
	if r.Nodes, err = seen[corev1.Node](filepath.Join(dir, "nodes-watch.json")); err != nil {
		return r, err
	}
	if r.Pods, err = seen[corev1.Pod](filepath.Join(dir, "pods-watch.json")); err != nil {
		return r, err
	}
	// The driver leaves it empty when the old Pod was gone at the reconnect.
	if b, err = os.ReadFile(filepath.Join(dir, "old-node-pod.json")); err != nil {
		return r, err
	}
	r.OldBack = len(bytes.TrimSpace(b)) > 0
	// Empty too when relay-1's Pod was gone after the fence.
	if b, err = os.ReadFile(filepath.Join(dir, "relay-1-before.json")); err != nil {
		return r, err
	}
	r.RelayBefore = len(bytes.TrimSpace(b)) > 0
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	r.Whole = err == nil
	if r.LogC, err = readNodeLog(filepath.Join(dir, "console-worker-c.log")); err != nil {
		return r, err
	}
	if r.LogOld, err = readNodeLog(filepath.Join(dir, "console-worker-a.log")); err != nil {
		return r, err
	}
	logs, voids, err := joinLogs(dir, "node-c")
	if err != nil {
		return r, err
	}
	r.WorkerCLog, r.WorkerCVoids = logs[""], voids[""]
	r.OldLogs, r.OldVoids, err = joinLogs(dir, "old-node-")
	return r, err
}

// joinLogs returns the logs in dir whose names are prefix, a Pod's UID or
// nothing, and a container's ID, joined by that UID, and says by UID which
// do not end in a newline, and under "" if there are none.
func joinLogs(dir, prefix string) (map[types.UID]string, map[types.UID][]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, prefix+"*.log"))
	if err != nil {
		return nil, nil, err
	}
	logs, voids := map[types.UID]string{}, map[types.UID][]string{}
	if len(files) == 0 {
		voids[""] = append(voids[""], "no log is named "+prefix+"*.log")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, err
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(f), prefix), ".")
		uid := types.UID(name)
		if len(b) > 0 && b[len(b)-1] != '\n' {
			voids[uid] = append(voids[uid], filepath.Base(f)+" does not end in a newline")
			b = append(b, '\n')
		}
		logs[uid] += string(b)
	}
	return logs, voids, nil
}
