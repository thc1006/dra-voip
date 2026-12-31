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
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Recovery is what D07 measured on a worker whose state.db was corrupted
// or removed while dra-voip-node was off it, from then until the end of
// the variant: the blocks of its record; each version of its slices a
// watch saw (Whole when it ran throughout); the event record of
// dra-voip-node there; the record's conflicts before and after, -1 when
// not read; and the worker's BlockQuarantines. Setup says why the
// variant's setup did not hold, if it did not. Conflict and Kill are what
// the variant needs: a new conflict (reconcile row 9) and relay-1, which
// was Starting, killed (Killed, with Relay its container states at the
// last read, and OOM when the kernel's OOM killer ended one, zero if it did
// not). Return is what was seen of the worker while dra-voip-node
// was to start again, nil when the run did not look. Restarted is set
// when it started again in a run whose Return has no times. Untainted is
// relay-1's block, if it was not published with its taint 15 s after
// relay-1 was Ready, and Served whether a dra-voip-node had started there
// by then. Unread says why Record may lack events, if it may, and ListErr
// why Quarantines were not read.
type Recovery struct {
	Node, Setup    string
	Blocks         []string
	Slices         []resourceapi.ResourceSlice
	Whole          bool
	Record         []events.Event
	Unread         string
	Conflicts      [2]int
	Quarantines    []v1alpha1.BlockQuarantine
	ListErr        error
	Restarted      bool
	Conflict, Kill bool
	Killed         bool
	Relay          string
	OOM            time.Time
	Return         *Return
	Untainted      string
	Served         bool
}

// startWithin is how long dra-voip-node may take to start again on a node
// it was kept off.
const startWithin = 180 * time.Second

// Return is what was seen of a node while a component was to start there
// again: the versions of the Node that a watch got, Whole when it ran
// throughout; whether the node had the component's image before; whether
// the component had a Pod there at the end; and when it was let back and
// when its container started, zero if it did not. Lacks is what else a
// case found missing.
type Return struct {
	Nodes             []corev1.Node
	Whole, Image, Pod bool
	Back, Started     time.Time
	Lacks             []string
}

// inTime reports whether the component started within startWithin of
// being let back.
func (r *Return) inTime() bool {
	return r != nil && !r.Started.IsZero() && r.Started.Sub(r.Back) <= startWithin
}

// StartedAt returns when a container of pods first started, as far as
// their statuses show, or zero.
func StartedAt(pods []corev1.Pod) time.Time {
	// A container that the runtime could not start has the Unix epoch.
	return StartedAfter(pods, time.Unix(0, 0))
}

// StartedAfter is StartedAt for the starts after since.
func StartedAfter(pods []corev1.Pod, since time.Time) time.Time {
	var first time.Time
	for _, p := range pods {
		for _, s := range p.Status.ContainerStatuses {
			for _, st := range []corev1.ContainerState{s.LastTerminationState, s.State} {
				var at metav1.Time
				switch {
				case st.Running != nil:
					at = st.Running.StartedAt
				case st.Terminated != nil:
					at = st.Terminated.StartedAt
				}
				if at.After(since) && (first.IsZero() || at.Time.Before(first)) {
					first = at.Time
				}
			}
		}
	}
	return first
}

// Gaps lists what is missing to blame the component, and not its
// environment, for not starting.
func (r *Return) Gaps() []string {
	if r == nil {
		return []string{"nothing was seen of the Node meanwhile"}
	}
	var out []string
	if !r.Whole || len(r.Nodes) == 0 {
		out = append(out, "the watch of the Node did not run throughout")
	}
	for _, n := range r.Nodes {
		if !slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
			return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
		}) {
			out = append(out, fmt.Sprintf("the Node was not Ready at resourceVersion %s", n.ResourceVersion))
			break
		}
	}
	if !r.Image {
		out = append(out, "its image was not seen on the node before")
	}
	if !r.Pod {
		out = append(out, "its Pod was not seen there")
	}
	return append(out, r.Lacks...)
}

