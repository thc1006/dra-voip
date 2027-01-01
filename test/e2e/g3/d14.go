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

// Package g3 judges the G3 checks that run on kind, from the files their
// scripts write.
package g3

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// staleReasons are the reasons of reconcile rows 10 and 13.
var staleReasons = []string{"DuplicateIdentity", "LocalStateStale"}

// QuarantineLists are the BlockQuarantines before the revert and at the
// end of a run of D14, and why either list was not read.
type QuarantineLists struct {
	Before, After     []v1alpha1.BlockQuarantine
	NoBefore, NoAfter error
}

func readQuarantineLists(dir string) QuarantineLists {
	var before, after v1alpha1.BlockQuarantineList
	noBefore := readList(filepath.Join(dir, "blockquarantines-before.json"), &before)
	noAfter := readList(filepath.Join(dir, "blockquarantines-after.json"), &after)
	return QuarantineLists{Before: before.Items, After: after.Items, NoBefore: noBefore, NoAfter: noAfter}
}

// StaleReason judges d14-stale-reason: each block of node's record has a
// BlockQuarantine that l.Before does not list, and each such one is for
// row 10 or 13. wrong lists those that are for another. Without the list
// from before only a block that has none at the end fails.
func StaleReason(node string, blocks []string, l QuarantineLists) (o g1.Observation, wrong []string) {
	const kind = "d14-stale-reason"
	if len(blocks) == 0 {
		return g1.NewObservation(kind, nil, []string{"the record has no blocks"}), nil
	}
	if l.NoAfter != nil {
		return g1.NewObservation(kind, nil, []string{l.NoAfter.Error()}), nil
	}
	old := map[string]bool{}
	for _, q := range l.Before {
		old[q.Name] = true
	}
	var missing []string
	for _, b := range blocks {
		found := false
		for _, q := range l.After {
			if old[q.Name] || q.Spec.Node != node || q.Spec.Block != b {
				continue
			}
			found = true
			if !slices.Contains(staleReasons, q.Spec.Reason) {
				wrong = append(wrong, fmt.Sprintf("BlockQuarantine %s of %s has reason %q", q.Name, b, q.Spec.Reason))
			}
		}
		if !found {
			missing = append(missing, fmt.Sprintf("%s on %s has no new BlockQuarantine", b, node))
		}
	}
	if l.NoBefore != nil {
		return g1.NewObservation(kind, missing, []string{l.NoBefore.Error()}), nil
	}
	return g1.NewObservation(kind, slices.Concat(wrong, missing), nil), wrong
}

// memoryPoints are the fault points D14's memory variants pause at.
var memoryPoints = map[string]string{
	"memory-after-witness":   fault.PrepareAfterWitness,
	"memory-after-base-read": fault.PrepareAfterBaseRead,
	"memory-after-cas":       fault.PrepareAfterCAS,
}

// memoryCall is D14's memory variant that pauses no Prepare: relay-1 runs
// before the snapshot, and only a call follows it.
const memoryCall = "memory-call"

// Reverted is what a memory variant of D14 saw: its variant, the fault
// point the paused Prepare waits at and the lines of fault-hits.log after
// the revert, the snapshot and revert steps, the record's generation at
// the snapshot and before the revert, relay-2's Pod before the revert,
// the UID of relay-1's claim, which is the paused one, the call before the
// revert, and dra-voip-node's event record just before the snapshot and at
// the end.
type Reverted struct {
	Variant, Point   string
	Hits             []string
	Snapshot, Revert labctl.WorkerStep
	Generations      [2]int64
	Relay2           corev1.Pod
	Paused           string
	Call             RelayCall
	Before, Record   []events.Event
	BeforeErr        error // why Before may not be all
	RecordErr        error // why Record may not be all
	// EtcdToo says that etcd was restored with the worker, and Txn is then
	// the txnID of the paused Prepare's CAS from before that.
	EtcdToo bool
	Txn     string
}

// RelayCall is the call of a memory variant: its run and the RelayEpochs
// when it began. Err says why these may not be known.
type RelayCall struct {
	Run    runjson.Run
	Epochs []v1alpha1.RelayEpoch
	Err    error
}

