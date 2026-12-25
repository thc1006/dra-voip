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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// M07 judges Kamailio's restart while a call runs on the lab.
// m07-precondition holds when Kamailio kept its one Pod, and so its
// database, and a Pod that is Ready has restarted containers, by the
// variant's signal. m07-ready holds when
// the Pod was Ready again in time. m07-dialogs-kept holds when each
// dialog is listed after the restart with the same dra variable, which
// starts with its set, Claim UID and epoch, m07-media-unaffected when the
// call was not affected, as D08's, and m07-delete-after when its relay got
// its delete after the restart. These three are void unless the kill, the
// restart and that listing all came within the call, by evidence that can
// be used.
//
// The new-* variants kill it with no call running. m07-new-call holds
// when one of SIPp's calls then completed, whose time the driver
// recorded, and m07-oracle-call when the oracle call after that is ok.
func M07(dir string) ([]g1.Observation, error) {
	at, err := marks(filepath.Join(dir, "marks.tsv"))
	if err != nil {
		return nil, err
	}
	pre, ready := kamailioBack(dir, at)
	if strings.HasPrefix(filepath.Base(dir), "new-") {
		first, oracle := newCall(dir, at)
		return []g1.Observation{g1.NewObservation("m07-precondition", nil, pre), ready, first, oracle}, nil
	}
	obs := []g1.Observation{g1.NewObservation("m07-precondition", nil, pre), ready}
	var call runjson.Run
	voids := []string{"no listing after the restart"}
	if _, ok := at["listed"]; ok {
		if err := readJSON(filepath.Join(dir, "call", "run.json"), &call); err != nil {
			return obs, err
		}
		voids = slices.Concat(lostEvidence(call), duringCall(call, at, "kill", "ready", "listed"), byeBefore(call, at["listed"]))
	}
	if len(voids) > 0 {
		for _, kind := range []string{"m07-dialogs-kept", "m07-media-unaffected", "m07-delete-after"} {
			obs = append(obs, g1.NewObservation(kind, nil, voids))
		}
		return obs, nil
	}
	return append(obs, dialogsKept(dir), lossless("m07-media-unaffected", call), deleteAfter(call, at["ready"])), nil
}

// newCall judges m07-new-call and m07-oracle-call of a new-* variant. The
// driver places the oracle call only once Kamailio's Pod is Ready again.
func newCall(dir string, at map[string]time.Time) (first, oracle g1.Observation) {
	var c struct {
		Placed         int
		FirstCompleted *float64
	}
	err := readJSON(filepath.Join(dir, "new-call.json"), &c)
	var fails, voids []string
	switch {
	case err != nil:
		voids = []string{err.Error()}
	case c.Placed == 0:
		voids = []string{"SIPp placed no call"}
	case c.FirstCompleted == nil:
		fails = []string{fmt.Sprintf("none of SIPp's %d calls completed", c.Placed)}
	}
	first = g1.NewObservation("m07-new-call", fails, voids)
	if _, ok := at["ready"]; !ok {
		return first, g1.NewObservation("m07-oracle-call", nil, []string{"no oracle call without a Ready Kamailio"})
	}
	return first, callOK("m07-oracle-call", filepath.Join(dir, "call"))
}

