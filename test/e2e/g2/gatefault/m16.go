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
	"fmt"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// Lost is what an M16 run left: the hits, X's Call-ID, the gate's NG
// connection, R's journal and R's relay container at the end.
type Lost struct {
	Hits       []string
	Call       string
	Backend    []ngstream.Direction
	BackendErr error
	Journal    []journal.Record
	Relay      corev1.ContainerStatus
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

// M16 judges an M16 run, and NG10 from the same run, from the files in dir.
func M16(dir string) ([]g1.Observation, error) {
	var l Lost
	var err error
	if l.Hits, err = readHits(filepath.Join(dir, "fault-hits.log")); err != nil {
		return nil, err
	}
	if l.Call, err = readLine(filepath.Join(dir, "x-call-id")); err != nil {
		return nil, err
	}
	l.Backend, l.BackendErr = readBackend(dir)
	if l.Journal, err = journal.Records(filepath.Join(dir, "ng.journal")); err != nil {
		return nil, err
	}
	var pod corev1.Pod
	if err := readJSON(filepath.Join(dir, "relay-pod.json"), &pod); err != nil {
		return nil, err
	}
	for _, s := range pod.Status.ContainerStatuses {
		if s.Name == "relay" {
			l.Relay = s
		}
	}
	obs, err := common(dir, l.Relay)
	if err != nil {
		return nil, err
	}
	return append([]g1.Observation{precondition(l.Hits, fault.GateOfferReplyLost+" drop"), M16Ended(l), M16Journal(l)}, obs...), nil
}
