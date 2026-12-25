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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// managed are the relays' namespaces in the demo's cluster.
var managed = []string{"voip-ns1", "voip-ns2"}

// Cluster is what X03 reads of the cluster before or after the restart:
// voip-controller's Pods and Leases, the Pods and relay ledgers of the
// managed namespaces, and the RelayEpochs, slices and BlockQuarantines.
// The upgrade check reads the ResourceClaims and the Relays too.
type Cluster struct {
	Controllers []corev1.Pod
	Leases      []coordinationv1.Lease
	Relays      []corev1.Pod
	Ledgers     []corev1.ConfigMap
	Epochs      []v1alpha1.RelayEpoch
	Slices      []resourceapi.ResourceSlice
	Quarantines []v1alpha1.BlockQuarantine
	Claims      []resourceapi.ResourceClaim
	Objects     []v1alpha1.Relay // the Relay objects
}

// Restart is what X03's run saw: the variant, sigterm or sigkill, the
// call through relay-1, the script's marks, the cluster before and after
// the restart of voip-controller, its log after, and what was seen of the
// node of its Pod after.
type Restart struct {
	Variant       string
	Call          runjson.Run
	Marks         map[string]time.Time
	Before, After Cluster
	Log           string
	Return        *g1.Return
}

// X03Precondition judges x03-precondition: voip-controller was restarted
// and Ready again within the call, as a new Pod after sigterm and as a
// restarted container of the same Pod after sigkill. One that never was
// Ready again is ControllerWorks's to judge.
func X03Precondition(r Restart) g1.Observation {
	marks := []string{"restart"}
	if _, ok := r.Marks["controller-ready"]; ok || slices.ContainsFunc(r.After.Controllers, func(p corev1.Pod) bool { return podReady(p) == corev1.ConditionTrue }) {
		marks = append(marks, "controller-ready")
	}
	voids := duringCall(r.Call, r.Marks, marks...)
	if len(r.Before.Controllers) != 1 || len(r.After.Controllers) != 1 {
		return g1.NewObservation("x03-precondition", nil, append(voids, fmt.Sprintf("%d voip-controller Pods before, %d after, not one each",
			len(r.Before.Controllers), len(r.After.Controllers))))
	}
	b, a := r.Before.Controllers[0], r.After.Controllers[0]
	switch r.Variant {
	case "sigterm":
		if a.UID == b.UID {
			voids = append(voids, "voip-controller's Pod "+string(a.UID)+" was not made again")
		}
	case "sigkill":
		if a.UID != b.UID || restarts(a) <= restarts(b) {
			voids = append(voids, fmt.Sprintf("voip-controller's Pod %s with %d restarts, after %s with %d", a.UID, restarts(a), b.UID, restarts(b)))
		}
	default:
		voids = append(voids, fmt.Sprintf("variant %q", r.Variant))
	}
	return g1.NewObservation("x03-precondition", nil, voids)
}

// restarted reports whether voip-controller's one Pod is a new one after
// the restart, or has a container that restarted.
func restarted(r Restart) bool {
	b, a := r.Before.Controllers, r.After.Controllers
	return len(b) == 1 && len(a) == 1 && (a[0].UID != b[0].UID || restarts(a[0]) > restarts(b[0]))
}

// termKept returns why the restart need not raise the ControlTerm's term,
// or "" when it must. ControllerWorks judges a new Pod that is not Ready.
func termKept(r Restart) string {
	switch {
	case !restarted(r):
		return "no restart of voip-controller's one Pod was seen, so no new term is expected"
	case podReady(r.After.Controllers[0]) != corev1.ConditionTrue:
		return "the new voip-controller is not Ready, so no new term is expected"
	}
	return ""
}

