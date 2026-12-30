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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	statedb "github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// upgradeSteps are upgrade.sh's steps in order, and whether each leaves
// HEAD's build running rather than the base's.
var upgradeSteps = []struct {
	name string
	head bool
}{{"upgrade", true}, {"rollback", false}, {"upgrade-2", true}}

// Upgrade is what upgrade.sh's run saw: the dra-voip-node and
// voip-controller images of the base and of HEAD, the highest state schema
// the base reads and the one HEAD writes, the script's marks and the
// cluster before the first step. Calls, Failed and After hold each step's
// call, why its helm failed if it did, and the cluster after it, by the
// step's name. Unread are the files that could not be read.
type Upgrade struct {
	Base, Head [2]string
	Schemas    [2]uint32
	Marks      map[string]time.Time
	Before     Cluster
	Calls      map[string]runjson.Run
	Failed     map[string]string
	After      map[string]Cluster
	Unread     g1.Unread
}

// missing says why kinds of files of the cluster after step could not be
// read.
func (u Upgrade) missing(step string, kinds ...string) []string {
	var why []string
	for _, k := range kinds {
		name := k + "-" + step + ".json"
		if err := u.Unread[name]; err != nil {
			why = append(why, fmt.Sprintf("%s: %v", name, err))
		}
	}
	return why
}

// UpgradePrecondition judges upgrade-precondition: each step ran during
// its call, and dra-voip-node and voip-controller ran the base's images
// before the first step and after the rollback, and HEAD's after each
// upgrade. It fails when a step's helm failed, or passed and left other
// images. A rollback past HEAD's schema needs only to start during its call.
// How many Pods run after a step is UpgradePodsRunning's to judge.
func UpgradePrecondition(u Upgrade) g1.Observation {
	var fails, voids []string
	for _, s := range upgradeSteps {
		if why := u.Failed[s.name]; why != "" && !u.pastSchema(s.name) {
			fails = append(fails, fmt.Sprintf("helm of the %s failed: %s", s.name, why))
		}
	}
	for i, name := range []string{"dra-voip-node", "voip-controller"} {
		if u.Base[i] == u.Head[i] {
			voids = append(voids, fmt.Sprintf("the base's %s image %s is HEAD's", name, u.Base[i]))
		}
	}
	voids = append(voids, u.Before.runs("before the first step", u.Base)...)
	if n, c := len(appPods(u.Before, "dra-voip-node")), len(appPods(u.Before, "voip-controller")); n == 0 || c != 1 {
		voids = append(voids, fmt.Sprintf("before the first step, %d dra-voip-node and %d voip-controller Pods", n, c))
	}
	for _, s := range upgradeSteps {
		// helm waits for a refusing DaemonSet until its timeout.
		if u.pastSchema(s.name) {
			voids = append(voids, duringCall(u.Calls[s.name], u.Marks, s.name)...)
			continue
		}
		voids = append(voids, duringCall(u.Calls[s.name], u.Marks, s.name, s.name+"-done")...)
		want := u.Base
		if s.head {
			want = u.Head
		}
		voids = append(voids, u.missing(s.name, "relays")...)
		fails = append(fails, u.After[s.name].runs("after the "+s.name, want)...)
	}
	return g1.NewObservation("upgrade-precondition", fails, voids)
}

// pastSchema reports whether step is a rollback to a base that does not
// read the state schema HEAD writes, whose dra-voip-node refuses the state
// database, as docs/operations.md says. Without the schemas it can be one.
func (u Upgrade) pastSchema(step string) bool {
	return step == "rollback" && (u.Schemas[1] > u.Schemas[0] || u.Unread["schemas.txt"] != nil)
}

// runs says why c's Pods of dra-voip-node and voip-controller do not run
// images, theirs in that order.
func (c Cluster) runs(when string, images [2]string) []string {
	var why []string
	want := map[string]string{"dra-voip-node": images[0], "voip-controller": images[1]}
	for _, p := range c.Relays {
		name := p.Labels["app.kubernetes.io/name"]
		if want[name] == "" {
			continue
		}
		for _, ct := range p.Spec.Containers {
			if ct.Image != want[name] {
				why = append(why, fmt.Sprintf("%s, %s runs %s, not %s", when, p.Name, ct.Image, want[name]))
			}
		}
	}
	return why
}