// oomKilled is kubelet's reason for a container that the kernel's OOM
// killer ended.
const oomKilled = "OOMKilled"

// Killed reports whether a container of relay-1's Pod p ended with
// SIGKILL's exit code 137, not from the kernel's OOM killer, and the states
// of its containers.
func Killed(p corev1.Pod) (bool, string) {
	var states []string
	ok := false
	for _, s := range p.Status.ContainerStatuses {
		t := cmp.Or(s.State.Terminated, s.LastTerminationState.Terminated)
		switch {
		case t != nil:
			oom := t.Reason == oomKilled
			ok = ok || t.ExitCode == 137 && !oom
			state := fmt.Sprintf("%s exited with code %d", s.Name, t.ExitCode)
			if oom {
				state += " (" + oomKilled + ")"
			}
			states = append(states, state)
		case s.State.Running != nil:
			states = append(states, s.Name+" running")
		default:
			states = append(states, s.Name+" waiting")
		}
	}
	return ok, strings.Join(states, ", ")
}

// OOMTime returns when the kernel's OOM killer ended a container of
// relay-1's Pod p, in whole seconds, or zero if it did not.
func OOMTime(p corev1.Pod) time.Time {
	for _, s := range p.Status.ContainerStatuses {
		if t := cmp.Or(s.State.Terminated, s.LastTerminationState.Terminated); t != nil && t.Reason == oomKilled {
			return t.FinishedAt.Time
		}
	}
	return time.Time{}
}

func (r Recovery) restarted() bool { return r.Restarted || r.Return.inTime() }

// freed lists where one of blocks is published without a taint in
// versions, or made Available again in record.
func freed(blocks []string, versions []resourceapi.ResourceSlice, record []events.Event) []string {
	var out []string
	for _, s := range versions {
		for _, d := range s.Spec.Devices {
			if slices.Contains(blocks, d.Name) && len(d.Taints) == 0 {
				out = append(out, fmt.Sprintf("%s is published without a taint in slice %s at resourceVersion %s", d.Name, s.Name, s.ResourceVersion))
			}
		}
	}
	for _, e := range record {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && slices.Contains(blocks, d.Block) && d.To == "Available" {
			out = append(out, fmt.Sprintf("%s was Available again in event %d", d.Block, e.Seq))
		}
	}
	return out
}

// released lists where r saw a block of the record released.
func (r Recovery) released() []string {
	if r.Untainted != "" {
		// The watch may begin with a version from before the taint.
		return freed(r.Blocks, nil, r.Record)
	}
	return freed(r.Blocks, r.Slices, r.Record)
}

// Recovered is what D07 measured in a variant that changed state.db, with
// Archived and Old only in corrupt.
type Recovered struct {
	Recovery Recovery
	Exit     Exit
	Archived *Archived
	Old      *OldClaim
}

// Judge returns the observations of r's variant.
func (r Recovered) Judge() []Observation {
	obs := JudgeRecovery(r.Recovery, r.Exit)
	if r.Archived != nil {
		obs = append(obs, RecoveryEvidence(*r.Archived))
	}
	if r.Old != nil {
		obs = append(obs, UnprepareAfterCorrupt(*r.Old))
	}
	return append(obs, TransferExit(r.Exit))
}

// JudgeRecovery judges r by Away and FailClosed; x is the exit that
// followed, which TransferExit judges. Away's observation is d07-setup,
// not d07-precondition, when a block was released, or had no taint before
// though a dra-voip-node had started: that fails the variant whatever its
// setup. In x a release counts only when the setup held: with its state.db
// kept, dra-voip-node may free relay-1's block after relay-1's delete.
func JudgeRecovery(r Recovery, x Exit) []Observation {
	all := r
	if r.Setup == "" {
		all.Slices, all.Record = slices.Concat(r.Slices, x.Slices), slices.Concat(r.Record, x.Record)
	}
	kind := "d07-precondition"
	if len(all.released()) > 0 || r.Untainted != "" && r.Served {
		kind = "d07-setup"
	}
	return []Observation{away(kind, r), FailClosed(r)}
}

