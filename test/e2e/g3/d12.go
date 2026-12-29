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
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Refused is what D12's run saw: relay-x's Pod and claim once the Pod was
// bound, before its first Prepare; the event record of dra-voip-node on
// its node, and why it is not whole, if so; and each version of the
// namespace's Pods that a watch saw from before kubelet was thawed to the
// end of the window (Whole when it ran throughout).
type Refused struct {
	Pod    corev1.Pod
	Claim  resourceapi.ResourceClaim
	Record []events.Event
	Lost   string
	Pods   []corev1.Pod
	Whole  bool
}

// prepareResult is the data of a prepare-result event.
type prepareResult struct {
	Claim, CDIID, Error string
}

// results returns the prepare-result events of r's claim, in order.
func (r Refused) results() []prepareResult {
	var out []prepareResult
	for _, e := range r.Record {
		var p prepareResult
		if e.Kind == "prepare-result" && json.Unmarshal(e.Data, &p) == nil && p.Claim == string(r.Claim.UID) {
			out = append(out, p)
		}
	}
	return out
}

// revoked reports whether an Unprepare of r's claim succeeded before its
// first Prepare was answered.
func (r Refused) revoked() bool {
	for _, e := range r.Record {
		var d struct{ Claim, Error string }
		if json.Unmarshal(e.Data, &d) != nil || d.Claim != string(r.Claim.UID) {
			continue
		}
		switch e.Kind {
		case "unprepare-result":
			if d.Error == "" {
				return true
			}
		case "prepare-result":
			return false
		}
	}
	return false
}

// unrefused says why r's record does not show that the first Prepare of its
// claim came after an Unprepare and got ClaimRevoked, or "" when it does or
// when a Prepare after the Unprepare gave a CDI ID.
func (r Refused) unrefused() string {
	res := r.results()
	switch {
	case !r.revoked():
		return "no Unprepare of claim " + string(r.Claim.UID) + " succeeded before its first Prepare"
	case len(res) == 0:
		return "no Prepare of claim " + string(r.Claim.UID)
	case slices.ContainsFunc(res, func(p prepareResult) bool { return p.CDIID != "" }):
		return ""
	case !strings.HasPrefix(res[0].Error, "ClaimRevoked:"):
		return fmt.Sprintf("the first Prepare got %q, not ClaimRevoked", res[0].Error)
	}
	return ""
}

// D12Precondition judges d12-precondition: the Pod was bound with its
// claim allocated, an Unprepare of the claim succeeded, and then a Prepare
// was answered, the first with ClaimRevoked. A CDI ID from any Prepare is
// for SafeRefusal to fail, whatever the first got.
func D12Precondition(r Refused) g1.Observation {
	var voids []string
	if r.Pod.Spec.NodeName == "" || r.Claim.Status.Allocation == nil {
		voids = append(voids, fmt.Sprintf("relay-x on node %q, its claim allocated %t", r.Pod.Spec.NodeName, r.Claim.Status.Allocation != nil))
	}
	if why := r.unrefused(); why != "" {
		voids = append(voids, why)
	}
	return g1.NewObservation("d12-precondition", nil, voids)
}

// SafeRefusal judges d12-safe-refusal: no Prepare of the claim gave a CDI
// ID, and relay-x's container never ran. A record that is not whole may
// lack such a Prepare.
func SafeRefusal(r Refused) g1.Observation {
	var fails []string
	for _, p := range r.results() {
		if p.CDIID != "" {
			fails = append(fails, "a Prepare of the revoked claim gave "+p.CDIID)
		}
	}
	for _, p := range r.Pods {
		for _, s := range p.Status.ContainerStatuses {
			if p.UID == r.Pod.UID && (s.State.Running != nil || s.State.Terminated != nil) {
				fails = append(fails, fmt.Sprintf("container %s of relay-x ran at resourceVersion %s", s.Name, p.ResourceVersion))
			}
		}
	}
	var voids []string
	if !r.Whole {
		voids = append(voids, "the watch of the Pods did not run throughout")
	}
	if r.Lost != "" {
		voids = append(voids, "the event record is not whole: "+r.Lost)
	}
	return g1.NewObservation("d12-safe-refusal", fails, voids)
}

