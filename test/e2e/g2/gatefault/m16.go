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

package gatefault

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// Lost is what an M16 run left: X's Call-ID, the gate's NG connection,
// R's journal, whether the fault hit an offer, of X or not, after which R
// must end, and what became of R and its block.
type Lost struct {
	Call       string
	Fired      bool
	Backend    []ngstream.Direction
	BackendErr error
	Journal    []journal.Record
	JournalCut error // why Journal is not whole
	Kept
}

// Kept is gatefault-hits, gatefault-pod and what a run shows of R and its block
// once R ended: R's relay container and claim at the end, R's block on its node,
// the event record of dra-voip-node there, the BlockQuarantines, each
// version of the slices and claims that a watch saw from R's quarantine
// on, both without a break if Whole, when relay-5's wait ended by the
// node's clock, and why the reuse check was not made as planned, if it was
// not.
type Kept struct {
	Hit         g1.Observation
	Pod         g1.Observation
	Relay       corev1.ContainerStatus
	Installed   string
	Claim       string
	Node, Block string
	BlockErr    error // why Block is empty
	Events      []events.Event
	// NodeCut is why the log that Events are from is not whole, or does not
	// start before R's Pod was made.
	NodeCut     error
	Quarantines []v1alpha1.BlockQuarantine
	ListErr     error // why Quarantines were not read
	Slices      []resourceapi.ResourceSlice
	Claims      []resourceapi.ResourceClaim
	Whole       bool
	WaitEnd     time.Time
	Missed      string
}

// hit reports whether gatefault-hits holds.
func (k Kept) hit() bool { return k.Hit.Result == "holds" }

// ended reports whether R, which served calls and left records, whole if
// cut is nil, is known to have ended without a seal. Its block must then
// be quarantined.
func (k Kept) ended(records []journal.Record, cut error) bool {
	return hasKind(records, journal.Terminated) || k.Relay.State.Terminated != nil && g2.ReadToEnd(records, cut) && !hasKind(records, journal.Seal)
}

// findings are the failures and voids of an observation.
type findings struct{ fails, voids []string }

// add adds msg, a failure if the run shows what makes it one: the fault's
// hit, or what else needs the same of R.
func (f *findings) add(shown bool, msg string) {
	if shown {
		f.fails = append(f.fails, msg)
	} else {
		f.voids = append(f.voids, "not judged, as nothing shows the fault: "+msg)
	}
}

// runsOn adds to f that R's relay container did not end, or that no status of
// it was read.
func (k Kept) runsOn(f *findings, shown bool) {
	if k.Relay.Name == "" {
		f.voids = append(f.voids, "relay-pod.json has no status of R's relay container")
		return
	}
	f.add(shown, "R's relay container did not end")
}

// endBound is how soon after RTPengine's reply the gate must end: its
// deadline and drain, 2.5 s, with room; finishedAt has whole seconds.
const endBound = 5*time.Second + time.Second