// ControllerWorks judges x03-controller-works: the new voip-controller is
// Ready and at work. It leads when the chart gives it a Lease, and answers
// witnesses of source none otherwise. Its log can end in kubelet's error,
// without a newline; that is not whole. One that is not Ready voids it
// when r.Return does not rule its node out as the reason.
func ControllerWorks(r Restart) g1.Observation {
	const kind = "x03-controller-works"
	if len(r.After.Controllers) != 1 {
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("%d voip-controller Pods after the restart, not one", len(r.After.Controllers))})
	}
	p := r.After.Controllers[0]
	var why, voids []string
	if podReady(p) != corev1.ConditionTrue {
		why = append(why, "voip-controller's Pod "+p.Name+" is not Ready after the restart")
	}
	name, line := p.Name, "witness source none"
	for _, l := range r.After.Leases {
		if l.Name != "voip-controller" {
			continue
		}
		line = "msg=leading"
		if l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity != name {
			why = append(why, fmt.Sprintf("the Lease is not held by voip-controller's Pod %s after the restart", name))
		}
	}
	switch {
	case strings.Contains(r.Log, line):
	case !strings.HasSuffix(r.Log, "\n"):
		voids = append(voids, "no whole log of voip-controller after the restart")
	default:
		why = append(why, fmt.Sprintf("voip-controller's log after the restart has no %q", line))
	}
	gaps := r.Return.Gaps()
	if p.Spec.NodeName == "" {
		gaps = []string{"its Pod is on no node"}
	}
	if podReady(p) != corev1.ConditionTrue && len(gaps) > 0 {
		return g1.NewObservation(kind, nil, slices.Concat(why, voids, gaps))
	}
	return g1.NewObservation(kind, why, voids)
}

func restarts(p corev1.Pod) int32 {
	var n int32
	for _, s := range p.Status.ContainerStatuses {
		n += s.RestartCount
	}
	return n
}

// relays describes each relay Pod of c: its UID, node, restarts and
// container IDs.
func (c Cluster) relays() map[string]string {
	out := map[string]string{}
	for _, p := range c.Relays {
		if !slices.Contains(managed, p.Namespace) {
			continue
		}
		var ids []string
		for _, s := range p.Status.ContainerStatuses {
			ids = append(ids, s.ContainerID)
		}
		out[p.Namespace+"/"+p.Name] = fmt.Sprintf("uid %s node %q restarts %d containers %v", p.UID, p.Spec.NodeName, restarts(p), ids)
	}
	return out
}

// RelaysKept judges x03-relays-kept: the relay Pods and the relay ledgers
// are the same after the restart, and relay-3 is still on no node.
func RelaysKept(r Restart) g1.Observation {
	fails, voids := relaysKept(r.Before, r.After, "the restart")
	return g1.NewObservation("x03-relays-kept", fails, voids)
}

// relaysKept says why the relay Pods or the relay ledgers of cluster a are
// not those of cluster b before what, or relay-3 is on a node.
func relaysKept(b, a Cluster, what string) (fails, voids []string) {
	before, after := b.relays(), a.relays()
	if len(before) == 0 {
		voids = append(voids, "no relay Pod before "+what)
	}
	if !maps.Equal(before, after) {
		fails = append(fails, fmt.Sprintf("relay Pods %v before %s, %v after", before, what, after))
	}
	if d, ok := after["voip-ns1/relay-3"]; !ok || !strings.Contains(d, `node ""`) {
		fails = append(fails, fmt.Sprintf("relay-3 after %s: %q, want it Pending on no node", what, d))
	}
	ledgers := func(c Cluster) map[string]string {
		out := map[string]string{}
		for _, l := range c.Ledgers {
			out[l.Namespace] = fmt.Sprint(l.Data)
		}
		return out
	}
	if lb, la := ledgers(b), ledgers(a); len(lb) != len(managed) || !maps.Equal(lb, la) {
		fails = append(fails, fmt.Sprintf("relay ledgers %v before %s, %v after", lb, what, la))
	}
	return fails, voids
}

// blocks describes the RelayEpochs, the taints of each device and the
// BlockQuarantines of c.
func (c Cluster) blocks() map[string]string {
	out := map[string]string{}
	for _, e := range c.Epochs {
		out["epoch "+e.Name] = fmt.Sprintf("%+v", e.Spec)
	}
	for _, s := range c.Slices {
		for _, d := range s.Spec.Devices {
			var taints []string
			for _, t := range d.Taints {
				taints = append(taints, t.Key+"="+t.Value)
			}
			out["device "+d.Name] = strings.Join(taints, ",")
		}
	}
	for _, q := range c.Quarantines {
		out["quarantine "+q.Name] = q.Spec.Block
	}
	return out
}