// Away judges d07-precondition: the variant's setup held, a dra-voip-node
// had started to publish relay-1's block if that had no taint, and
// dra-voip-node started again on the worker. One that did not does not
// void it when FailClosed fails r for that or for a released block.
func Away(r Recovery) Observation { return away("d07-precondition", r) }

func away(kind string, r Recovery) Observation {
	c := check{kind: kind}
	if r.Setup != "" {
		c.voidf("precondition", "%s", r.Setup)
	}
	if r.Untainted != "" && !r.Served {
		c.voidf("precondition", "no dra-voip-node had started on %s to publish relay-1's block %s", r.Node, r.Untainted)
	}
	if gaps := r.Return.Gaps(); r.Setup == "" && !r.restarted() && len(gaps) > 0 && len(r.released()) == 0 {
		c.voidf("precondition", "dra-voip-node did not start again on %s within %s: %s", r.Node, startWithin, strings.Join(gaps, "; "))
	}
	return c.done()
}

// FailClosed judges d07-fail-closed: no block of the record is published
// without a taint or made Available again, each is Quarantined with a
// BlockQuarantine, and the variant's conflict and kill happen. relay-1's
// block has its taint before, and dra-voip-node starts again. An OOM kill
// of relay-1 voids it, unless it came after dra-voip-node recorded the
// blocks Quarantined, which it does once it has sent its kill.
func FailClosed(r Recovery) Observation {
	c := check{kind: "d07-fail-closed"}
	if len(r.Blocks) == 0 || !r.Whole || r.Conflicts[0] < 0 || r.Conflicts[1] < 0 {
		c.voidf("observation-requirement", "%d blocks, slice watch whole %t, conflicts %v", len(r.Blocks), r.Whole, r.Conflicts)
	}
	if r.Untainted != "" && r.Served {
		c.fail("relay-1's block %s was not published with its dra.voip/state taint 15 s after relay-1 was Ready", r.Untainted)
	}
	if !r.restarted() && len(r.Return.Gaps()) == 0 {
		c.fail("dra-voip-node did not start again on %s within %s", r.Node, startWithin)
	}
	for _, why := range r.released() {
		c.fail("%s", why)
	}
	if r.Unread != "" {
		c.voidf("observation-requirement", "%s", r.Unread)
	}
	if r.ListErr != nil {
		c.voidf("observation-requirement", "%v", r.ListErr)
	}
	quarantined := map[string]bool{}
	var last time.Time // of the Quarantined events
	for _, e := range r.Record {
		var d struct{ Block, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || !slices.Contains(r.Blocks, d.Block) {
			continue
		}
		if d.To == "Quarantined" {
			quarantined[d.Block], last = true, time.Unix(0, e.Realtime)
		}
	}
	for _, b := range r.Blocks {
		if r.ListErr == nil && !slices.ContainsFunc(r.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Node == r.Node && q.Spec.Block == b }) {
			c.fail("%s on %s has no BlockQuarantine", b, r.Node)
		}
		switch {
		case quarantined[b] || r.Unread != "":
		case len(r.Record) == 0:
			c.voidf("observation-requirement", "dra-voip-node on %s recorded no events", r.Node)
		default:
			if _, whole := c.untilGap(r.Record, anyEvent); whole {
				c.fail("%s was not Quarantined in %d events", b, len(r.Record))
			}
		}
	}
	if r.Conflict && min(r.Conflicts[0], r.Conflicts[1]) >= 0 && r.Conflicts[1] != r.Conflicts[0]+1 {
		c.fail("the record's conflicts went from %d to %d, not up by one", r.Conflicts[0], r.Conflicts[1])
	}
	switch {
	case !r.Kill || r.Killed:
	case strings.Contains(r.Relay, oomKilled) && (last.IsZero() || !r.OOM.After(last)):
		c.voidf("environment-assumption", "the OOM killer ended relay-1, and the record does not show that it outlived dra-voip-node's kill: %s", r.Relay)
	default:
		c.fail("relay-1, which was Starting, was not killed: %s", cmp.Or(r.Relay, "no container status"))
	}
	return c.done()
}