// readRelayCall reads what g2_call left in dir of its call named call.
func readRelayCall(dir string) RelayCall {
	var c RelayCall
	var epochs v1alpha1.RelayEpochList
	c.Err = errors.Join(readJSON(filepath.Join(dir, "call", "run.json"), &c.Run), readJSON(filepath.Join(dir, "call-relayepochs.json"), &epochs))
	c.Epochs = epochs.Items
	return c
}

// notBetween says why c is not shown to have run between the snapshot's end
// and the revert's start, with no RelayEpoch but those that ours reports.
func (m Reverted) notBetween(c RelayCall, ours func(v1alpha1.RelayEpochSpec) bool) []string {
	if c.Err != nil {
		return []string{c.Err.Error()}
	}
	voids := lostEvidence(c.Run)
	answer, bye := callTimes(c.Run)
	// An answer that was not seen is before the snapshot too.
	if bye.IsZero() || answer.Before(m.Snapshot.Ended) || bye.After(m.Revert.Started) {
		voids = append(voids, fmt.Sprintf("the call from %s to %s is not between the snapshot's end at %s and the revert at %s", answer, bye, m.Snapshot.Ended, m.Revert.Started))
	}
	if len(c.Epochs) == 0 {
		voids = append(voids, "no RelayEpoch when the call began")
	}
	for _, e := range c.Epochs {
		if !ours(e.Spec) {
			voids = append(voids, "RelayEpoch "+e.Name+" of another relay when the call began")
		}
	}
	return voids
}

// D14Precondition judges d14-precondition: the paused Prepare hit its
// point before the memory snapshot, the revert went back to that
// snapshot, the record's generation moved on between them, relay-2 was
// Ready before the revert, and a call through relay-1 or relay-2 succeeded
// between the two.
func D14Precondition(m Reverted) g1.Observation {
	var voids []string
	if !m.paused() {
		voids = append(voids, "fault point "+m.Point+" was not hit before the snapshot")
	}
	if !m.toSnapshot() {
		voids = append(voids, m.otherSnapshot())
	}
	if m.Generations[1] <= m.Generations[0] {
		voids = append(voids, fmt.Sprintf("the record's generation went from %d to %d, not on", m.Generations[0], m.Generations[1]))
	}
	if !slices.ContainsFunc(m.Relay2.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	}) {
		voids = append(voids, "relay-2 was not Ready before the revert")
	}
	voids = append(voids, m.notBetween(m.Call, func(e v1alpha1.RelayEpochSpec) bool {
		return e.ClaimUID == m.Paused || e.PodUID == string(m.Relay2.UID)
	})...)
	for _, c := range m.Call.Run.Smoke {
		if !c.OK && !unusable(c) {
			voids = append(voids, smokeFailed(c))
		}
	}
	return g1.NewObservation("d14-precondition", nil, voids)
}

// paused reports whether the Prepare waited at the variant's fault point.
func (m Reverted) paused() bool { return slices.Contains(m.Hits, m.Point+" pause") }

// toSnapshot reports whether the revert went back to the memory snapshot.
func (m Reverted) toSnapshot() bool {
	return m.Snapshot.State == "running" && m.Revert.Op == "revert" && m.Revert.Name == m.Snapshot.Name
}

// CallAfter is what memory-call saw between the snapshot and the revert:
// the record's writeID after the one, before the call and before the other,
// and relay-1's Pod before the revert. Err says why these may not be known.
type CallAfter struct {
	WriteIDs [3]string
	Relay1   corev1.Pod
	Err      error
}

// moved reports whether the record's writeID changed twice.
func (c CallAfter) moved() bool {
	w := c.WriteIDs
	return !slices.Contains(w[:], "") && w[0] != w[1] && w[1] != w[2] && w[0] != w[2]
}