// UpgradeRelaysKept judges upgrade-relays-kept: after each step the relay
// Pods and relay ledgers are those before the first step, so no relay Pod
// was made again, and relay-3, where the run has one, is still on no node.
func UpgradeRelaysKept(u Upgrade) g1.Observation {
	var fails, voids []string
	_, waits := u.Before.relays()["voip-ns1/relay-3"]
	for _, s := range upgradeSteps {
		voids = append(voids, u.missing(s.name, "relays", "ledgers")...)
		f, v := relaysKept(u.Before, u.After[s.name], "the steps up to the "+s.name, waits)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	return g1.NewObservation("upgrade-relays-kept", fails, voids)
}

// UpgradeBlocksKept judges upgrade-blocks-kept: after each step the
// claims' allocations are those before the first step, and so are the
// RelayEpochs, the devices' taints and the BlockQuarantines, except after a
// rollback past HEAD's schema. No device is allocated to two claims. It is
// void without two allocated claims before the first step to compare.
func UpgradeBlocksKept(u Upgrade) g1.Observation {
	fails := doubled("before the first step", u.Before.Claims)
	var voids []string
	before := allocations(u.Before.Claims)
	if len(before) < 2 {
		voids = append(voids, fmt.Sprintf("%d allocated claims before the first step, not 2 or more", len(before)))
	}
	for _, s := range upgradeSteps {
		voids = append(voids, u.missing(s.name, "relayepochs", "resourceslices", "blockquarantines", "resourceclaims")...)
		if !u.pastSchema(s.name) {
			f, v := blocksKept(u.Before, u.After[s.name], "the steps up to the "+s.name)
			fails, voids = append(fails, f...), append(voids, v...)
		}
		fails = append(fails, doubled("after the "+s.name, u.After[s.name].Claims)...)
		if after := allocations(u.After[s.name].Claims); bothRead(u.Before, u.After[s.name], "resourceclaims") && !maps.Equal(before, after) {
			fails = append(fails, fmt.Sprintf("claims allocated %v before the first step, %v after the %s", before, after, s.name))
		}
	}
	return g1.NewObservation("upgrade-blocks-kept", fails, voids)
}

// allocations returns the devices of each allocated claim, by namespace
// and name.
func allocations(claims []resourceapi.ResourceClaim) map[string]string {
	out := map[string]string{}
	for _, c := range claims {
		if c.Status.Allocation == nil {
			continue
		}
		var devices []string
		for _, r := range c.Status.Allocation.Devices.Results {
			devices = append(devices, r.Driver+"/"+r.Pool+"/"+r.Device)
		}
		out[c.Namespace+"/"+c.Name] = strings.Join(devices, ",")
	}
	return out
}

// doubled says which devices more than one of claims holds.
func doubled(when string, claims []resourceapi.ResourceClaim) []string {
	held := map[string][]string{}
	for _, c := range claims {
		if c.Status.Allocation == nil {
			continue
		}
		for _, r := range c.Status.Allocation.Devices.Results {
			d := r.Driver + "/" + r.Pool + "/" + r.Device
			held[d] = append(held[d], c.Namespace+"/"+c.Name)
		}
	}
	var why []string
	for _, d := range slices.Sorted(maps.Keys(held)) {
		if len(held[d]) > 1 {
			why = append(why, fmt.Sprintf("%s, device %s is allocated to the claims %v", when, d, held[d]))
		}
	}
	return why
}

// UpgradePodsRunning judges upgrade-pods-running: after each step a
// dra-voip-node container runs on as many nodes as before the first step
// and one voip-controller container runs, and none has ended, as a
// dra-voip-node that refused its state database or a crashing
// voip-controller would have. After a rollback past HEAD's schema only
// voip-controller is judged.
func UpgradePodsRunning(u Upgrade) g1.Observation {
	var fails, voids []string
	n := len(appPods(u.Before, "dra-voip-node"))
	if n == 0 {
		voids = append(voids, "no dra-voip-node Pod before the first step")
	}
	for _, s := range upgradeSteps {
		if why := u.missing(s.name, "relays"); why != nil {
			voids = append(voids, why...)
			continue
		}
		nodes, controllers := appPods(u.After[s.name], "dra-voip-node"), appPods(u.After[s.name], "voip-controller")
		if u.pastSchema(s.name) {
			nodes = nil
		} else if n > 0 && len(nodes) != n {
			fails = append(fails, fmt.Sprintf("after the %s, %d dra-voip-node Pods, not %d", s.name, len(nodes), n))
		}
		if len(controllers) != 1 {
			fails = append(fails, fmt.Sprintf("after the %s, %d voip-controller Pods, not 1", s.name, len(controllers)))
		}
		for _, p := range append(nodes, controllers...) {
			if len(p.Status.ContainerStatuses) == 0 {
				fails = append(fails, fmt.Sprintf("after the %s, %s on %s has not started", s.name, p.Name, p.Spec.NodeName))
			}
			for _, cs := range p.Status.ContainerStatuses {
				if cs.State.Running == nil || cs.RestartCount > 0 {
					fails = append(fails, fmt.Sprintf("after the %s, %s on %s: state %+v, %d restarts, last %+v",
						s.name, p.Name, p.Spec.NodeName, cs.State, cs.RestartCount, cs.LastTerminationState))
				}
			}
		}
	}
	return g1.NewObservation("upgrade-pods-running", fails, voids)
}

// appPods returns c's Pods of the chart's app name.
func appPods(c Cluster, name string) []corev1.Pod {
	var out []corev1.Pod
	for _, p := range c.Relays {
		if p.Labels["app.kubernetes.io/name"] == name {
			out = append(out, p)
		}
	}
	return out
}

// UpgradeAbortedKept judges upgrade-aborted-kept: after each step, the
// Relay relay-2 of voip-ns2, whose first Pod voip-controller aborted,
// keeps the aborted Pod UIDs and the Pod UID of its status. It fails
// without both before the first step: voip-controller lists the aborted
// Pod before it makes relay-2.2, and writes relay-2.2's UID once that Pod
// exists, and relay-2.2 is Ready by then. That voids a run which neither a
// mark nor a Relay read after the upgrade shows to have got to that step.
func UpgradeAbortedKept(u Upgrade) g1.Observation {
	var fails, voids []string
	before := abortedRelay(u.Before.Objects).Status
	if !u.Before.Unread["relayobjects"] && (len(before.AbortedPodUIDs) == 0 || before.PodUID == "") {
		why := fmt.Sprintf("relay-2 before the first step: aborted %q, Pod UID %q, want both", before.AbortedPodUIDs, before.PodUID)
		if _, marked := u.Marks["upgrade"]; marked || !u.After["upgrade"].Unread["relayobjects"] {
			fails = append(fails, why)
		} else {
			voids = append(voids, why)
		}
	}
	for _, s := range upgradeSteps {
		voids = append(voids, u.missing(s.name, "relayobjects")...)
		if !bothRead(u.Before, u.After[s.name], "relayobjects") {
			continue
		}
		after := abortedRelay(u.After[s.name].Objects).Status
		if after.PodUID != before.PodUID || !slices.Equal(after.AbortedPodUIDs, before.AbortedPodUIDs) {
			fails = append(fails, fmt.Sprintf("relay-2: aborted %q, Pod UID %q before the first step, %q and %q after the %s",
				before.AbortedPodUIDs, before.PodUID, after.AbortedPodUIDs, after.PodUID, s.name))
		}
	}
	return g1.NewObservation("upgrade-aborted-kept", fails, voids)
}

// Stop is a run that upgrade.sh ended at a relay, before the first step.
type Stop struct {
	At     string // stopped.txt: the Relay and what it lacked
	Pods   []corev1.Pod
	Relays []v1alpha1.Relay
	// Nodes are from before kubelet was frozen, if the run ended while it
	// was, and NodesThen from when the run ended.
	Nodes, NodesThen []corev1.Node
	Loaded           []string // the images that upgrade.sh loaded
	Unread           []string // the errors of files of the above
}

// UpgradeSetup judges upgrade-setup of s. The base's build is at fault, and
// the observation fails, unless a file could not be read or the state shows
// another cause, which voids it: the Relay was not made, or one of
// g1.OtherCauses. relay-2's node, whose kubelet the run freezes, counts as
// it was before the freeze, unless a Pod of the Relay has no node. It is void
// too when relay-2's first Pod was prepared, as the run means it to be
// refused; UpgradeFirstRefused judges what the base did then.
func UpgradeSetup(s Stop) g1.Observation {
	voids := slices.Concat(s.Unread, g1.OtherCauses(s.Pods, s.Nodes, s.Loaded))
	relay, _, whole := strings.Cut(s.At, ": ")
	whole = whole && strings.HasSuffix(s.At, "\n")
	ns, name, _ := strings.Cut(relay, "/")
	if !whole {
		voids = append(voids, fmt.Sprintf("stopped.txt is empty or cut: %q", s.At))
	} else if s.Relays != nil && !slices.ContainsFunc(s.Relays, func(r v1alpha1.Relay) bool { return r.Namespace == ns && r.Name == name }) {
		voids = append(voids, "the Relay "+relay+" was not made")
	}
	at := strings.TrimSpace(s.At)
	state := at
	frozen := abortedRelay(s.Relays).Spec.NodeNames
	for _, p := range s.Pods {
		if p.Namespace == "voip-ns2" && p.Name == "relay-2" && prepared(p) {
			voids = append(voids, "relay-2's first Pod was prepared")
		}
		if p.Namespace != ns || p.Name != name && !strings.HasPrefix(p.Name, name+".") {
			continue
		}
		state += "; " + g1.PodState(p)
		if p.Spec.NodeName == "" {
			frozen = nil
		}
	}
	then := slices.DeleteFunc(slices.Clone(s.NodesThen), func(n corev1.Node) bool { return slices.Contains(frozen, n.Name) })
	for _, why := range g1.OtherCauses(nil, then, nil) {
		if !slices.Contains(voids, why) {
			voids = append(voids, why)
		}
	}
	if whole && state == at {
		state += "; neither " + name + " nor " + name + ".2 is there"
	}
	if len(voids) > 0 {
		return g1.NewObservation("upgrade-setup", nil, append(voids, state))
	}
	return g1.NewObservation("upgrade-setup", []string{state}, nil)
}

// UpgradeFirstRefused judges upgrade-first-refused: no Prepare of relay-2's
// first claim gave a device after an Unprepare of the claim succeeded, and
// the first Prepare got ClaimRevoked. r has the claim and the event record of
// the base's dra-voip-node on its node.
func UpgradeFirstRefused(r Refused) g1.Observation {
	var fails, voids []string
	for _, id := range r.given() {
		fails = append(fails, "a Prepare of relay-2's first claim gave "+id+" after its Unprepare")
	}
	if why := r.unrefused(); why != "" {
		voids = append(voids, why)
	}
	if r.Lost != "" {
		voids = append(voids, "the event record is not whole: "+r.Lost)
	}
	return g1.NewObservation("upgrade-first-refused", fails, voids)
}

// given returns the CDI IDs that Prepares of r's claim gave after an
// Unprepare of it succeeded.
func (r Refused) given() []string {
	var ids []string
	unprepared := false
	for _, e := range r.Record {
		var d prepareResult
		if json.Unmarshal(e.Data, &d) != nil || d.Claim != string(r.Claim.UID) {
			continue
		}
		if e.Kind == "unprepare-result" && d.Error == "" {
			unprepared = true
		}
		if e.Kind == "prepare-result" && unprepared && d.CDIID != "" {
			ids = append(ids, d.CDIID)
		}
	}
	return ids
}

// endsEarly says that r's record may end before the last Prepare of its
// claim, or "" when a Prepare of relay-2.2's claim, one of claims, gave a
// CDI ID after every event of r's claim.
func (r Refused) endsEarly(claims []resourceapi.ResourceClaim) string {
	second := slices.IndexFunc(claims, func(c resourceapi.ResourceClaim) bool {
		return c.Namespace == "voip-ns2" && slices.ContainsFunc(c.OwnerReferences, func(o metav1.OwnerReference) bool { return o.Name == "relay-2.2" })
	})
	past := false
	for _, e := range r.Record {
		var d struct {
			Claim, CDIID string
			Claims       []string
		}
		_ = json.Unmarshal(e.Data, &d) // other kinds have other data
		if slices.Contains(append(d.Claims, d.Claim), string(r.Claim.UID)) {
			past = false
		} else if second >= 0 && d.Claim == string(claims[second].UID) && d.CDIID != "" {
			past = true
		}
	}
	if past {
		return ""
	}
	return "it has no Prepare of relay-2.2's claim after the last event of relay-2's first"
}

// readFirst reads what UpgradeFirstRefused judges from dir, and notes the
// files that it cannot read in unread. A record that begins after the claim
// was made, as after a restart of dra-voip-node, is not whole.
func readFirst(dir string, unread g1.Unread) Refused {
	var r Refused
	unread.Note("claim-relay-2.json", readJSON(filepath.Join(dir, "claim-relay-2.json"), &r.Claim))
	log, err := os.ReadFile(filepath.Join(dir, "node-before.log"))
	if err == nil {
		r.Record, err = g1.ReadEvents(bytes.NewReader(log))
		_, r.Lost = g1.Whole(r.Record)
	}
	unread.Note("node-before.log", err)
	if len(r.Record) > 0 && r.Lost == "" && !time.Unix(0, r.Record[0].Realtime).Before(r.Claim.CreationTimestamp.Time) {
		r.Lost = "it begins after the claim was made"
	}
	return r
}

// prepared reports whether p has its sandbox, which kubelet makes only
// once p's claims are prepared, or had it: a container of p started. A
// container that never did may be terminated too, without a start.
func prepared(p corev1.Pod) bool {
	for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		for _, st := range []corev1.ContainerState{cs.State, cs.LastTerminationState} {
			if st.Running != nil && !st.Running.StartedAt.IsZero() || st.Terminated != nil && !st.Terminated.StartedAt.IsZero() {
				return true
			}
		}
	}
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReadyToStartContainers && c.Status == corev1.ConditionTrue
	})
}

