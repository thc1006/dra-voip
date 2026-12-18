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
	"fmt"
	"os"
	"path/filepath"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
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
// machine than the Node's, and dra-voip-node, the same Pod, stopped at
// least twice after the record was applied, the last time on row 3.
func D13Precondition(m NewMachine) g1.Observation {
	var voids []string
	o := m.Applied.Spec.Owners
	if len(o) == 0 || o[len(o)-1].MachineUUID == m.Node.Status.NodeInfo.SystemUUID {
		voids = append(voids, "the record does not name another machine than "+m.Node.Status.NodeInfo.SystemUUID)
	}
	if n := restarts(m.Pod) - restarts(m.PodBefore); m.Pod.UID != m.PodBefore.UID || n < 2 {
		voids = append(voids, fmt.Sprintf("dra-voip-node on %s stopped %d times after the record, Pod %s then %s; want 2 of one Pod",
			m.Node.Name, n, m.PodBefore.UID, m.Pod.UID))
	}
	if why := lastStop(m); !strings.Contains(why, "reconcile row 3") {
		voids = append(voids, fmt.Sprintf("dra-voip-node's last stop was on %q, not reconcile row 3", why))
	}
	return g1.NewObservation("d13-precondition", nil, voids)
}

// lastStop is why dra-voip-node last stopped: its termination message, or
// else the last line of its previous run's log.
func lastStop(m NewMachine) string {
	for _, s := range m.Pod.Status.ContainerStatuses {
		if t := s.LastTerminationState.Terminated; t != nil && t.Message != "" {
			return t.Message
		}
	}
	lines := strings.Split(strings.TrimRight(m.PreviousLog, "\n"), "\n")
	return lines[len(lines)-1]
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
// block of the record, which row 3 never publishes (design L418).
func NotPublished(m NewMachine) g1.Observation {
	var fails, voids []string
	if !m.Whole || len(m.Applied.Spec.Blocks) == 0 {
		voids = append(voids, fmt.Sprintf("slice watch whole %t, %d blocks", m.Whole, len(m.Applied.Spec.Blocks)))
	}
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
	a, b := m.Applied.Status, m.After.Status
	var fails []string
	if a.Generation != b.Generation || a.WriterIncarnation != b.WriterIncarnation || a.TxnID != b.TxnID || a.WriteID != b.WriteID {
		fails = append(fails, fmt.Sprintf("the record went from generation %d, writer %d, txnID %q, writeID %q to %d, %d, %q, %q",
			a.Generation, a.WriterIncarnation, a.TxnID, a.WriteID, b.Generation, b.WriterIncarnation, b.TxnID, b.WriteID))
	}
	return g1.NewObservation("d13-no-write", fails, nil)
}

// D13 judges the run of test/e2e/g3/d13.sh in dir.
func D13(dir string) ([]g1.Observation, error) {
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
	return []g1.Observation{D13Precondition(m), ConflictAppended(m), NotPublished(m), NoWrite(m)}, nil
}
