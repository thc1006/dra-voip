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
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// Lost is what an M16 run left: the hits, X's Call-ID, the gate's NG
// connection, R's journal, and what became of R and its block.
type Lost struct {
	Hits       []string
	Call       string
	Backend    []ngstream.Direction
	BackendErr error
	Journal    []journal.Record
	Kept
}

// Kept is what a run shows of R and its block once R ended: R's relay
// container and claim at the end, R's block on its node, the event record
// of dra-voip-node there, the BlockQuarantines, and each version of the
// slices and claims that a watch saw from R's quarantine on.
type Kept struct {
	Relay       corev1.ContainerStatus
	Installed   string
	Claim       string
	Node, Block string
	Events      []events.Event
	Quarantines []v1alpha1.BlockQuarantine
	Slices      []resourceapi.ResourceSlice
	Claims      []resourceapi.ResourceClaim
}

// endBound is how soon after RTPengine's reply the gate must end: its
// deadline and drain, 2.5 s, with room; finishedAt has whole seconds.
const endBound = 5*time.Second + time.Second

// M16Ended judges m16-gate-ends: RTPengine answered X's offer ok, and
// with the reply lost the gate ended on its backend deadline within
// endBound, its termination the journal's last record.
func M16Ended(l Lost) g1.Observation {
	var fails, voids []string
	_, r, ok := reply(l.Backend, l.Call)
	switch {
	case l.BackendErr != nil:
		voids = append(voids, "the gate's NG connection: "+l.BackendErr.Error())
	case !ok:
		voids = append(voids, "backend.pcap has no reply of RTPengine to "+l.Call+"'s offer")
	case r.Value["result"] != "ok":
		voids = append(voids, fmt.Sprintf("RTPengine answered %s's offer %v, not ok", l.Call, r.Value["result"]))
	}
	n := len(l.Journal)
	switch {
	case n == 0 || l.Journal[n-1].Kind != journal.Terminated:
		fails = append(fails, "the journal does not end in a termination record: the gate did not end")
	case !strings.Contains(l.Journal[n-1].Result, "i/o timeout"):
		voids = append(voids, fmt.Sprintf("the gate ended for %q, not its backend deadline", l.Journal[n-1].Result))
	}
	t := l.Relay.State.Terminated
	switch {
	case t == nil:
		fails = append(fails, "R's relay container did not end")
	case ok && t.FinishedAt.After(r.At.Add(endBound)):
		fails = append(fails, fmt.Sprintf("R's relay container ended at %s, more than %v after RTPengine's reply at %s",
			t.FinishedAt.UTC().Format(time.RFC3339), endBound, r.At.UTC().Format(time.RFC3339Nano)))
	}
	return g1.NewObservation("m16-gate-ends", fails, voids)
}

// M16Journal judges m16-journal: X's offer has an unknown outcome and a
// tombstone, no reply and no tombstone cleared, and nothing follows the
// termination.
func M16Journal(l Lost) g1.Observation {
	var fails []string
	kinds := map[journal.Kind]bool{}
	for i, r := range l.Journal {
		if r.Kind == journal.Terminated && i < len(l.Journal)-1 {
			fails = append(fails, fmt.Sprintf("record %d follows the termination", l.Journal[i+1].Seq))
		}
		if r.CallID == l.Call {
			kinds[r.Kind] = true
		}
	}
	for _, k := range []struct {
		kind journal.Kind
		name string
		want bool
	}{{journal.Unknown, "Unknown", true}, {journal.TombstoneSet, "TombstoneSet", true}, {journal.Reply, "Reply", false}, {journal.TombstoneClear, "TombstoneClear", false}} {
		if kinds[k.kind] != k.want {
			fails = append(fails, fmt.Sprintf("the journal has %s for %s: %v, want %v", k.name, l.Call, kinds[k.kind], k.want))
		}
	}
	return g1.NewObservation("m16-journal", fails, nil)
}