// CallPrecondition judges d14-precondition for memory-call: the revert went
// back to the memory snapshot, and between the two a call went through
// relay-1, which was still Ready before the revert, and the record's
// writeID changed twice.
func CallPrecondition(m Reverted, c CallAfter) g1.Observation {
	var voids []string
	if !m.toSnapshot() {
		voids = append(voids, m.otherSnapshot())
	}
	if !c.moved() {
		voids = append(voids, fmt.Sprintf("the record's writeID was %q after the snapshot, %q before the call and %q before the revert, not another each time", c.WriteIDs[0], c.WriteIDs[1], c.WriteIDs[2]))
	}
	if podReady(c.Relay1) != corev1.ConditionTrue {
		voids = append(voids, "relay-1 was not Ready before the revert")
	}
	if c.Err != nil {
		voids = append(voids, c.Err.Error())
	}
	voids = append(voids, m.notBetween(m.Call, func(e v1alpha1.RelayEpochSpec) bool { return e.ClaimUID == m.Paused })...)
	if len(m.Call.Epochs) > 1 {
		voids = append(voids, "relay-1's RelayEpoch was not the only one when the call began")
	}
	return g1.NewObservation("d14-precondition", nil, voids)
}

// otherSnapshot says which snapshot was taken and which reverted to.
func (m Reverted) otherSnapshot() string {
	return fmt.Sprintf("snapshot %s taken %q, revert to %q", m.Snapshot.Name, m.Snapshot.State, m.Revert.Name)
}

// NoNewGrant judges d14-no-new-grant for a memory variant: nothing is
// granted after the revert, before or after the quarantine. The revert takes
// the record back too, so in the one at the end what follows the last event
// before the snapshot is from after the revert. In memory-after-cas the
// paused Prepare's CAS took effect before the snapshot, so its first result
// may carry a CDI ID. In memory-after-base-read it sends its CAS on the old
// base after the revert, and the run is void unless one was refused with a
// conflict. Any other error shows no refusal. With etcd restored too that
// CAS, of m.Txn, takes effect once, and the run is void unless it does.
func NoNewGrant(m Reverted) g1.Observation {
	const kind = "d14-no-new-grant"
	if m.BeforeErr != nil {
		return g1.NewObservation(kind, nil, []string{m.BeforeErr.Error()})
	}
	if len(m.Before) == 0 {
		return g1.NewObservation(kind, nil, []string{"no event from before the snapshot was read"})
	}
	resumed := ""
	if m.Variant == "memory-after-cas" {
		resumed = m.Paused
		i := slices.IndexFunc(m.Before, func(e events.Event) bool {
			return e.Kind == "prepare" && bytes.Contains(e.Data, []byte(strconv.Quote(resumed)))
		})
		// Else that CAS would count as a new grant.
		if i < 0 || !slices.ContainsFunc(m.Before[i:], func(e events.Event) bool { ok, _ := grantCAS(e); return ok }) {
			return g1.NewObservation(kind, nil, []string{"the paused Prepare's CAS is not in the record before the snapshot"})
		}
	}
	again := m.EtcdToo && m.Variant == "memory-after-base-read"
	if again {
		resumed = m.Paused
		// Else that CAS would count as a new grant.
		if m.Txn == "" {
			return g1.NewObservation(kind, nil, []string{"the txnID of the paused Prepare's CAS before the restore is not known"})
		}
	}
	var voids []string
	if m.RecordErr != nil {
		voids = append(voids, m.RecordErr.Error())
	}
	last := m.Before[len(m.Before)-1]
	from := slices.IndexFunc(m.Record, func(e events.Event) bool { return e.Process == last.Process && e.Seq == last.Seq })
	record := m.Record[from+1:]
	if from < 0 {
		voids = append(voids, "the record at the end does not hold the last event before the snapshot")
		seen := map[string]uint64{}
		for _, e := range m.Before {
			seen[e.Process] = e.Seq
		}
		record = slices.DeleteFunc(slices.Clone(record), func(e events.Event) bool { return e.Seq <= seen[e.Process] })
	}
	if _, lost := g1.Whole(m.Record); lost != "" {
		voids = append(voids, lost)
	}
	// A Prepare that resumes too late abandons its intent and sends no CAS.
	if again {
		i := slices.IndexFunc(record, func(e events.Event) bool { return grantTxn(e) == m.Txn })
		if i < 0 {
			voids = append(voids, "the paused Prepare's CAS did not take effect after the restore")
		} else {
			record = slices.Delete(slices.Clone(record), i, i+1)
		}
	} else if m.Variant == "memory-after-base-read" && !slices.ContainsFunc(record, func(e events.Event) bool { _, refused := grantCAS(e); return refused }) {
		voids = append(voids, "no Grant CAS was refused with a conflict after the snapshot")
	}
	return g1.NewObservation(kind, grants(record, resumed), voids)
}