// Replaced judges d12-bounded-abort and d12-alternative: within the
// window relay-x ended or was deleted and a relay Pod with another claim
// was made, and a Pod with another claim was Ready. A watch that did not
// run throughout may have missed them.
func Replaced(r Refused) []g1.Observation {
	ended, made, ready := false, "", ""
	for _, p := range r.Pods {
		if p.UID == r.Pod.UID {
			ended = ended || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodFailed
			continue
		}
		other := false
		for _, s := range p.Status.ResourceClaimStatuses {
			other = other || s.ResourceClaimName != nil && *s.ResourceClaimName != r.Claim.Name
		}
		if !other {
			continue
		}
		made = p.Name
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				ready = p.Name
			}
		}
	}
	if !r.Whole {
		voids := []string{"the watch of the Pods did not run throughout"}
		return []g1.Observation{g1.NewObservation("d12-bounded-abort", nil, voids), g1.NewObservation("d12-alternative", nil, voids)}
	}
	var abort, alt []string
	if !ended {
		abort = append(abort, "relay-x was neither deleted nor failed in the window")
	}
	if made == "" {
		abort = append(abort, "no relay Pod with a new claim was made in the window")
	}
	if ready == "" {
		alt = append(alt, "no other relay Pod was Ready in the window")
	}
	return []g1.Observation{g1.NewObservation("d12-bounded-abort", abort, nil), g1.NewObservation("d12-alternative", alt, nil)}
}

// newClaims names the claims of the Pods of pods, relay-x left out, that
// are Ready.
func (r Refused) newClaims(pods []corev1.Pod) []string {
	var names []string
	for _, p := range pods {
		if p.UID == r.Pod.UID || podReady(p) != corev1.ConditionTrue {
			continue
		}
		for _, s := range p.Status.ResourceClaimStatuses {
			if s.ResourceClaimName != nil {
				names = append(names, *s.ResourceClaimName)
			}
		}
	}
	return names
}

// noCandidate checks relay.exit by what d12lab.sh read next: fails when no
// Ready relay but relay-x has a set that is a candidate as candidate in
// hack/lab/lib.sh has it, voids when one has or the files cannot tell. A
// set of the refused claim is a fail beside either.
func noCandidate(r Refused, dir string) (fails, voids []string) {
	var pods corev1.PodList
	var claims resourceapi.ResourceClaimList
	var sets v1alpha1.SetAuthorityList
	perr := readList(filepath.Join(dir, "relay-pods.json"), &pods)
	cerr := readList(filepath.Join(dir, "relay-claims.json"), &claims)
	serr := readList(filepath.Join(dir, "relay-setauthorities.json"), &sets)
	fails = refusedSets(dir, r)
	ready := r.newClaims(pods.Items)
	candidates := map[string]bool{}
	for _, s := range sets.Items {
		if s.Spec.Candidate && s.Status.Revision >= s.Spec.Revision && s.Status.ReadBack == "Matched" {
			candidates[s.Spec.ClaimUID] = true
		}
	}
	switch err := errors.Join(perr, cerr, serr); {
	case perr == nil && len(ready) == 0:
		return append(fails, "no relay with a new claim was Ready"), nil
	case serr == nil && len(candidates) == 0:
		return append(fails, "no set was a candidate"), nil
	case err != nil:
		return fails, []string{err.Error()}
	}
	for _, name := range ready {
		i := slices.IndexFunc(claims.Items, func(c resourceapi.ResourceClaim) bool { return c.Name == name })
		if i < 0 {
			voids = append(voids, fmt.Sprintf("relay-claims.json has no claim %q of a Ready relay", name))
		} else if candidates[string(claims.Items[i].UID)] {
			voids = append(voids, fmt.Sprintf("the relay of claim %q was a candidate, but relay.exit says none was", name))
		}
	}
	if len(voids) == 0 {
		fails = append(fails, "no relay with a new claim became a candidate")
	}
	return fails, voids
}