// M16Ended judges m16-gate-ends: RTPengine answered X's offer ok, and
// with the reply lost the gate ended on its backend deadline within
// endBound, its termination the journal's last record.
func M16Ended(l Lost) g1.Observation {
	var f findings
	open := unanswered(l.Journal, l.JournalCut)
	_, r, ok := reply(l.Backend, l.Call)
	switch {
	case l.BackendErr != nil:
		f.voids = append(f.voids, "the gate's NG connection: "+l.BackendErr.Error())
	case l.Call == "":
		f.voids = append(f.voids, unknownX)
	case !ok:
		f.voids = append(f.voids, "backend.pcap has no reply of RTPengine to "+l.Call+"'s offer")
	case r.Value["result"] != "ok":
		f.voids = append(f.voids, fmt.Sprintf("RTPengine answered %s's offer %v, not ok", l.Call, r.Value["result"]))
	}
	if l.JournalCut != nil {
		f.voids = append(f.voids, l.JournalCut.Error())
	}
	n := len(l.Journal)
	switch {
	case !g2.ReadToEnd(l.Journal, l.JournalCut): // void already
	case n == 0 || l.Journal[n-1].Kind != journal.Terminated:
		f.add(l.hit() || len(open) > 0, "the journal does not end in a termination record: the gate did not end")
	case !strings.Contains(l.Journal[n-1].Result, "i/o timeout"):
		f.voids = append(f.voids, fmt.Sprintf("the gate ended for %q, not its backend deadline", l.Journal[n-1].Result))
	}
	t := l.Relay.State.Terminated
	switch {
	case t == nil:
		l.runsOn(&f, l.Fired || len(open) > 0 || hasKind(l.Journal, journal.Terminated))
	case ok && t.FinishedAt.After(r.At.Add(endBound)):
		f.add(l.hit() || slices.Contains(open, firstOfferID(l.Journal, l.Call)), fmt.Sprintf("R's relay container ended at %s, more than %v after RTPengine's reply at %s",
			t.FinishedAt.UTC().Format(time.RFC3339), endBound, r.At.UTC().Format(time.RFC3339Nano)))
	}
	return g1.NewObservation("m16-gate-ends", f.fails, f.voids)
}

// M16Journal judges m16-journal: X's offer has an unknown outcome and a
// tombstone, no reply and no tombstone cleared, and nothing follows the
// termination. A journal that is not whole voids it.
func M16Journal(l Lost) g1.Observation {
	var f findings
	if l.JournalCut != nil {
		f.voids = append(f.voids, l.JournalCut.Error())
	}
	first := firstOfferID(l.Journal, l.Call)
	var timedOut bool
	kinds, ofFirst := map[journal.Kind]bool{}, map[journal.Kind]bool{}
	for i, r := range l.Journal {
		if r.Kind == journal.Terminated && i < len(l.Journal)-1 {
			f.fails = append(f.fails, fmt.Sprintf("record %d follows the termination", l.Journal[i+1].Seq))
		}
		timedOut = timedOut || r.Kind == journal.Terminated && strings.Contains(r.Result, "i/o timeout")
		if r.CallID == l.Call {
			kinds[r.Kind] = true
			ofFirst[r.Kind] = ofFirst[r.Kind] || r.ID == first
		}
	}
	if l.Call == "" {
		return g1.NewObservation("m16-journal", f.fails, append(f.voids, unknownX))
	}
	lost := slices.Contains(unanswered(l.Journal, l.JournalCut), first)
	for _, k := range []struct {
		kind        journal.Kind
		name        string
		want, shown bool
	}{
		{journal.Unknown, "Unknown", true, timedOut && ofFirst[journal.Request] && !ofFirst[journal.Reply]},
		{journal.TombstoneSet, "TombstoneSet", true, ofFirst[journal.Unknown]},
		{journal.Reply, "Reply", false, lost},
		{journal.TombstoneClear, "TombstoneClear", false, lost},
	} {
		if kinds[k.kind] != k.want && (kinds[k.kind] || g2.ReadToEnd(l.Journal, l.JournalCut)) {
			f.add(l.hit() || k.shown, fmt.Sprintf("the journal has %s for %s: %v, want %v", k.name, l.Call, kinds[k.kind], k.want))
		}
	}
	return g1.NewObservation("m16-journal", f.fails, f.voids)
}