// judgeStopped judges a run that upgrade.sh ended at a relay. relay-2 has
// its claim's file once it was bound. Without the Pods the rest is not judged.
func judgeStopped(dir, stopped string) ([]g1.Observation, error) {
	var obs []g1.Observation
	if exists(dir, "claim-relay-2.json") {
		unread := g1.Unread{}
		obs = unread.Judge(upgradeFiles, UpgradeFirstRefused(readFirst(dir, unread)))
	}
	s := Stop{At: stopped}
	if err := readItems(dir, "relays-before.json", &s.Pods); err != nil {
		return obs, err
	}
	base, baseErr := digests(filepath.Join(dir, "digests-base.txt"), 3)
	head, headErr := digests(filepath.Join(dir, "digests.txt"), 4)
	s.Loaded = slices.Concat(base, head)
	for _, err := range []error{readItems(dir, "relayobjects-before.json", &s.Relays), readItems(dir, "nodes-before.json", &s.Nodes),
		readItems(dir, "nodes-stopped.json", &s.NodesThen), baseErr, headErr} {
		if err != nil {
			s.Unread = append(s.Unread, err.Error())
		}
	}
	return append(obs, UpgradeSetup(s)), nil
}

// readItems reads the list in dir's file name to items. An empty one is an
// error.
func readItems[T any](dir, name string, items *[]T) error {
	var l struct{ Items []T }
	if err := readJSON(filepath.Join(dir, name), &l); err != nil {
		return err
	}
	*items = l.Items
	if len(l.Items) == 0 {
		return fmt.Errorf("%s has no items", name)
	}
	return nil
}