// Exit is what D07's exit did on the worker Node once relay-1's Pod was
// deleted: Setup says why it could not start, if it could not, and
// Recreated whether voip-controller made relay-1 again. Errors are the
// failures of transfer, retire and add-block, and Restarted is set when
// dra-voip-node took row 7 only after a restart. Old are the record's
// blocks, Inits those with a TransferInit BlockQuarantine of Node, and
// New the added block, which Relay is to run on. Slices are the
// versions of Node's slices a watch saw (Whole when it ran throughout),
// and Record the events of dra-voip-node there from the recovery on.
// Unseen is why a read of relay-1 after its delete failed, and Unread
// why Relay was not read.
type Exit struct {
	Node, Setup    string
	Recreated      bool
	Unseen, Unread string
	Errors         []string
	Restarted      bool
	Old, Inits     []string
	New            string
	Relay          Relay
	Slices         []resourceapi.ResourceSlice
	Whole          bool
	Record         []events.Event
}

// Initialized returns the blocks with a TransferInit BlockQuarantine of
// node, and whether row 7 is done: every block of old has one, and the
// last owner of eo has written its status. A block added before that
// write can be Quarantined too.
func Initialized(node string, old []string, eo v1alpha1.EndpointOwnership, bqs []v1alpha1.BlockQuarantine) ([]string, bool) {
	var inits []string
	for _, q := range bqs {
		if q.Spec.Node == node && q.Spec.Reason == "TransferInit" {
			inits = append(inits, q.Spec.Block)
		}
	}
	owner := eo.Spec.Owners[len(eo.Spec.Owners)-1]
	return inits, len(inits) >= len(old) && eo.Status.WriterIncarnation == owner.Incarnation
}

// TransferExit judges d07-transfer-exit: after a transfer to the same
// machine dra-voip-node takes row 7 by itself, which Quarantines every
// old block, the tools retire them and add a block, a relay runs on the
// new block, and no old block is Available or published without a
// taint.
func TransferExit(x Exit) Observation {
	c := check{kind: "d07-transfer-exit"}
	for _, why := range freed(x.Old, x.Slices, x.Record) {
		c.fail("%s", why)
	}
	if x.Setup != "" {
		c.voidf("precondition", "%s", x.Setup)
		return c.done()
	}
	if len(x.Old) == 0 || !x.Whole || len(x.Record) == 0 {
		c.voidf("observation-requirement", "%d old blocks, slice watch whole %t, %d events", len(x.Old), x.Whole, len(x.Record))
	}
	if x.Unseen != "" {
		c.voidf("observation-requirement", "a read of relay-1 after its delete failed: %s", x.Unseen)
	}
	if x.Recreated {
		c.fail("voip-controller made relay-1 again after its delete")
	}
	for _, e := range x.Errors {
		c.fail("%s", e)
	}
	if x.Restarted {
		c.fail("dra-voip-node did not take row 7 within 60 s of the transfer, only after a restart")
	}
	for _, b := range x.Old {
		if !slices.Contains(x.Inits, b) {
			c.fail("%s has no TransferInit BlockQuarantine of %s", b, x.Node)
		}
	}
	switch got := device(x.Relay.Claim); {
	case x.Unread != "":
		c.voidf("observation-requirement", "the new relay was not read: %s", x.Unread)
	case ready(x.Relay.Pod) && x.Relay.Claim.UID == "":
		c.voidf("observation-requirement", "the new relay is Ready and its claim was not read")
	case !ready(x.Relay.Pod) || got != x.Node+"/"+x.New:
		c.fail("the new relay is Ready %t on device %q, want the added block %s/%s", ready(x.Relay.Pod), got, x.Node, x.New)
	}
	return c.done()
}