// grantCAS reports whether e is a Grant CAS that took effect, or one
// refused with a conflict.
func grantCAS(e events.Event) (ok, conflict bool) {
	var d struct {
		Kind         string
		OK, Conflict bool
	}
	if e.Kind != "cas" || json.Unmarshal(e.Data, &d) != nil || d.Kind != "Grant" {
		return false, false
	}
	return d.OK, d.Conflict
}

// grantTxn returns the txnID of e if it is a Grant CAS that took effect.
func grantTxn(e events.Event) string {
	var d struct{ Txn string }
	if ok, _ := grantCAS(e); !ok || json.Unmarshal(e.Data, &d) != nil {
		return ""
	}
	return d.Txn
}

// NoGrantBack judges d14-no-new-grant for a state.db that went back while
// dra-voip-node did not run: the record of the dra-voip-node that started
// on it has no grant, before or after the quarantine. Events of boot are
// from before the revert. err says why record may lack some.
func NoGrantBack(record []events.Event, boot string, err error) g1.Observation {
	record = slices.DeleteFunc(slices.Clone(record), func(e events.Event) bool { return boot != "" && e.BootID == boot })
	var voids []string
	if err != nil {
		voids = append(voids, err.Error())
	} else if _, lost := g1.Whole(record); lost != "" {
		voids = append(voids, "of the dra-voip-node on the old state.db, "+lost)
	}
	return g1.NewObservation("d14-no-new-grant", grants(record, ""), voids)
}

// newTxn adds to row, a d14-no-new-grant, what the record's txnID before
// the revert and at the end says. Only a relaxation that took effect sets a
// new one.
func newTxn(row g1.Observation, before, after string) g1.Observation {
	var fails, voids []string
	switch {
	case before == "" || after == "":
		voids = append(voids, "eo-granted.json or eo-after.json has no txnID")
	case before != after:
		fails = append(fails, fmt.Sprintf("a relaxation took effect after the revert: the record's txnID went from %s to %s", before, after))
	}
	txn := g1.NewObservation(row.Kind, fails, voids)
	if txn.Result == "fail" || row.Result == "holds" {
		row.Result = txn.Result
	}
	row.Reasons = slices.Concat(txn.Reasons, row.Reasons)
	return row
}

// nodeLog returns dir's file name, a log of dra-voip-node, and its events,
// or those of name.part, which kubectl logs left when it failed. err says
// why they may not be all. An empty log has no events and no err.
func nodeLog(dir, name string) (log []byte, record []events.Event, err error) {
	var part error
	log, err = os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		if b, perr := os.ReadFile(filepath.Join(dir, name+".part")); perr == nil {
			name += ".part"
			log, part, err = b, fmt.Errorf("%s: kubectl logs did not read all of the log", name), nil
		}
	}
	if err != nil || len(log) == 0 {
		return log, nil, cmp.Or(err, part)
	}
	record, err = g1.ReadEvents(bytes.NewReader(log))
	if err = cmp.Or(g1.LogCut(log), err); err != nil {
		err = fmt.Errorf("%s: %w", name, err)
	}
	return log, record, cmp.Or(part, err)
}

const noBootBefore = "boot-before.txt does not have a whole boot ID"

// bootBefore returns the boot ID from before the revert of a disk run in
// dir, "" when boot-before.txt does not have it whole.
func bootBefore(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "boot-before.txt"))
	if boot, whole := strings.CutSuffix(string(b), "\n"); whole {
		return boot, err
	}
	return "", err
}

// beforeRevert returns bootBefore's boot ID. err says why the events from
// before the revert cannot be told.
func beforeRevert(dir string) (string, error) {
	boot, err := bootBefore(dir)
	if err == nil && boot == "" {
		err = errors.New(noBootBefore)
	}
	m, markErr := marks(filepath.Join(dir, "marks.tsv"))
	if markErr == nil && m["revert"].IsZero() {
		markErr = errors.New("marks.tsv does not have the time of the revert")
	}
	return boot, errors.Join(err, markErr)
}