// quarantined judges an observation of kind: R's block has a
// BlockQuarantine, never goes on to Cleaning, Cooling or Available, stays
// Quarantined in every slice, no other claim gets it, and R's container
// is not restarted. Unless shown says that R's end must quarantine it, the
// block only stays R's own while R runs. A reuse check not made as
// planned, or not whole in the files, voids it, and so do a list of the
// BlockQuarantines that was not read, and a node log that is not whole or
// starts after R's Pod was made, which can lack such a move. Without R's
// block the row is void too, unless its node has no BlockQuarantine at all
// or R's container restarted. Without R's node no BlockQuarantine counts as
// missing.
func quarantined(kind string, l Kept, shown bool) g1.Observation {
	var f findings
	switch {
	case l.Node == "":
		f.voids = append(f.voids, unknownNode)
	case l.Block == "":
		f.voids = append(f.voids, unknownBlock)
	case l.Missed != "":
		f.voids = append(f.voids, "the reuse check: "+l.Missed)
	default:
		f.voids = unseen(l)
	}
	if l.ListErr != nil {
		f.voids = append(f.voids, l.ListErr.Error())
	} else if l.Node != "" && !slices.ContainsFunc(l.Quarantines, func(q v1alpha1.BlockQuarantine) bool {
		return q.Spec.Node == l.Node && (l.Block == "" || q.Spec.Block == l.Block)
	}) {
		f.add(shown, fmt.Sprintf("%s on %s has no BlockQuarantine", cmp.Or(l.Block, "R's block"), l.Node))
	}
	for _, e := range l.Events {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == l.Block && slices.Contains([]string{"Cleaning", "Cooling", "Available"}, d.To) {
			f.add(shown, fmt.Sprintf("%s went to %s in event %d", l.Block, d.To, e.Seq))
		}
	}
	for _, s := range l.Slices {
		for _, d := range s.Spec.Devices {
			if d.Name == l.Block && s.Spec.NodeName != nil && *s.Spec.NodeName == l.Node && g1.DeviceState(d) != "Quarantined" {
				f.add(shown, fmt.Sprintf("%s is published in slice %s at resourceVersion %s without its Quarantined taint", d.Name, s.Name, s.ResourceVersion))
			}
		}
	}
	for _, c := range l.Claims {
		if c.Name == l.Claim || c.Status.Allocation == nil {
			continue
		}
		for _, d := range c.Status.Allocation.Devices.Results {
			if d.Device == l.Block && d.Pool == l.Node {
				f.add(shown || l.Relay.State.Running != nil, fmt.Sprintf("claim %s got %s at resourceVersion %s", c.Name, l.Block, c.ResourceVersion))
			}
		}
	}
	if l.Relay.RestartCount > 0 {
		f.fails = append(f.fails, fmt.Sprintf("R's relay container restarted %d times", l.Relay.RestartCount))
	}
	if l.NodeCut != nil {
		f.voids = append(f.voids, "node.log: "+l.NodeCut.Error())
	}
	return g1.NewObservation(kind, f.fails, f.voids)
}

// relay-5 waits for reuseWait, which starts after relay-4's block went to
// Serving. dra-voip-node records an event each round of 5 s; two may be
// missing at the end of the wait.
const (
	reuseWait = 180 * time.Second
	twoRounds = 10 * time.Second
)

// unseen returns what the files of a reuse check made as planned do not
// show: relay-4's block Serving, in the slices and in the event record,
// and relay-5's claim. A wait of relay-5 that ends less than reuseWait after
// that Serving does not count, nor does an event record with a gap, or one
// that ends more than twoRounds before the wait. relay-4's block may have
// served before R's was Quarantined.
func unseen(l Kept) []string {
	var out []string
	if !l.Whole {
		out = append(out, "a watch of the reuse check broke before its end")
	}
	var block string
	waiting := false
	for _, c := range l.Claims {
		if a := c.Status.Allocation; strings.HasPrefix(c.Name, "relay-4-") && a != nil && len(a.Devices.Results) > 0 {
			block = a.Devices.Results[0].Device
		}
		waiting = waiting || strings.HasPrefix(c.Name, "relay-5-")
	}
	if !waiting {
		out = append(out, "the claims' watch has no claim of relay-5")
	}
	if !slices.ContainsFunc(l.Slices, func(s resourceapi.ResourceSlice) bool {
		return slices.ContainsFunc(s.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == block && g1.DeviceState(d) == "Serving" })
	}) {
		out = append(out, "the watches do not show relay-4's block Serving")
	}
	var quarantined bool
	var served, end int64
	for i, e := range l.Events {
		if e.Seq != uint64(i+1) {
			return append(out, fmt.Sprintf("dra-voip-node's record has no event %d", i+1))
		}
		var d struct{ Block, To string }
		end = max(end, e.Realtime)
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		quarantined = quarantined || d.Block == l.Block && d.To == "Quarantined"
		if quarantined && served == 0 && d.Block == block && d.To == "Serving" {
			served = e.Realtime
		}
	}
	if served == 0 {
		return append(out, "dra-voip-node's record does not show relay-4's block go to Serving after R's to Quarantined")
	}
	if d := l.WaitEnd.Sub(time.Unix(0, served)); d < reuseWait {
		out = append(out, fmt.Sprintf("relay-5's wait ended %s after relay-4's block went to Serving, want %s", d, reuseWait))
	}
	if d := l.WaitEnd.Sub(time.Unix(0, end)); d > twoRounds {
		out = append(out, fmt.Sprintf("dra-voip-node's record ends %s before relay-5's wait does", d))
	}
	return out
}