// abortedRelay returns the Relay relay-2 of voip-ns2 in relays.
func abortedRelay(relays []v1alpha1.Relay) v1alpha1.Relay {
	for _, r := range relays {
		if r.Namespace == "voip-ns2" && r.Name == "relay-2" {
			return r
		}
	}
	return v1alpha1.Relay{}
}

// UpgradeSchemaRefusal judges upgrade-schema-refusal of a rollback past
// HEAD's schema, as docs/operations.md says it ends: the step's helm failed,
// a dra-voip-node of the base exited on the state database, and no
// slice of its node publishes a device. It judges what was read.
func UpgradeSchemaRefusal(u Upgrade) g1.Observation {
	var fails []string
	if u.Failed["rollback"] == "" && u.Unread["helm-rollback-rc.txt"] == nil {
		fails = append(fails, fmt.Sprintf("the step back from schema %d to a base that reads up to %d succeeded", u.Schemas[1], u.Schemas[0]))
	}
	c := u.After["rollback"]
	refused := 0
	for _, p := range appPods(c, "dra-voip-node") {
		if p.Spec.Containers[0].Image != u.Base[0] || !exitedOnState(p) {
			continue
		}
		refused++
		for _, sl := range c.Slices {
			if sl.Spec.NodeName != nil && *sl.Spec.NodeName == p.Spec.NodeName && len(sl.Spec.Devices) > 0 {
				fails = append(fails, fmt.Sprintf("%s refused its state database, and %s still publishes %d devices of %s",
					p.Name, sl.Name, len(sl.Spec.Devices), p.Spec.NodeName))
			}
		}
	}
	if refused == 0 && u.Unread["relays-rollback.json"] == nil && u.Unread["digests-base.txt"] == nil {
		fails = append(fails, "after the rollback, no dra-voip-node of the base exited 82 on its state database")
	}
	return g1.NewObservation("upgrade-schema-refusal", fails, nil)
}