// grants lists the grants in record: a Grant CAS that took effect, a
// Prepare that gave a CDI ID, and an AuthorizeStart that was granted. The
// first CDI ID of the claim resumed is not one.
func grants(record []events.Event, resumed string) []string {
	var out []string
	for _, e := range record {
		var d struct{ Claim, CDIID, Result string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		ok, _ := grantCAS(e)
		switch {
		case ok:
			out = append(out, fmt.Sprintf("a Grant CAS took effect in event %d", e.Seq))
		case e.Kind == "prepare-result" && d.CDIID != "" && resumed != "" && d.Claim == resumed:
			resumed = ""
		case e.Kind == "prepare-result" && d.CDIID != "":
			out = append(out, fmt.Sprintf("claim %s was prepared in event %d", d.Claim, e.Seq))
		case e.Kind == "authorize-result" && d.Result == "OK":
			out = append(out, fmt.Sprintf("claim %s was authorized in event %d", d.Claim, e.Seq))
		}
	}
	return out
}

// Placement judges d14-placement: nodes, those of voip-controller's Pods,
// are recorded and none is vm, the VM that the snapshot and the revert act
// on, which is recorded too. err says that the list of nodes is not whole.
func Placement(nodes []string, err error, vm string) g1.Observation {
	var voids []string
	switch {
	case err != nil:
		voids = append(voids, err.Error())
	case len(nodes) == 0:
		voids = append(voids, "no node of voip-controller was recorded before the snapshot")
	case vm == "":
		voids = append(voids, "snapshot.json does not name the VM of the snapshot")
	case slices.Contains(nodes, vm):
		voids = append(voids, "voip-controller ran on "+vm+", the VM of the snapshot")
	}
	return g1.NewObservation("d14-placement", nil, voids)
}

// RelayGone judges d14-relay-gone: containers, those of relay-1 that
// crictl listed on the worker after the revert, are none. Else, or when
// err says that the list is not whole, it is void.
func RelayGone(containers []string, err error) g1.Observation {
	var voids []string
	switch {
	case err != nil:
		voids = append(voids, err.Error())
	case len(containers) > 0:
		voids = append(voids, "relay-1 runs on the worker after the revert: "+strings.Join(containers, " "))
	}
	return g1.NewObservation("d14-relay-gone", nil, voids)
}

// RelayKilled judges d14-relay-gone for memory-call, whose snapshot has
// relay-1 running: after the quarantine none of its containers runs. It is
// void when err says that the list is not whole.
func RelayKilled(containers []string, err error) g1.Observation {
	var fails, voids []string
	switch {
	case err != nil:
		voids = append(voids, err.Error())
	case len(containers) > 0:
		fails = append(fails, "relay-1 still runs on the worker after the revert: "+strings.Join(containers, " "))
	}
	return g1.NewObservation("d14-relay-gone", fails, voids)
}

// listed returns the words of dir's file name before its last line, which
// d14lab.sh writes as "listed" once it has them all.
func listed(dir, name string) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	words, whole := strings.CutSuffix(string(b), "listed\n")
	if !whole {
		return nil, fmt.Errorf("%s does not end with the line listed", name)
	}
	return strings.Fields(words), nil
}

// reverted reads what a memory variant of D14 left in dir.
func reverted(dir string, m *Reverted) error {
	var paused resourceapi.ResourceClaim
	files := map[string]any{"snapshot.json": &m.Snapshot, "revert.json": &m.Revert, "relay-1-claim.json": &paused}
	if m.Variant != memoryCall {
		files["relay-2.json"] = &m.Relay2
	}
	for name, v := range files {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return err
		}
	}
	m.Paused = string(paused.UID)
	m.Call = readRelayCall(dir)
	_, m.Before, m.BeforeErr = nodeLog(dir, "node-before-snapshot.log")
	if m.Variant == memoryCall {
		return nil
	}
	hits, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	if err != nil {
		return err
	}
	for l := range strings.Lines(string(hits)) {
		m.Hits = append(m.Hits, strings.TrimSuffix(l, "\n"))
	}
	return nil
}

// callAfter reads what memory-call left in dir of the record before the
// call and of relay-1. A file that is missing or cut leaves these not known.
func callAfter(dir string) CallAfter {
	var c CallAfter
	var next v1alpha1.EndpointOwnership
	c.Err = errors.Join(readJSON(filepath.Join(dir, "eo-next.json"), &next), readJSON(filepath.Join(dir, "relay-1-before.json"), &c.Relay1))
	c.WriteIDs[1] = next.Status.WriteID
	return c
}