// M16 judges an M16 run, and NG10 from the same run, from the files in dir.
func M16(dir string) ([]g1.Observation, error) {
	var l Lost
	var errCall, err error
	l.Call, errCall = readWholeLine(filepath.Join(dir, "x-call-id"))
	l.Backend, l.BackendErr = CountedBackend(dir)
	l.Journal, l.JournalCut = g2.WholeJournal(filepath.Join(dir, "ng.journal"))
	l.Kept = readKept(dir)
	obs, err := Common(dir, l.Installed)
	if err != nil {
		return nil, err
	}
	l.Hit = Hits(dir, fault.GateOfferReplyLost+" drop")
	l.Fired = l.hit()
	l.Hit = hitFirst(l.Hit, l.Journal, l.JournalCut, l.Call)
	return append(append(l.rows(), obs...), l.Pod), errors.Join(errCall, l.BlockErr)
}

// rows are the observations of M16 but Common's.
func (l Lost) rows() []g1.Observation {
	return []g1.Observation{l.Hit, M16Ended(l), M16Journal(l), quarantined("m16-quarantined", l.Kept, l.Fired || l.ended(l.Journal, l.JournalCut))}
}

// readKept reads what became of R and its block from the files in dir. A file
// that is missing or cut voids what needs it.
func readKept(dir string) Kept {
	var k Kept
	pod, owner := readPod(dir)
	k.Pod = owner
	k.Node, k.Relay, k.Installed = pod.Spec.NodeName, relay(pod), Installed(pod)
	for _, s := range pod.Status.ResourceClaimStatuses {
		if s.ResourceClaimName != nil {
			k.Claim = *s.ResourceClaimName
		}
	}
	k.Block, k.BlockErr = readWholeLine(filepath.Join(dir, "r-block"))
	record, cut, nerr := ReadNode(dir, pod)
	if k.Events, k.NodeCut = record, cut; nerr != nil {
		k.NodeCut = errors.New(g0a.MaskText(dir, nerr.Error()))
	}
	k.Quarantines, k.ListErr = readQuarantines(dir)
	var errs [4]error
	k.Slices, errs[0] = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json"))
	k.Claims, errs[1] = g1.Watched[resourceapi.ResourceClaim](filepath.Join(dir, "claims-watch.json"))
	k.Whole = g2.Whole(dir, "slices-watch") && g2.Whole(dir, "claims-watch")
	missed, err := os.ReadFile(filepath.Join(dir, "reuse-missed.txt"))
	errs[2] = err
	k.WaitEnd, errs[3] = g2.ReadWindowEnd(dir)
	switch k.Missed = strings.TrimSpace(string(missed)); {
	case k.Missed == "none":
		k.Missed = ""
	case k.Missed == "" && err == nil:
		k.Missed = "reuse-missed.txt is empty"
	}
	if err := errors.Join(errs[:]...); err != nil && k.Missed == "" {
		k.Missed = g0a.MaskText(dir, err.Error())
	}
	return k
}

