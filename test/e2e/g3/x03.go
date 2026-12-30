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
// The upgrade check reads the ResourceClaims and the Relays too. Unread are
// those whose file could not be read, by its name without the time.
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
	Unread      map[string]bool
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
	leases := !r.After.Unread["leases"] // They say which line its log has.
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
	case !leases, strings.Contains(r.Log, line):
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
	fails, voids := relaysKept(r.Before, r.After, "the restart", true)
	return g1.NewObservation("x03-relays-kept", fails, voids)
}

// bothRead reports whether b and a have what kubectl listed of kind.
func bothRead(b, a Cluster, kind string) bool { return !b.Unread[kind] && !a.Unread[kind] }

// relaysKept says why the relay Pods or the relay ledgers of cluster a are
// not those of cluster b before what, or relay-3 is on a node, or is not
// there though it waits. What was not read of one of them is not compared.
func relaysKept(b, a Cluster, what string, waits bool) (fails, voids []string) {
	before, after := b.relays(), a.relays()
	if len(before) == 0 && !b.Unread["relays"] {
		voids = append(voids, "no relay Pod before "+what)
	}
	if bothRead(b, a, "relays") && !maps.Equal(before, after) {
		fails = append(fails, fmt.Sprintf("relay Pods %v before %s, %v after", before, what, after))
	}
	if d, ok := after["voip-ns1/relay-3"]; !a.Unread["relays"] && (ok || waits) && !strings.Contains(d, `node ""`) {
		fails = append(fails, fmt.Sprintf("relay-3 after %s: %q, want it Pending on no node", what, d))
	}
	ledgers := func(c Cluster) map[string]string {
		out := map[string]string{}
		for _, l := range c.Ledgers {
			out[l.Namespace] = fmt.Sprint(l.Data)
		}
		return out
	}
	if lb, la := ledgers(b), ledgers(a); bothRead(b, a, "ledgers") && (len(lb) != len(managed) || !maps.Equal(lb, la)) {
		fails = append(fails, fmt.Sprintf("relay ledgers %v before %s, %v after", lb, what, la))
	}
	return fails, voids
}

// blocks describes the RelayEpochs, the taints of each device and the
// BlockQuarantines of c, without a kind that was not read of c or other.
func (c Cluster) blocks(other Cluster) map[string]string {
	if !bothRead(c, other, "relayepochs") {
		c.Epochs = nil
	}
	if !bothRead(c, other, "resourceslices") {
		c.Slices = nil
	}
	if !bothRead(c, other, "blockquarantines") {
		c.Quarantines = nil
	}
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
	before, after := b.blocks(a), a.blocks(b)
	if len(b.blocks(b)) == 0 {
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

// x03Files are the files that each observation of X03 is judged from. A
// run.json of the call that cannot be read voids x03-media-unaffected.
var x03Files = map[string]g1.Files{
	"x03-precondition":     {Needs: []string{"variant", "marks.tsv", "controller-before.json", "controller-after.json"}},
	"x03-media-unaffected": {},
	"x03-controller-works": {Needs: []string{"controller-after.json"}, Reads: []string{"leases-after.json", "controller-after.log"}},
	"x03-relays-kept":      {Reads: []string{"relays-before.json", "relays-after.json", "ledgers-before.json", "ledgers-after.json"}},
	"x03-blocks-kept": {Reads: []string{"relayepochs-before.json", "relayepochs-after.json", "resourceslices-before.json",
		"resourceslices-after.json", "blockquarantines-before.json", "blockquarantines-after.json"}},
	"x03-term-raised": {Needs: []string{"controlterms-after.json"},
		Reads: []string{"controller-before.json", "controller-after.json", "controlterms-before.json"}},
	"x03-fence-first":  {Needs: []string{"controlterms-after.json", "setauthorities-after.json"}},
	"x03-sets-current": {Needs: []string{"controlterms-after.json", "setauthorities-after.json"}, Reads: []string{"controller-after.json"}},
	"x03-kamailio-kept": {Reads: []string{"kamailio-sets-before.txt", "kamailio-sets-after.txt", "kamailio-candidates-before.txt",
		"kamailio-candidates-after.txt"}},
}

// X03 judges the run of test/e2e/g3/x03.sh or, with the lab's four
// observations, of x03lab.sh in dir.
func X03(dir string) ([]g1.Observation, error) {
	unread := g1.Unread{}
	r := Restart{Call: callRun(filepath.Join(dir, "call", "run.json")), Before: readCluster(dir, "before", unread), After: readCluster(dir, "after", unread)}
	v, err := os.ReadFile(filepath.Join(dir, "variant"))
	unread.Note("variant", err)
	r.Variant = strings.TrimSpace(string(v))
	r.Marks, err = marks(filepath.Join(dir, "marks.tsv"))
	unread.Note("marks.tsv", err)
	log, err := os.ReadFile(filepath.Join(dir, "controller-after.log"))
	unread.Note("controller-after.log", err)
	r.Log = string(log)
	if c := r.After.Controllers; len(c) == 1 && c[0].Spec.NodeName != "" {
		// Without it ControllerWorks blames no Pod that is not Ready.
		r.Return, _ = readReturn(dir, c[0].Spec.NodeName, true)
	}
	// None of these depends on when the restart came.
	kept := []g1.Observation{lossless("x03-media-unaffected", r.Call), ControllerWorks(r), RelaysKept(r), BlocksKept(r)}
	// A call on the lab's VMs, of a check or a formal run: x03lab.sh ran
	// on the G2 path. Its files say so when run.json cannot be read.
	lab := r.Call.Environment == "g0b" || r.Call.Environment == "lab"
	if r.Call.Environment == "" {
		lab = slices.ContainsFunc(labFiles, func(name string) bool {
			_, err := os.Stat(filepath.Join(dir, name))
			return err == nil
		})
	}
	if lab {
		l := readLabRestart(dir, unread)
		kept = append(kept, TermRaised(l, r), FenceFirst(l), SetsCurrent(l, r), KamailioKept(l))
	}
	obs := unread.Judge(x03Files, append([]g1.Observation{X03Precondition(r)}, kept...)...)
	obs[0] = besideFail(obs[0], "x03-restart", obs[1:])
	return obs, nil
}

// readCluster reads the files that x03.sh wrote for when, before or after,
// and notes those that it cannot read in unread.
func readCluster(dir, when string, unread g1.Unread) Cluster {
	c := Cluster{Unread: map[string]bool{}}
	var controllers, relays corev1.PodList
	var leases coordinationv1.LeaseList
	var ledgers corev1.ConfigMapList
	var epochs v1alpha1.RelayEpochList
	var slices resourceapi.ResourceSliceList
	var quarantines v1alpha1.BlockQuarantineList
	for name, v := range map[string]any{"controller": &controllers, "leases": &leases, "relays": &relays, "ledgers": &ledgers,
		"relayepochs": &epochs, "resourceslices": &slices, "blockquarantines": &quarantines} {
		file, read := name+"-"+when+".json", readJSON
		if name == "blockquarantines" {
			read = readList
		}
		err := read(filepath.Join(dir, file), v)
		unread.Note(file, err)
		c.Unread[name] = err != nil
	}
	c.Controllers, c.Leases, c.Relays, c.Ledgers = controllers.Items, leases.Items, relays.Items, ledgers.Items
	c.Epochs, c.Slices, c.Quarantines = epochs.Items, slices.Items, quarantines.Items
	return c
}
