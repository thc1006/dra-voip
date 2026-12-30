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
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// handoverCall is the call of x03handover.sh.
var handoverCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 120 * time.Second}

// handover is what x03handover.sh left: a Restart whose voip-controller
// after it is the second one, voip-controller's Pods that ran before it,
// the first leader's Pod after it and its log until it ended, and until when
// the caller's log shows the call up.
type handover struct {
	Restart
	Pods   []corev1.Pod
	Old    *corev1.Pod
	OldLog []byte
	UpTo   time.Time
}

// handoverPrecondition judges x03-precondition: two voip-controllers ran,
// one of them the one that took over, and then the first one was stopped
// until the fence to the second one's term, and went on within the call.
func handoverPrecondition(h handover) g1.Observation {
	var voids []string
	if len(h.Pods) != 2 {
		voids = append(voids, fmt.Sprintf("%d Pods of voip-controller ran before the handover, not two", len(h.Pods)))
	}
	for _, p := range h.After.Controllers {
		if !slices.ContainsFunc(h.Pods, func(b corev1.Pod) bool { return b.UID == p.UID }) {
			voids = append(voids, fmt.Sprintf("voip-controller's Pod %s after the handover did not run before it", p.Name))
		}
	}
	var last time.Time
	for _, m := range []string{"side-by-side", "stop", "fenced", "resume"} {
		at, ok := h.Marks[m]
		if !ok || at.Before(last) {
			voids = append(voids, fmt.Sprintf("no mark %s, or one at %s before %s", m, at, last))
		}
		last = at
	}
	if !last.Before(h.UpTo) {
		voids = append(voids, fmt.Sprintf("ua-a's log shows the call up until %s, not past %s", h.UpTo, last))
	}
	return g1.NewObservation("x03-precondition", nil, voids)
}

// oldLeaderEnded judges x03-old-leader-ended: the first leader's process
// went on and ended, as it had lost the Lease.
func oldLeaderEnded(h handover) g1.Observation {
	var fails, voids []string
	_, resumed := h.Marks["resume"]
	switch {
	case !resumed || h.Old == nil || len(h.Before.Controllers) != 1:
		voids = append(voids, "the first leader did not go on, or its Pod is gone")
	case restarts(*h.Old) == restarts(h.Before.Controllers[0]):
		fails = append(fails, "the first leader's process still ran after the handover")
	case !strings.Contains(string(h.OldLog), "lost the Lease"):
		voids = append(voids, "the first leader's log does not say that it lost the Lease")
	}
	return g1.NewObservation("x03-old-leader-ended", fails, voids)
}

// setsCurrent judges x03-sets-current: each set is at the ControlTerm's
// term, and Kamailio holds its last revision.
func setsCurrent(l LabRestart) g1.Observation {
	const kind = "x03-sets-current"
	if len(l.TermsAfter) != 1 || len(l.Sets) == 0 {
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("%d ControlTerms and %d sets after the handover", len(l.TermsAfter), len(l.Sets))})
	}
	var fails []string
	for _, s := range l.Sets {
		term, want, got := l.TermsAfter[0].Spec.Term, s.Spec, s.Status
		if want.Term != term || got.Term != term || got.Revision != want.Revision || got.ReadBack != "Matched" {
			fails = append(fails, fmt.Sprintf("set %s at term %d: spec has term %d, revision %d; status term %d, revision %d, %s",
				s.Name, term, want.Term, want.Revision, got.Term, got.Revision, got.ReadBack))
		}
	}
	return g1.NewObservation(kind, fails, nil)
}

// uaLogs stands for the pjsua.log of both UAs in handoverFiles.
const uaLogs = "the UAs' logs"

// handoverFiles is x03Files for x03handover.sh.
var handoverFiles = func() map[string]g1.Files {
	files := maps.Clone(x03Files)
	files["x03-precondition"] = g1.Files{Needs: []string{"marks.tsv", "controller-both.json", "controller-after.json", uaLogs}}
	files["x03-old-leader-ended"] = g1.Files{Needs: []string{"marks.tsv", "controller-before.json", "controller-after.json"}, Reads: []string{"controller-old.log"}}
	files["x03-sets-current"] = files["x03-fence-first"]
	files["x03-call-kept"] = g1.Files{Reads: []string{uaLogs}}
	files["m15-heard-throughout"] = g1.Files{}
	return files
}()

// X03Handover judges the run of test/e2e/g3/x03handover.sh in dir.
func X03Handover(dir string) ([]g1.Observation, error) {
	unread := g1.Unread{}
	h := handover{Restart: Restart{Before: readCluster(dir, "before", unread), After: readCluster(dir, "after", unread)}}
	var err error
	h.Marks, err = marks(filepath.Join(dir, "marks.tsv"))
	unread.Note("marks.tsv", err)
	var both corev1.PodList
	unread.Note("controller-both.json", readJSON(filepath.Join(dir, "controller-both.json"), &both))
	h.Pods = slices.DeleteFunc(both.Items, func(p corev1.Pod) bool { return p.Status.Phase != corev1.PodRunning })
	log, err := os.ReadFile(filepath.Join(dir, "controller-after.log"))
	unread.Note("controller-after.log", err)
	h.Log = string(log)
	if h.OldLog, err = os.ReadFile(filepath.Join(dir, "controller-old.log")); err == nil {
		err = g1.LogCut(h.OldLog)
	}
	unread.Note("controller-old.log", err)
	if b := h.Before.Controllers; len(b) == 1 {
		h.After.Controllers = slices.DeleteFunc(h.After.Controllers, func(c corev1.Pod) bool {
			if c.UID != b[0].UID {
				return false
			}
			h.Old = &c
			return true
		})
	}
	if c := h.After.Controllers; len(c) == 1 && c[0].Spec.NodeName != "" {
		// Without it ControllerWorks blames no Pod that is not Ready.
		h.Return, _ = readReturn(dir, c[0].Spec.NodeName, true)
	}
	l := readLabRestart(dir, unread)

	call := filepath.Join(dir, "handover", "call")
	caller, aerr := os.ReadFile(filepath.Join(call, "ua-a", "out", "pjsua.log"))
	callee, berr := os.ReadFile(filepath.Join(call, "ua-b", "out", "pjsua.log"))
	sides, err := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	unread.Note(uaLogs, errors.Join(aerr, berr, err))
	resumed := h.Marks["resume"]
	h.UpTo = g2.UpUntil(caller, resumed, sides.CallID)
	kept := g1.Observation{Kind: "x03-call-kept", Result: "holds"}
	if err := g2.Dropped(caller, callee, resumed); err != nil {
		kept = g1.NewObservation(kept.Kind, []string{err.Error()}, nil)
	}
	// Throughout takes only the UAs' tones from the topology.
	heard, _ := g2.Throughout(call, topology.G0a(), handoverCall)

	obs := unread.Judge(handoverFiles, handoverPrecondition(h), kept, heard, oldLeaderEnded(h), ControllerWorks(h.Restart), RelaysKept(h.Restart),
		BlocksKept(h.Restart), TermRaised(l, h.Restart), FenceFirst(l), setsCurrent(l), KamailioKept(l))
	obs[0] = besideFail(obs[0], "x03-restart", obs[1:])
	return obs, nil
}