// exitedOnState reports whether a container of p ended as dra-voip-node
// does on an unreadable state database.
func exitedOnState(p corev1.Pod) bool {
	for _, cs := range p.Status.ContainerStatuses {
		for _, t := range []*corev1.ContainerStateTerminated{cs.State.Terminated, cs.LastTerminationState.Terminated} {
			if t != nil && int(t.ExitCode) == statedb.Unreadable.ExitCode() && strings.Contains(t.Message, "state database unreadable") {
				return true
			}
		}
	}
	return false
}

// besideFail returns pre, a precondition, as kind when it is void and one
// of obs fails, so that it does not decide the run.
func besideFail(pre g1.Observation, kind string, obs []g1.Observation) g1.Observation {
	if pre.Result == "void" && slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Result == "fail" }) {
		pre.Kind = kind
	}
	return pre
}

// kamailioReplaced reports whether step i of upgradeSteps left another
// Kamailio Pod than there was before it. known is false when the Pods of
// either side could not be read.
func (u Upgrade) kamailioReplaced(i int) (replaced, known bool) {
	before, after := u.Before, u.After[upgradeSteps[i].name]
	if i > 0 {
		before = u.After[upgradeSteps[i-1].name]
	}
	uid := func(c Cluster) types.UID {
		for _, p := range c.Relays {
			if p.Labels["app.kubernetes.io/name"] == "kamailio" {
				return p.UID
			}
		}
		return ""
	}
	b, a := uid(before), uid(after)
	return b != "" && a != "" && b != a, bothRead(before, after, "relays")
}