// servedSet returns the set that call-setauthorities.json in dir has under
// the UID of the claim called name, and says why there is none or why it was
// not the only candidate.
func servedSet(dir, name string) (set int, voids []string) {
	var claims resourceapi.ResourceClaimList
	var sets v1alpha1.SetAuthorityList
	for f, v := range map[string]any{"claims-after.json": &claims, "call-setauthorities.json": &sets} {
		if err := readJSON(filepath.Join(dir, f), v); err != nil {
			voids = append(voids, err.Error())
		}
	}
	uid := ""
	for _, c := range claims.Items {
		if c.Name == name {
			uid = string(c.UID)
		}
	}
	candidates := 0
	for _, s := range sets.Items {
		if s.Spec.Candidate {
			candidates++
		}
		if uid != "" && s.Spec.ClaimUID == uid && s.Spec.Candidate {
			set = int(s.Spec.SetID)
		}
	}
	if set == 0 {
		voids = append(voids, fmt.Sprintf("no candidate set has claim %q, UID %q, of the new relay", name, uid))
	}
	if candidates != 1 {
		voids = append(voids, fmt.Sprintf("%d sets were candidates after the call, not 1", candidates))
	}
	return set, voids
}

// refusedSets returns a fail for each set that the SetAuthorities read after
// the call, or without one beside relay.exit, have with the refused claim.
func refusedSets(dir string, r Refused) []string {
	if r.Claim.UID == "" {
		return nil
	}
	var fails []string
	for _, name := range []string{"call-setauthorities.json", "relay-setauthorities.json"} {
		var sets v1alpha1.SetAuthorityList
		if readJSON(filepath.Join(dir, name), &sets) != nil {
			continue
		}
		for _, s := range sets.Items {
			if s.Spec.ClaimUID == string(r.Claim.UID) {
				fails = append(fails, fmt.Sprintf("set %d has the refused claim", s.Spec.SetID))
			}
		}
	}
	return fails
}

// callSet returns the set that Kamailio sent the call in dir's directory
// name to.
func callSet(dir, name string) (int, error) {
	var top topology.Topology
	if err := readJSON(filepath.Join(dir, name, "topology.json"), &top); err != nil {
		return 0, err
	}
	set := top.Sets[g2.PathCall.Caller]
	if set == 0 {
		return 0, errors.New("topology.json has no set of the call")
	}
	return set, nil
}

// NewRelayCall judges what d12lab.sh left in dir of the call after the
// window: d12-served, the call went to the set of the relay that took
// relay-x's place, and d12-call, the call passes M01's oracle and lost
// nothing. voids are why install.txt cannot be read.
func NewRelayCall(r Refused, dir string, voids []string) []g1.Observation {
	if _, err := os.Stat(filepath.Join(dir, "relay.exit")); err == nil {
		fails, why := noCandidate(r, dir)
		return []g1.Observation{g1.NewObservation("d12-served", fails, append(voids, why...))}
	}
	name := ""
	if names := r.newClaims(r.Pods); len(names) > 0 {
		name = names[len(names)-1]
	}
	fails := refusedSets(dir, r)
	set, why := servedSet(dir, name)
	voids = append(voids, why...)
	if to, err := callSet(dir, "call"); err != nil {
		voids = append(voids, err.Error())
	} else if set != 0 && to != set {
		why := fmt.Sprintf("the call went to set %d, not to set %d of the new relay", to, set)
		if r.Whole {
			fails = append(fails, why)
		} else { // a later relay may have been Ready
			voids = append(voids, why+", in a watch that is not whole")
		}
	}
	at, merr := marks(filepath.Join(dir, "marks.tsv"))
	var call runjson.Run
	cerr := readJSON(filepath.Join(dir, "call", "run.json"), &call)
	end, ok := at["window-end"]
	switch {
	case merr != nil:
		voids = append(voids, merr.Error())
	case !ok:
		voids = append(voids, "marks.tsv has no end of the window")
	case cerr == nil && call.Start.Before(end):
		voids = append(voids, fmt.Sprintf("the call of run.json began at %s, before the window's end at %s", call.Start, end))
	}
	served := g1.NewObservation("d12-served", fails, voids)
	call, fails, voids = judgeM01(filepath.Join(dir, "call"))
	lost, unknown := lostPackets(call)
	if why := lossUnknown(call); why != nil {
		lost, unknown = nil, slices.Concat(unknown, lost, why)
	}
	return []g1.Observation{served, g1.NewObservation("d12-call", append(fails, lost...), append(voids, unknown...))}
}