// readQuarantines reads the BlockQuarantines at the end of the run in dir.
func readQuarantines(dir string) ([]v1alpha1.BlockQuarantine, error) {
	l, err := g2.ReadQuarantineList(dir, "quarantines.json")
	if err != nil {
		err = errors.New(g0a.MaskText(dir, err.Error()))
	}
	return l, err
}

// ReadNode returns the events in dir's node.log, of dra-voip-node on the node
// of R's Pod pod, and why they are not all since before pod was made.
func ReadNode(dir string, pod corev1.Pod) (record []events.Event, cut, err error) {
	log, err := os.ReadFile(filepath.Join(dir, "node.log"))
	if err != nil {
		return nil, nil, err
	}
	record, cut = g1.ReadEvents(bytes.NewReader(log))
	if cut = cmp.Or(g1.LogCut(log), cut); cut == nil {
		return record, startsBefore(record, pod.CreationTimestamp.Time), nil
	}
	// The cut can leave half an event: read the others line by line.
	record = nil
	for line := range strings.Lines(string(log)) {
		if evs, err := g1.ReadEvents(strings.NewReader(line + "\n")); err == nil {
			record = append(record, evs...)
		}
	}
	return record, cut, nil
}

// startsBefore returns an error unless record, the events of a node log,
// starts before t. The log of a restarted dra-voip-node starts at the
// restart.
func startsBefore(record []events.Event, t time.Time) error {
	if len(record) == 0 {
		return errors.New("the log has no event")
	}
	if record[0].Realtime == 0 {
		return errors.New("the log's first event has no time")
	}
	if at := time.Unix(0, record[0].Realtime); !at.Before(t) {
		return fmt.Errorf("the log starts at %s, not before R's Pod was made at %s", at.UTC().Format(time.RFC3339Nano), t.UTC().Format(time.RFC3339))
	}
	return nil
}

// readPod returns R's Pod from relay-pod.json in dir, and gatefault-pod, void
// unless that Pod owns R's claim, which the driver keeps in r-claim.json before
// the fault. In place of another Pod, or one that was not read, it returns what
// the claim has of R's.
func readPod(dir string) (corev1.Pod, g1.Observation) {
	var pod corev1.Pod
	var claim resourceapi.ResourceClaim
	perr, cerr := g2.ReadJSON(dir, "relay-pod.json", &pod), g2.ReadJSON(dir, "r-claim.json", &claim)
	owner, a := metav1.GetControllerOf(&claim), claim.Status.Allocation
	var voids []string
	if err := errors.Join(perr, cerr); err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	switch {
	case cerr != nil: // void already
	case owner == nil || a == nil || len(a.Devices.Results) == 0:
		voids = append(voids, "r-claim.json has no owner or no device")
	case perr != nil || owner.UID != pod.UID:
		if perr == nil {
			voids = append(voids, fmt.Sprintf("relay-pod.json has Pod %q, and R's claim %s is of Pod %s", pod.UID, claim.Name, owner.UID))
		}
		pod = corev1.Pod{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: claim.CreationTimestamp}, Spec: corev1.PodSpec{NodeName: a.Devices.Results[0].Pool},
			Status: corev1.PodStatus{ResourceClaimStatuses: []corev1.PodResourceClaimStatus{{ResourceClaimName: &claim.Name}}}}
	}
	return pod, g1.NewObservation("gatefault-pod", nil, voids)
}

// Installed returns the image ID that the install container of R's Pod p
// ran: it copies voip-relay into the relay container, which runs
// RTPengine's image.
func Installed(p corev1.Pod) string {
	i := slices.IndexFunc(p.Status.InitContainerStatuses, func(s corev1.ContainerStatus) bool { return s.Name == "install" })
	if i < 0 {
		return ""
	}
	return p.Status.InitContainerStatuses[i].ImageID
}

// relay returns the status of the relay container of R's Pod p.
func relay(p corev1.Pod) corev1.ContainerStatus {
	i := slices.IndexFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool { return s.Name == "relay" })
	if i < 0 {
		return corev1.ContainerStatus{}
	}
	return p.Status.ContainerStatuses[i]
}