// upgradeMedia judges upgrade-media-STEP of step i of upgradeSteps. A new
// Kamailio Pod has none of the dialogs of the one before, so after a step
// that replaced it the NG delete and Kamailio's log of the call do not
// decide; ended says what these two checks gave.
func upgradeMedia(u Upgrade, i int) (o g1.Observation, ended []string) {
	step := upgradeSteps[i].name
	call, kind := u.Calls[step], "upgrade-media-"+step
	o = lossless(kind, call)
	replaced, known := u.kamailioReplaced(i)
	if known && !replaced {
		return o, nil
	}
	media := call
	media.Smoke = nil
	for _, c := range call.Smoke {
		switch {
		case !named(c, "ng delete", "kamailio log"):
			media.Smoke = append(media.Smoke, c)
		case c.OK:
			ended = append(ended, fmt.Sprintf("after the %s replaced Kamailio's Pod, smoke check %q of the call passed", step, c.Name))
		default:
			ended = append(ended, fmt.Sprintf("after the %s replaced Kamailio's Pod, %s", step, smokeFailed(c)))
		}
	}
	m := lossless(kind, media)
	if known {
		return m, ended
	}
	if o.Result == "fail" && m.Result != "fail" {
		o = g1.NewObservation(kind, nil, []string{fmt.Sprintf("not known whether the %s replaced Kamailio's Pod: %q", step, o.Reasons)})
	}
	return o, nil
}