// kamailioBack judges m07-ready from Kamailio's Pods before the kill and
// after the wait, and says why the run does not show a restart in one Pod
// by the signal of its variant, dir's name.
func kamailioBack(dir string, at map[string]time.Time) (pre []string, ready g1.Observation) {
	var before, after corev1.PodList
	var fails, voids []string
	for _, err := range []error{readJSON(filepath.Join(dir, "kamailio-before.json"), &before), readJSON(filepath.Join(dir, "kamailio-after.json"), &after)} {
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	_, seen := at["ready"]
	switch {
	case len(voids) > 0:
	case len(before.Items) != 1 || len(after.Items) != 1 || before.Items[0].UID != after.Items[0].UID:
		pre = []string{"Kamailio did not keep one Pod"}
	case podReady(after.Items[0]) == corev1.ConditionFalse && seen:
		voids = []string{"Kamailio's Pod was Ready again and then not"}
	case podReady(after.Items[0]) == corev1.ConditionFalse:
		fails = []string{"Kamailio's Pod was not Ready again after the kill"}
	case restarts(after.Items[0]) <= restarts(before.Items[0]):
		pre = []string{"Kamailio's containers did not restart"}
	}
	signal := strings.TrimPrefix(filepath.Base(dir), "new-")
	if _, ok := at[signal]; !ok {
		pre = append(pre, "the driver did not send "+signal)
	}
	if !seen {
		voids = append(voids, "the driver did not see Kamailio's Pod Ready again")
	}
	return pre, g1.NewObservation("m07-ready", fails, voids)
}

// podReady is the status of p's Ready condition, empty when it has none.
func podReady(p corev1.Pod) corev1.ConditionStatus {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status
		}
	}
	return ""
}

// dialogsKept judges m07-dialogs-kept from the two listings in dir.
func dialogsKept(dir string) g1.Observation {
	before, err := dialogs(filepath.Join(dir, "dialogs-before.txt"))
	if err == nil && len(before) == 0 {
		err = errors.New("no dialog before the restart")
	}
	if err != nil {
		return g1.NewObservation("m07-dialogs-kept", nil, []string{err.Error()})
	}
	after, err := dialogs(filepath.Join(dir, "dialogs-after.txt"))
	if err != nil {
		return g1.NewObservation("m07-dialogs-kept", nil, []string{err.Error()})
	}
	var lost []string
	for id, dra := range before {
		if got, ok := after[id]; !ok || got != dra {
			lost = append(lost, fmt.Sprintf("%s lost or changed (dra %q, after %q)", id, dra, got))
		}
	}
	slices.Sort(lost)
	return g1.NewObservation("m07-dialogs-kept", lost, nil)
}

// deleteAfter judges m07-delete-after: the relay that answered call got
// a delete after ready.
func deleteAfter(call runjson.Run, ready time.Time) g1.Observation {
	var relay string
	for _, n := range call.NGRequests {
		switch {
		case n.Command == "answer" && relay == "":
			relay = n.Relay
		case n.Command == "delete" && n.Relay == relay && n.At.After(ready):
			return g1.NewObservation("m07-delete-after", nil, nil)
		}
	}
	return g1.NewObservation("m07-delete-after", []string{fmt.Sprintf("%q got no delete of the call after Kamailio was Ready", relay)}, nil)
}

// byeBefore says when call's first BYE did not come after t, or was not
// seen. From then on Kamailio lists the dialog without its variables; the
// relay gets the delete up to a second later.
func byeBefore(call runjson.Run, t time.Time) []string {
	var bye time.Time
	for _, h := range call.CaptureHealth {
		if e := h.Stop.IntervalEnd; e != nil && (bye.IsZero() || e.Before(bye)) {
			bye = *e
		}
	}
	if t.Before(bye) {
		return nil
	}
	return []string{fmt.Sprintf("the second listing at %s is not before the call's BYE at %s", t, bye)}
}

// dialogs reads kamcmd dlg.list in file: each dialog's Call-ID and its
// dra variable, empty when it has none. kamcmd prints an error and exits
// 0. The driver ends the file of a kamcmd that did with "# end".
func dialogs(file string) (map[string]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(string(b), "# end\n") {
		return nil, fmt.Errorf("%s is empty or cut", file)
	}
	out := map[string]string{}
	var id string
	for l := range strings.Lines(string(b)) {
		name, v, _ := strings.Cut(strings.TrimSpace(l), ": ")
		switch name {
		case "error":
			return nil, fmt.Errorf("%s: %s", file, strings.TrimSpace(l))
		case "call-id":
			id, out[v] = v, ""
		case "dra":
			out[id] = v
		}
	}
	return out, nil
}