// BlocksKept judges x03-blocks-kept: the RelayEpochs, the devices' taints
// and the BlockQuarantines are the same after the restart.
func BlocksKept(r Restart) g1.Observation {
	fails, voids := blocksKept(r.Before, r.After, "the restart")
	return g1.NewObservation("x03-blocks-kept", fails, voids)
}

// blocksKept says which RelayEpochs, devices' taints and BlockQuarantines
// of cluster a differ from those of cluster b before what.
func blocksKept(b, a Cluster, what string) (fails, voids []string) {
	before, after := b.blocks(), a.blocks()
	if len(before) == 0 {
		voids = append(voids, "no RelayEpoch or device before "+what)
	}
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		b, inB := before[k]
		a, inA := after[k]
		if inB != inA || a != b {
			fails = append(fails, fmt.Sprintf("%s: %q before %s, %q after", k, b, what, a))
		}
	}
	return fails, voids
}

// X03 judges the run of test/e2e/g3/x03.sh or, with the lab's three
// observations, of x03lab.sh in dir.
func X03(dir string) ([]g1.Observation, error) {
	var r Restart
	v, err := os.ReadFile(filepath.Join(dir, "variant"))
	if err != nil {
		return nil, err
	}
	r.Variant = strings.TrimSpace(string(v))
	r.Call = callRun(filepath.Join(dir, "call", "run.json"))
	if r.Marks, err = marks(filepath.Join(dir, "marks.tsv")); err != nil {
		return nil, err
	}
	for _, c := range []struct {
		when string
		into *Cluster
	}{{"before", &r.Before}, {"after", &r.After}} {
		if *c.into, err = readCluster(dir, c.when); err != nil {
			return nil, err
		}
	}
	log, err := os.ReadFile(filepath.Join(dir, "controller-after.log"))
	if err != nil {
		return nil, err
	}
	r.Log = string(log)
	if c := r.After.Controllers; len(c) == 1 && c[0].Spec.NodeName != "" {
		if r.Return, err = readReturn(dir, c[0].Spec.NodeName, true); err != nil {
			return nil, err
		}
	}
	// None of these depends on when the restart came.
	kept := []g1.Observation{lossless("x03-media-unaffected", r.Call), ControllerWorks(r), RelaysKept(r), BlocksKept(r)}
	// A call on the lab's VMs, of a check or a formal run: x03lab.sh ran
	// on the G2 path. Its files say so when run.json cannot be read.
	lab := r.Call.Environment == "g0b" || r.Call.Environment == "lab"
	if r.Call.Environment == "" {
		_, err := os.Stat(filepath.Join(dir, "controlterms-before.json"))
		lab = err == nil
	}
	if lab {
		l, err := readLabRestart(dir)
		if err != nil {
			return nil, err
		}
		kept = append(kept, TermRaised(l, termKept(r)), FenceFirst(l), KamailioKept(l))
	}
	pre := besideFail(X03Precondition(r), "x03-restart", kept)
	return append([]g1.Observation{pre}, kept...), nil
}

// readCluster reads the files that x03.sh wrote for when, before or after.
func readCluster(dir, when string) (Cluster, error) {
	var c Cluster
	var controllers, relays corev1.PodList
	var leases coordinationv1.LeaseList
	var ledgers corev1.ConfigMapList
	var epochs v1alpha1.RelayEpochList
	var slices resourceapi.ResourceSliceList
	var quarantines v1alpha1.BlockQuarantineList
	for name, v := range map[string]any{"controller": &controllers, "leases": &leases, "relays": &relays, "ledgers": &ledgers,
		"relayepochs": &epochs, "resourceslices": &slices, "blockquarantines": &quarantines} {
		if err := readJSON(filepath.Join(dir, name+"-"+when+".json"), v); err != nil {
			return c, err
		}
	}
	c.Controllers, c.Leases, c.Relays, c.Ledgers = controllers.Items, leases.Items, relays.Items, ledgers.Items
	c.Epochs, c.Slices, c.Quarantines = epochs.Items, slices.Items, quarantines.Items
	return c, nil
}