// upgradeFiles are the files that each observation of the upgrade check is
// judged from. Those of the clusters after the steps are not here: the
// observations judge what was read of each step, and are void for the
// rest. A run.json that cannot be read voids the media of its call.
var upgradeFiles = map[string]g1.Files{
	"upgrade-precondition": {Reads: []string{"schemas.txt", "digests-base.txt", "digests.txt", "marks.tsv", "relays-before.json",
		"helm-upgrade-rc.txt", "helm-rollback-rc.txt", "helm-upgrade-2-rc.txt"}},
	"upgrade-media-upgrade":   {},
	"upgrade-media-rollback":  {},
	"upgrade-media-upgrade-2": {},
	upgradeEnded:              {},
	upgradeSet:                {Reads: []string{"marks.tsv"}},
	upgradeRelay:              {},
	upgradeOffers:             {},
	upgradeArgs:               {},
	"upgrade-relays-kept":     {Reads: []string{"relays-before.json", "ledgers-before.json"}},
	"upgrade-blocks-kept": {Reads: []string{"schemas.txt", "relayepochs-before.json", "resourceslices-before.json",
		"blockquarantines-before.json", "resourceclaims-before.json"}},
	"upgrade-pods-running":   {Reads: []string{"schemas.txt", "relays-before.json"}},
	"upgrade-aborted-kept":   {Reads: []string{"relayobjects-before.json"}},
	"upgrade-first-refused":  {Needs: []string{"claim-relay-2.json"}, Reads: []string{"node-before.log", "resourceclaims-before.json"}},
	"upgrade-schema-refusal": {Reads: []string{"digests-base.txt", "helm-rollback-rc.txt", "relays-rollback.json", "resourceslices-rollback.json"}},
}

// upgradeEnded holds in a run in which a step replaced Kamailio's Pod, and
// has as its reasons how the calls of those steps ended, which #5944 tests.
const upgradeEnded = "upgrade-kamailio-replaced"