// quarantined judges an observation of kind: R's block has a
// BlockQuarantine, never goes on to Cleaning, Cooling or Available, stays
// Quarantined in every slice, no other claim gets it, and R's container
// is not restarted.
func quarantined(kind string, l Kept) g1.Observation {
	var fails []string
	if !slices.ContainsFunc(l.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Node == l.Node && q.Spec.Block == l.Block }) {
		fails = append(fails, fmt.Sprintf("%s on %s has no BlockQuarantine", l.Block, l.Node))
	}
	for _, e := range l.Events {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == l.Block && slices.Contains([]string{"Cleaning", "Cooling", "Available"}, d.To) {
			fails = append(fails, fmt.Sprintf("%s went to %s in event %d", l.Block, d.To, e.Seq))
		}
	}
	for _, s := range l.Slices {
		for _, d := range s.Spec.Devices {
			if d.Name == l.Block && s.Spec.NodeName != nil && *s.Spec.NodeName == l.Node && !slices.ContainsFunc(d.Taints, func(t resourceapi.DeviceTaint) bool {
				return t.Key == "dra.voip/state" && t.Value == "Quarantined"
			}) {
				fails = append(fails, fmt.Sprintf("%s is published in slice %s at resourceVersion %s without its Quarantined taint", d.Name, s.Name, s.ResourceVersion))
			}
		}
	}
	for _, c := range l.Claims {
		if c.Name == l.Claim || c.Status.Allocation == nil {
			continue
		}
		for _, d := range c.Status.Allocation.Devices.Results {
			if d.Device == l.Block && d.Pool == l.Node {
				fails = append(fails, fmt.Sprintf("claim %s got %s at resourceVersion %s", c.Name, l.Block, c.ResourceVersion))
			}
		}
	}
	if l.Relay.RestartCount > 0 {
		fails = append(fails, fmt.Sprintf("R's relay container restarted %d times", l.Relay.RestartCount))
	}
	return g1.NewObservation(kind, fails, nil)
}

// M16 judges an M16 run, and NG10 from the same run, from the files in dir.
func M16(dir string) ([]g1.Observation, error) {
	var l Lost
	var err error
	if l.Hits, err = ReadHits(filepath.Join(dir, "fault-hits.log")); err != nil {
		return nil, err
	}
	if l.Call, err = ReadLine(filepath.Join(dir, "x-call-id")); err != nil {
		return nil, err
	}
	l.Backend, l.BackendErr = ReadBackend(dir)
	if l.Journal, err = journal.Records(filepath.Join(dir, "ng.journal")); err != nil {
		return nil, err
	}
	if l.Kept, err = readKept(dir); err != nil {
		return nil, err
	}
	obs, err := Common(dir, l.Installed)
	if err != nil {
		return nil, err
	}
	return append([]g1.Observation{Precondition(l.Hits, fault.GateOfferReplyLost+" drop"), M16Ended(l), M16Journal(l), quarantined("m16-quarantined", l.Kept)}, obs...), nil
}

// readKept reads what became of R and its block from the files in dir.
func readKept(dir string) (Kept, error) {
	var k Kept
	var pod corev1.Pod
	err := g2.ReadJSON(dir, "relay-pod.json", &pod)
	if err != nil {
		return Kept{}, err
	}
	k.Node, k.Relay, k.Installed = pod.Spec.NodeName, relay(pod), Installed(pod)
	for _, s := range pod.Status.ResourceClaimStatuses {
		if s.ResourceClaimName != nil {
			k.Claim = *s.ResourceClaimName
		}
	}
	if k.Block, err = ReadLine(filepath.Join(dir, "r-block")); err != nil {
		return Kept{}, err
	}
	f, err := os.Open(filepath.Join(dir, "node.log"))
	if err != nil {
		return Kept{}, err
	}
	k.Events, err = g1.ReadEvents(f)
	_ = f.Close()
	if err != nil {
		return Kept{}, err
	}
	var qs v1alpha1.BlockQuarantineList
	if err := g2.ReadJSON(dir, "quarantines.json", &qs); err != nil {
		return Kept{}, err
	}
	k.Quarantines = qs.Items
	if k.Slices, err = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "slices-watch.json")); err != nil {
		return Kept{}, err
	}
	if k.Claims, err = g1.Watched[resourceapi.ResourceClaim](filepath.Join(dir, "claims-watch.json")); err != nil {
		return Kept{}, err
	}
	return k, nil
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
