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
// database, a dialog was listed before the kill, and a Pod that is Ready
// has restarted containers, by the variant's signal. m07-ready holds when
// the Pod was Ready again in time. m07-dialogs-kept holds when each
// dialog is listed after the restart with the same dra variable, which
// starts with its set, Claim UID and epoch; it is void when that listing
// did not come before the call's BYE.
func M07(dir string) ([]g1.Observation, error) {
	at, err := marks(filepath.Join(dir, "marks.tsv"))
	if err != nil {
		return nil, err
	}
	pre, ready, err := kamailioBack(dir, at)
	if err != nil {
		return nil, err
	}
	before, err := dialogs(filepath.Join(dir, "dialogs-before.txt"))
	if err != nil {
		return nil, err
	}
	if len(before) == 0 {
		pre = append(pre, "no dialog before the restart")
	}
	kept, err := dialogsKept(dir, before, at)
	return []g1.Observation{g1.NewObservation("m07-precondition", nil, pre), ready, kept}, err
}

// kamailioBack judges m07-ready from Kamailio's Pods before the kill and
// after the wait, and says why the run does not show a restart in one Pod
// by the signal of its variant, dir's name.
func kamailioBack(dir string, at map[string]time.Time) (pre []string, ready g1.Observation, err error) {
	var before, after corev1.PodList
	if err := errors.Join(readJSON(filepath.Join(dir, "kamailio-before.json"), &before), readJSON(filepath.Join(dir, "kamailio-after.json"), &after)); err != nil {
		return nil, ready, err
	}
	var fails, voids []string
	_, seen := at["ready"]
	switch {
	case len(before.Items) != 1 || len(after.Items) != 1 || before.Items[0].UID != after.Items[0].UID:
		pre = []string{"Kamailio did not keep one Pod"}
	case podReady(after.Items[0]) == corev1.ConditionFalse && seen:
		voids = []string{"Kamailio's Pod was Ready again and then not"}
	case podReady(after.Items[0]) == corev1.ConditionFalse:
		fails = []string{"Kamailio's Pod was not Ready again after the kill"}
	case restarts(after.Items[0]) <= restarts(before.Items[0]):
		pre = []string{"Kamailio's containers did not restart"}
	}
	signal := filepath.Base(dir)
	if _, ok := at[signal]; !ok {
		pre = append(pre, "the driver did not send "+signal)
	}
	if !seen {
		voids = []string{"the driver did not see Kamailio's Pod Ready again"}
	}
	return pre, g1.NewObservation("m07-ready", fails, voids), nil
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

// dialogsKept judges m07-dialogs-kept. A dialog also goes with its call,
// so the listing must be over, by at, before the call's BYE.
func dialogsKept(dir string, before map[string]string, at map[string]time.Time) (g1.Observation, error) {
	const kind = "m07-dialogs-kept"
	if _, ok := at["listed"]; !ok {
		return g1.NewObservation(kind, nil, []string{"no listing after the restart"}), nil
	}
	var call runjson.Run
	if err := readJSON(filepath.Join(dir, "call", "run.json"), &call); err != nil {
		return g1.Observation{}, err
	}
	if voids := append(duringCall(call, at, "listed"), byeBefore(call, at["listed"])...); len(voids) > 0 {
		return g1.NewObservation(kind, nil, voids), nil
	}
	after, err := dialogs(filepath.Join(dir, "dialogs-after.txt"))
	if err != nil {
		return g1.Observation{}, err
	}
	var lost []string
	for id, dra := range before {
		if got, ok := after[id]; !ok || got != dra {
			lost = append(lost, fmt.Sprintf("%s lost or changed (dra %q, after %q)", id, dra, got))
		}
	}
	slices.Sort(lost)
	return g1.NewObservation(kind, lost, nil), nil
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
// dra variable, empty when it has none. kamcmd prints an error and exits 0.
func dialogs(file string) (map[string]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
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