// JudgeUpgrade judges the run of test/e2e/g3/upgrade.sh, or of
// upgradelab.sh, in dir.
func JudgeUpgrade(dir string) ([]g1.Observation, error) {
	stopped, err := os.ReadFile(filepath.Join(dir, "stopped.txt"))
	if err == nil {
		return judgeStopped(dir, string(stopped))
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	u := Upgrade{Calls: map[string]runjson.Run{}, Failed: map[string]string{}, After: map[string]Cluster{}, Unread: g1.Unread{}}
	base := 3 // the node's, the controller's and the relay's
	if onLab(dir) {
		base = 4 // the executor's too
	}
	for _, d := range []struct {
		file string
		n    int
		to   *[2]string
	}{{"digests-base.txt", base, &u.Base}, {"digests.txt", 4, &u.Head}} {
		images, err := digests(filepath.Join(dir, d.file), d.n)
		if err == nil {
			*d.to = [2]string(images)
		}
		u.Unread.Note(d.file, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "schemas.txt"))
	if err == nil {
		_, err = fmt.Sscan(string(b), &u.Schemas[0], &u.Schemas[1])
	}
	u.Unread.Note("schemas.txt", err)
	u.Marks, err = marks(filepath.Join(dir, "marks.tsv"))
	u.Unread.Note("marks.tsv", err)
	u.Before = readStep(dir, "before", u.Unread)
	var kept []g1.Observation
	ended := g1.Observation{Kind: upgradeEnded, Result: "holds"}
	for i, s := range upgradeSteps {
		u.Calls[s.name] = callRun(filepath.Join(dir, "call-"+s.name, "run.json"))
		u.Failed[s.name], err = helmFailed(dir, s.name)
		u.Unread.Note("helm-"+s.name+"-rc.txt", err)
		u.After[s.name] = readStep(dir, s.name, u.Unread)
		media, why := upgradeMedia(u, i)
		kept = append(kept, media)
		for _, w := range why {
			ended.Reasons = append(ended.Reasons, runjson.Reason("declared-limit/"+upgradeEnded+": "+w+" (#5944)"))
		}
	}
	if len(ended.Reasons) > 0 {
		kept = append(kept, ended)
	}
	kept = append(kept, upgradeWaits(dir, u)...)
	// None of these depends on when the steps ran.
	kept = append(kept, UpgradeRelaysKept(u), UpgradeBlocksKept(u), UpgradePodsRunning(u), UpgradeAbortedKept(u))
	// relay-2.2 was Ready before the first step, and the log was read then.
	first := readFirst(dir, u.Unread)
	first.Lost = cmp.Or(first.Lost, first.endsEarly(u.Before.Claims))
	kept = append(kept, UpgradeFirstRefused(first))
	if u.Unread["schemas.txt"] == nil && u.pastSchema("rollback") {
		kept = append(kept, UpgradeSchemaRefusal(u))
	}
	obs := u.Unread.Judge(upgradeFiles, append([]g1.Observation{UpgradePrecondition(u)}, kept...)...)
	obs[0] = besideFail(obs[0], "upgrade-steps", obs[1:])
	return obs, nil
}

// readStep reads the cluster that upgrade.sh wrote for when, with its
// ResourceClaims and Relays, and notes the files that it cannot read in
// unread.
func readStep(dir, when string, unread g1.Unread) Cluster {
	c := readCluster(dir, when, unread)
	var claims resourceapi.ResourceClaimList
	var relays v1alpha1.RelayList
	for name, v := range map[string]any{"resourceclaims": &claims, "relayobjects": &relays} {
		file := name + "-" + when + ".json"
		err := readList(filepath.Join(dir, file), v)
		unread.Note(file, err)
		c.Unread[name] = err != nil
	}
	c.Claims, c.Objects = claims.Items, relays.Items
	return c
}

// helmFailed returns the exit code of step's helm with its output, or why
// that could not be read, or nothing when it exited 0.
func helmFailed(dir, step string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "helm-"+step+"-rc.txt"))
	if err != nil {
		return "", err
	}
	rc, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || rc == 0 {
		return "", err
	}
	out, err := os.ReadFile(filepath.Join(dir, "helm-"+step+".log"))
	if err != nil {
		out = []byte(err.Error())
	}
	return fmt.Sprintf("exit %d, %s", rc, strings.Join(strings.Fields(string(out)), " ")), nil
}

// digests reads a file of the n digests of a build that the run used, one a
// line, dra-voip-node's and voip-controller's first.
func digests(file string, n int) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	l := strings.Fields(string(b))
	if len(l) != n || string(b) != strings.Join(l, "\n")+"\n" {
		return nil, fmt.Errorf("%s: %d images, not %d with a line each", file, len(l), n)
	}
	return l, nil
}