// lossUnknown says why call's loss counts cannot be used: they come from
// the bridge's capture alone, and it is not whole.
func lossUnknown(call runjson.Run) []string {
	i := slices.IndexFunc(call.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == "bridge" })
	if i < 0 {
		return []string{"the call has no capture of the bridge"}
	}
	if h := call.CaptureHealth[i]; !h.Ready.OK || !h.Stop.OK || !h.Drops.OK {
		return []string{"the capture of the bridge is not whole"}
	}
	return nil
}

// callDue reports whether the run in dir had to call: hack/lab/g3.sh
// installed the G2 path for it, or it left a file of the call. voids says
// why its install.txt cannot be read; a kind run has none.
func callDue(dir string) (due bool, voids []string) {
	b, err := os.ReadFile(filepath.Join(dir, "install.txt"))
	switch {
	case err == nil && !bytes.HasSuffix(b, []byte("\n")):
		voids = []string{"install.txt is empty or cut"}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		voids = []string{err.Error()}
	}
	due = slices.Contains(strings.Fields(string(b)), "g2")
	for _, name := range []string{"relay.exit", "relay-setauthorities.json", "call.exit", "call-setauthorities.json", "call"} {
		_, err := os.Stat(filepath.Join(dir, name))
		due = due || err == nil
	}
	return due || len(voids) > 0, voids
}

// d12Files are the files that each observation of D12 is judged from.
var d12Files = map[string]g1.Files{
	"d12-precondition":  {Needs: []string{"pod-before.json", "claim-before.json", "node-after.log"}},
	"d12-safe-refusal":  {Reads: []string{"pod-before.json", "claim-before.json", "node-after.log", "pods-watch.json"}},
	"d12-bounded-abort": {Needs: []string{"pod-before.json", "claim-before.json", "pods-watch.json"}},
	"d12-alternative":   {Needs: []string{"pod-before.json", "claim-before.json", "pods-watch.json"}},
	"d12-served":        {Reads: []string{"pod-before.json", "claim-before.json", "pods-watch.json"}},
	"d12-call":          {},
}

// beforeMark says why log may end before the window did, or "": it must have
// the lines of the file mark, the last ones of dra-voip-node's log after the
// window, read before log was.
func beforeMark(mark string, log []byte) string {
	b, err := os.ReadFile(mark)
	if err != nil {
		return err.Error()
	}
	last := strings.TrimSpace(string(b))
	if last == "" {
		return "node-mark.txt is empty"
	}
	lines := strings.Split(string(log), "\n")
	for l := range strings.Lines(last) {
		if l = strings.TrimSuffix(l, "\n"); !slices.Contains(lines, l) {
			return fmt.Sprintf("node-after.log does not have the line %q of node-mark.txt", l)
		}
	}
	return ""
}

// D12 judges the run of test/e2e/g3/d12.sh or d12lab.sh in dir; that of
// d12lab.sh also by its call.
func D12(dir string) ([]g1.Observation, error) {
	var r Refused
	unread := g1.Unread{}
	unread.Note("pod-before.json", readJSON(filepath.Join(dir, "pod-before.json"), &r.Pod))
	unread.Note("claim-before.json", readJSON(filepath.Join(dir, "claim-before.json"), &r.Claim))
	log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
	if err == nil {
		r.Record, err = g1.ReadEvents(bytes.NewReader(log))
		_, r.Lost = g1.Whole(r.Record)
		r.Lost = cmp.Or(r.Lost, beforeMark(filepath.Join(dir, "node-mark.txt"), log))
	}
	unread.Note("node-after.log", err)
	r.Pods, err = g1.Watched[corev1.Pod](filepath.Join(dir, "pods-watch.json"))
	unread.Note("pods-watch.json", err)
	_, werr := os.Stat(filepath.Join(dir, "watch-whole"))
	r.Whole = err == nil && werr == nil
	obs := append([]g1.Observation{D12Precondition(r), SafeRefusal(r)}, Replaced(r)...)
	if due, voids := callDue(dir); due {
		obs = append(obs, NewRelayCall(r, dir, voids)...)
	}
	obs = unread.Judge(d12Files, obs...)
	// What a revoked claim was given fails the run, whatever else is missing.
	if r.revoked() {
		given := []g1.Observation{obs[1]}
		if len(refusedSets(dir, r)) > 0 {
			given = append(given, obs[4]) // d12-served
		}
		obs[0] = besideFail(obs[0], "d12-setup", given)
	}
	return obs, nil
}