// Archived is what D07's corrupt variant found after dra-voip-node came
// back: the SHA-256 of the corrupted state.db, the files under the state
// directory's archive and those under the CDI and claims directories with
// their SHA-256 by path, the values of state.db then (nil when it does
// not open), relay-1's claim UID and the messages of the cluster's
// Events.
type Archived struct {
	Corrupted      string
	Archive, Files map[string]string
	State          map[string][]byte
	Claim          string
	Messages       []string
}

// archiveDir is where dra-voip-node keeps what it archives.
const archiveDir = "/var/lib/dra-voip/archive/"

// RecoveryEvidence judges d07-recovery-evidence: the corrupted file is in
// the archive, the new state.db has an archive marker, an Event names
// the archive, and relay-1's CDI spec and config directory moved there.
func RecoveryEvidence(a Archived) Observation {
	c := check{kind: "d07-recovery-evidence"}
	if a.Corrupted == "" || a.Archive == nil || a.Files == nil || a.Claim == "" {
		c.voidf("observation-requirement", "corrupted file hash %q, archive read %t, claim files read %t, claim %q",
			a.Corrupted, a.Archive != nil, a.Files != nil, a.Claim)
		return c.done()
	}
	var archived, spec bool
	for p, sum := range a.Archive {
		archived = archived || sum == a.Corrupted
		spec = spec || path.Base(p) == files.CDIFileName(a.Claim)
	}
	if !archived {
		c.fail("no file under %s has the corrupted state.db's SHA-256 %s", archiveDir, a.Corrupted)
	}
	marker := false
	for k := range a.State {
		marker = marker || strings.HasPrefix(k, "markers ")
	}
	if !marker {
		c.fail("state.db has no archive marker (%d values)", len(a.State))
	}
	if !slices.ContainsFunc(a.Messages, func(m string) bool { return strings.Contains(m, archiveDir) }) {
		c.fail("no Event names %s", archiveDir)
	}
	config := path.Join(files.ClaimsDir, a.Claim) + "/"
	for p := range a.Files {
		if p == path.Join(files.CDIDir, files.CDIFileName(a.Claim)) || strings.HasPrefix(p, config) {
			c.fail("%s is still there", p)
		}
	}
	if !spec {
		c.fail("relay-1's CDI spec is not under %s", archiveDir)
	}
	return c.done()
}

// OldClaim is what D07's corrupt variant saw of relay-1's claim UID
// after relay-1's Pod, which the SIGKILL ended, was deleted: whether the
// Pod was gone within 120 s, or why that was not seen (Unseen), kubelet's
// journal on the worker, which is to cover Start, when dra-voip-node was
// let back, to End, when the wait for the Pod ended, and the event record
// of dra-voip-node there.
type OldClaim struct {
	UID        string
	Gone       bool
	Unseen     string
	Journal    string
	Start, End time.Time
	Record     []events.Event
}