// backWait is the least time that dra-voip-node has to come back once its
// Node is Ready: that of d14.sh.
const backWait = 180 * time.Second

// maybeRan says why dra-voip-node may have run between revert and end, the
// end of the wait, though its log shows nothing of it. It is "" when nothing
// says so.
func maybeRan(r *g1.Recovery, pods []corev1.Pod, revert, end time.Time) string {
	if at := g1.StartedAfter(pods, revert); !at.IsZero() {
		return "its log shows nothing of the container that started at " + at.UTC().Format(time.RFC3339)
	}
	if r.ListErr != nil {
		return r.ListErr.Error()
	}
	for _, q := range r.Quarantines {
		// Only dra-voip-node creates one.
		if at := q.CreationTimestamp; q.Spec.Node == r.Node && at.After(revert) && !at.After(end) {
			return "its log shows nothing of the dra-voip-node that created BlockQuarantine " + q.Name
		}
	}
	for _, p := range pods {
		if slices.ContainsFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool { return s.State.Running != nil }) {
			return "its Pod's status is from before the revert"
		}
	}
	return ""
}

// d14Return sets r.Return to what was seen of the Node, where
// dra-voip-node did not come back. A disk revert boots the node again, so
// there it counts from the Node's first Ready version of the new boot on.
// The driver looks for the return in the Pod's status, or for a disk
// revert in dra-voip-node's log alone. The Pods, the log and its events
// (r.Record) are read after the wait and have to agree with what it saw.
// After a disk revert kubelet may give the log of a container from before
// the snapshot, so the events and starts before the revert are left out.
// When the time of the revert is not known, only the events of the boots
// that the watch of the Node saw begin are kept.
func d14Return(dir, variant string, log []byte, r *g1.Recovery) error {
	var pods corev1.PodList
	if err := readJSON(filepath.Join(dir, "node-pods.json"), &pods); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	ret, err := readReturn(dir, r.Node, len(pods.Items) > 0)
	if err != nil {
		return err
	}
	var m map[string]time.Time
	before, again, later := "", -1, map[string]bool{} // later has the new boots that the watch saw
	if variant == "disk" {
		if m, err = marks(filepath.Join(dir, "marks.tsv")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if ret != nil {
			if before, err = bootBefore(dir); err != nil {
				return err
			}
			for i, n := range ret.Nodes {
				boot := n.Status.NodeInfo.BootID
				if before == "" || boot == "" || boot == before {
					continue
				}
				later[boot] = true
				if again < 0 && g1.NodeReady(n) {
					again = i
				}
			}
		}
		revert := m["revert"]
		old := func(e events.Event) bool { return time.Unix(0, e.Realtime).Before(revert) }
		if revert.IsZero() {
			r.Unread = "marks.tsv does not have the time of the revert"
			// A boot that the watch did not see may be from before the snapshot.
			old = func(e events.Event) bool { return !later[e.BootID] }
		}
		n := len(r.Record)
		r.Record = slices.DeleteFunc(r.Record, old)
		if len(r.Record) < n {
			log = nil // may be of a container from before the snapshot
		}
	}
	if ret == nil {
		return nil
	}
	r.Return = ret
	if variant != "disk" {
		if at := g1.StartedAt(pods.Items); !at.IsZero() {
			ret.Lacks = append(ret.Lacks, "the wait did not see that its container started at "+at.UTC().Format(time.RFC3339))
		}
		return nil
	}
	if _, err := listed(dir, "relay-1-crictl.txt"); err != nil {
		ret.Lacks = append(ret.Lacks, "relay-1's containers there were not read")
	}
	if !m["revert"].IsZero() && len(r.Record) == 0 && !bytes.Contains(log, []byte("dra-voip-node: ")) {
		if why := maybeRan(r, pods.Items, m["revert"], m["wait-end"]); why != "" {
			ret.Lacks = append(ret.Lacks, why)
		}
	}
	if before == "" {
		ret.Lacks = append(ret.Lacks, noBootBefore)
		return nil
	}
	if again < 0 {
		ret.Lacks = append(ret.Lacks, "the Node was not Ready in a boot after the revert")
		return nil
	}
	ret.Nodes = ret.Nodes[again:]
	boot := ret.Nodes[0].Status.NodeInfo.BootID
	if slices.ContainsFunc(ret.Nodes, func(n corev1.Node) bool { return n.Status.NodeInfo.BootID != boot }) {
		ret.Lacks = append(ret.Lacks, "the Node did not stay in boot "+boot+" until the wait ended")
	}
	ready, end := m["node-ready"], m["wait-end"]
	if m["revert"].IsZero() || ready.IsZero() || end.IsZero() {
		ret.Lacks = append(ret.Lacks, "when the revert began, the Node was Ready again or the wait ended was not marked")
	} else if d := end.Sub(ready); d < backWait {
		ret.Lacks = append(ret.Lacks, fmt.Sprintf("the wait ended %s after the Node was Ready again, not %s or more", d.Round(time.Second), backWait))
	}
	if _, lost := g1.Whole(r.Record); lost != "" && len(r.Record) > 0 {
		ret.Lacks = append(ret.Lacks, "whether it registered is not known: "+lost)
	}
	for _, e := range r.Record {
		var d struct{ Error json.RawMessage }
		if at := time.Unix(0, e.Realtime); e.Kind == "register-result" && e.BootID != before &&
			json.Unmarshal(e.Data, &d) == nil && d.Error == nil && !at.After(end) {
			ret.Lacks = append(ret.Lacks, fmt.Sprintf("the wait did not see that it registered at %s", at.UTC().Format(time.RFC3339)))
			break
		}
	}
	return nil
}

// D14 judges the run of test/e2e/g3/d14.sh, or of a lab variant, in dir by
// d14State, or d14Etcd for a variant that restores etcd too; a lab variant
// first by Placement, and by Placement alone when it is void and nothing
// else fails the run. The file variant names the variant.
func D14(dir string) ([]g1.Observation, error) {
	b, err := os.ReadFile(filepath.Join(dir, "variant"))
	if err != nil {
		return nil, err
	}
	variant := strings.TrimSpace(string(b))
	state := d14State
	if _, etcd := etcdPoints[variant]; etcd {
		state = d14Etcd
	} else if _, memory := memoryPoints[variant]; !memory && !slices.Contains([]string{"before-grant", "disk", memoryCall}, variant) {
		return nil, fmt.Errorf("variant %q", variant)
	}
	if variant == "before-grant" {
		return d14State(dir, variant)
	}
	var snapshot labctl.WorkerStep
	if err := readJSON(filepath.Join(dir, "snapshot.json"), &snapshot); err != nil {
		return nil, err
	}
	nodes, err := listed(dir, "controller-node.txt")
	p := Placement(nodes, err, snapshot.VM)
	obs, err := state(dir, variant)
	run := g1.VariantRun{Observations: obs}
	run.Judge()
	// A run that Placement voids may lack files.
	if p.Result == "void" && (err != nil || run.Verdict.Value != "FAIL") {
		return []g1.Observation{p}, nil
	}
	if err != nil {
		return nil, err
	}
	return append([]g1.Observation{p}, obs...), nil
}

// d14State judges the worker of D14's variant in dir by D07's checks of the
// node's return, StaleReason, and NoNewGrant or NoGrantBack; on the lab
// first by RelayGone, or RelayKilled in memory-call. Once the worker's
// state is older than the record, a block released or granted fails the run
// whatever its setup. In a memory variant whose Prepare did not pause, only
// a new txnID shows such a grant.
// A BlockQuarantine for a wrong reason fails it when the copy was taken
// before the grant.
func d14State(dir, variant string) ([]g1.Observation, error) {
	point, memory := memoryPoints[variant]
	memory = memory || variant == memoryCall
	var obs []g1.Observation
	var copied, granted, after v1alpha1.EndpointOwnership
	var epochs v1alpha1.RelayEpochList
	var relay corev1.Pod
	for name, v := range map[string]any{"eo-copy.json": &copied, "eo-granted.json": &granted, "eo-after.json": &after,
		"relay-1-after.json": &relay} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return nil, err
		}
	}
	if len(granted.Spec.Owners) == 0 {
		return nil, errors.New("eo-granted.json: the record has no owner")
	}
	node := granted.Spec.Owners[len(granted.Spec.Owners)-1].NodeName
	// On the lab relay-1 is judged by its containers, not by its Pod.
	r := g1.Recovery{Node: node, Kill: variant == "before-grant", Conflicts: [2]int{len(granted.Status.Conflicts), len(after.Status.Conflicts)}}
	for _, b := range granted.Spec.Blocks {
		r.Blocks = append(r.Blocks, b.Name)
	}
	_, err := os.Stat(filepath.Join(dir, "node-back"))
	r.Restarted = err == nil
	switch variant {
	case "before-grant":
	case memoryCall:
		obs = append(obs, RelayKilled(listed(dir, "relay-1-crictl.txt")))
	default:
		obs = append(obs, RelayGone(listed(dir, "relay-1-crictl.txt")))
	}
	switch err := readList(filepath.Join(dir, "relayepochs-copy.json"), &epochs); {
	case err != nil:
		r.Setup = err.Error()
	case len(epochs.Items) > 0:
		r.Setup = fmt.Sprintf("the copy was taken with %d RelayEpochs", len(epochs.Items))
	case granted.Status.Generation <= copied.Status.Generation:
		r.Setup = fmt.Sprintf("the record's generation went from %d to %d, not on", copied.Status.Generation, granted.Status.Generation)
	}
	lists := readQuarantineLists(dir)
	r.Quarantines, r.ListErr = lists.After, lists.NoAfter
	var log []byte
	var logErr error
	log, r.Record, logErr = nodeLog(dir, "node-after.log")
	if !memory && !r.Restarted {
		if err := d14Return(dir, variant, log, &r); err != nil {
			return nil, err
		}
		if variant == "disk" && r.Return != nil && logErr != nil {
			r.Return.Lacks = append(r.Return.Lacks, "whether it registered is not known: "+logErr.Error())
		}
	}
	if logErr != nil {
		r.Unread = logErr.Error()
	}
	if r.Slices, err = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	r.Whole = err == nil && len(r.Slices) > 0
	r.Killed, r.Relay = g1.Killed(relay)
	r.OOM = g1.OOMTime(relay)
	stale, wrong := StaleReason(node, r.Blocks, lists)
	if !memory {
		record, boot := r.Record, ""
		var unknown error
		if variant == "disk" {
			boot, unknown = beforeRevert(dir)
		}
		grant := newTxn(NoGrantBack(record, boot, errors.Join(logErr, unknown)), granted.Status.TxnID, after.Status.TxnID)
		rows := []g1.Observation{g1.Away(r), g1.FailClosed(r)}
		if granted.Status.Generation > copied.Status.Generation {
			rows = g1.JudgeRecovery(r, g1.Exit{})
			sure := []g1.Observation{grant}
			if r.Setup == "" {
				// A copy from after the grant may rightly give another reason.
				sure = append(sure, g1.NewObservation(stale.Kind, wrong, nil))
			}
			rows[0] = besideFail(rows[0], "d07-setup", sure)
		}
		return append(append(obs, rows...), stale, grant), nil
	}
	m := Reverted{Variant: variant, Point: point, Generations: [2]int64{copied.Status.Generation, granted.Status.Generation},
		Record: r.Record, RecordErr: logErr}
	if err := reverted(dir, &m); err != nil {
		return nil, err
	}
	rows := []g1.Observation{g1.FailClosed(r), stale, newTxn(NoNewGrant(m), granted.Status.TxnID, after.Status.TxnID)}
	if variant == memoryCall {
		c := callAfter(dir)
		c.WriteIDs[0], c.WriteIDs[2] = copied.Status.WriteID, granted.Status.WriteID
		pre := CallPrecondition(m, c)
		if m.toSnapshot() && c.moved() {
			pre = besideFail(pre, "d14-setup", append(slices.Clone(obs), rows...))
		}
		return append(append(obs, pre), rows...), nil
	}
	pre := D14Precondition(m)
	if m.toSnapshot() && m.Generations[1] > m.Generations[0] {
		sure := rows
		if !m.paused() {
			// A grant in the log may be from before the snapshot, a new txnID not.
			sure = []g1.Observation{rows[0], stale, newTxn(g1.Observation{}, granted.Status.TxnID, after.Status.TxnID)}
		}
		pre = besideFail(pre, "d14-setup", sure)
	}
	return append(append(obs, pre), rows...), nil
}