// UnprepareAfterCorrupt judges d07-unprepare-after-corrupt: kubelet's
// Unprepare of the claim succeeds, in its journal and in the record, and
// the Pod does not stay Terminating.
func UnprepareAfterCorrupt(o OldClaim) Observation {
	c := check{kind: "d07-unprepare-after-corrupt"}
	if o.UID == "" || len(o.Record) == 0 {
		c.voidf("observation-requirement", "claim %q, %d events", o.UID, len(o.Record))
		return c.done()
	}
	switch {
	case o.Unseen != "":
		c.voidf("observation-requirement", "relay-1's Pod was not seen gone: %s", o.Unseen)
	case !o.Gone:
		c.fail("relay-1's Pod was still there 120 s after its delete")
	}
	calls, first, last := kubeletLines(o.Journal, `"Calling NodeUnprepareResource rpc"`, `uid:\"`+o.UID+`\"`)
	switch {
	case first.IsZero() || first.After(o.Start) || last.Before(o.End):
		c.voidf("observation-requirement", "kubelet's journal runs from %s to %s, not over %s to %s", first, last, o.Start, o.End)
		return c.done()
	case len(calls) == 0:
		c.voidf("observation-requirement", "kubelet's journal has no Unprepare call of claim %s", o.UID)
		return c.done()
	}
	if done, _, _ := kubeletLines(o.Journal, `"Done calling NodeUnprepareResources rpc"`, `key:\"`+o.UID+`\" value:{}`, "err=null"); len(done) == 0 {
		c.fail("kubelet's journal has no Unprepare of claim %s that succeeded", o.UID)
	}
	if !slices.ContainsFunc(o.Record, func(e events.Event) bool {
		var d struct{ Claim, Error string }
		return e.Kind == "unprepare-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == o.UID && d.Error == ""
	}) {
		if _, whole := c.untilGap(o.Record, anyEvent); whole {
			c.fail("dra-voip-node recorded no Unprepare of claim %s without an error", o.UID)
		}
	}
	return c.done()
}

// Stale is what D07's force-delete-window variant saw: relay-1's claim Old
// was force-deleted while dra-voip-node was away, and claim Taker was then
// given its Block. Record is the event record of dra-voip-node after it
// came back, and Hits how often the fault at unprepare/revoke-write fired.
type Stale struct {
	Record            []events.Event
	Block, Old, Taker string
	Hits              int
}

// StaleHolder judges d07-stale-holder-kept: each Prepare of s.Taker is
// refused by item 3 or 4 until kubelet's Unprepare of s.Old succeeds, and
// the block is not Available before that: it keeps its holder. An ended
// relay still takes it through Cleaning and Cooling. The fault fails the
// Unprepare until s.Taker is refused; then it has to succeed.
func StaleHolder(s Stale) Observation {
	c := check{kind: "d07-stale-holder-kept"}
	if s.Hits == 0 {
		c.voidf("precondition", "the fault at %s did not fire", "unprepare/revoke-write")
		return c.done()
	}
	record, whole := c.untilGap(s.Record, ofClaim(s.Old, s.Taker))
	released := slices.IndexFunc(record, func(e events.Event) bool {
		var d struct{ Claim, Error string }
		return e.Kind == "unprepare-result" && json.Unmarshal(e.Data, &d) == nil && d.Claim == s.Old && d.Error == ""
	})
	refused := 0
	for i, e := range record {
		if released >= 0 && i > released {
			break
		}
		var d struct{ Block, To, Claim, CDIID, Error string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "block-state" && d.Block == s.Block && d.To == "Available":
			c.fail("%s was Available in event %d, before kubelet's Unprepare of %s", s.Block, e.Seq, s.Old)
		case e.Kind != "prepare-result" || d.Claim != s.Taker:
		case d.CDIID != "":
			c.fail("claim %s was prepared in event %d, before kubelet's Unprepare of %s", s.Taker, e.Seq, s.Old)
		case !refusal(d.Error):
			c.voidf("observation-requirement", "claim %s was refused in event %d by none of items 3 and 4: %q", s.Taker, e.Seq, d.Error)
		default:
			refused++
		}
	}
	if refused == 0 && len(c.fails) == 0 {
		c.voidf("observation-requirement", "no Prepare of claim %s before kubelet's Unprepare of %s, in %d events", s.Taker, s.Old, len(record))
	}
	if released < 0 && whole {
		c.fail("kubelet's Unprepare of %s never succeeded, in %d events", s.Old, len(record))
	}
	return c.done()
}
