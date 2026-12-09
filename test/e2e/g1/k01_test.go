//go:build e2e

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

package g1

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// caseRun is one variant of a case as it runs.
type caseRun struct {
	t   *testing.T
	c   *cluster
	r   *VariantRun
	dir string
	// bound are relay-1 and relay-2 once Ready, and slices the slices then.
	bound  []Bound
	slices []resourceapi.ResourceSlice
	// records are the event records of dra-voip-node by node, at the end.
	records map[string][]events.Event
}

// k01 runs a variant of K01 on a cluster of its own and writes its
// run.json to dir. A failure of the setup stops it without one.
func k01(t *testing.T, root, dir, variant string, imgs []string, r0 runjson.Run) VariantRun {
	r := VariantRun{Run: r0}
	r.RunID, r.Start = runjson.RunID(g0a.NewRunID()), time.Now().UTC()
	head, err := command(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	r.Commits.Test = runjson.Commit(strings.TrimSpace(string(head)))
	r.Commits.Analyzer = r.Commits.Test
	k := &caseRun{t: t, c: newCluster(t, root, filepath.Join(dir, "cluster"), imgs), r: &r, dir: dir}
	first, other := k.c.workers[0], k.c.workers[1]
	switch {
	case variant == "control-trap":
		r.Observations = k.trap(imgs[2])
	case variant == "control-reclaim":
		r.Observations = k.reclaim(first, imgs[2])
	case strings.HasPrefix(variant, "rev-"):
		r.Observations = k.steps(other, first)
	default:
		r.Observations = k.steps(first, other)
	}
	r.End = time.Now().UTC()
	r.Judge()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	return r
}

func (k *caseRun) save(id runjson.ID, kind runjson.FileKind, path string, b []byte) {
	if err := k.r.Save(k.dir, id, kind, path, b); err != nil {
		k.t.Fatal(err)
	}
}

func (k *caseRun) snapshot(step string) {
	b, err := k.c.snapshot()
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID("snapshot-"+step), "api-snapshot", "snapshots/"+step+".json", b)
}

// get decodes the object kubectl gets with args into v.
func (k *caseRun) get(v any, args ...string) error {
	b, err := k.c.kubectl(append([]string{"get", "-o", "json"}, args...)...)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// relay returns a relay Pod and its claim; ok is false while the Pod
// has no claim.
func (k *caseRun) relay(ns, name string) (r Relay, ok bool) {
	if k.get(&r.Pod, "-n", ns, "pod", name) != nil || len(r.Pod.Status.ResourceClaimStatuses) == 0 {
		return r, false
	}
	cs := r.Pod.Status.ResourceClaimStatuses[0]
	return r, cs.ResourceClaimName != nil && k.get(&r.Claim, "-n", ns, "resourceclaim", *cs.ResourceClaimName) == nil
}

// add lists relay name, on nodes if any, in the voip-relays of ns.
func (k *caseRun) add(ns, name, nodes string) {
	patch := fmt.Sprintf(`{"data": {%q: %q}}`, name, nodes)
	if _, err := k.c.kubectl("patch", "-n", ns, "configmap", "voip-relays", "--type", "merge", "-p", patch); err != nil {
		k.t.Fatal(err)
	}
}

// published reports whether each worker publishes one device of
// dra.voip, without a taint.
func (k *caseRun) published() bool {
	var list resourceapi.ResourceSliceList
	if k.get(&list, "resourceslices") != nil {
		return false
	}
	n := map[string]int{}
	for _, s := range list.Items {
		for _, d := range s.Spec.Devices {
			if s.Spec.Driver == "dra.voip" && s.Spec.NodeName != nil && len(d.Taints) == 0 {
				n[*s.Spec.NodeName]++
			}
		}
	}
	return n[k.c.workers[0]] == 1 && n[k.c.workers[1]] == 1
}

func ready(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return p.Status.Phase == corev1.PodRunning && c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// steps runs K01 from the inventory on; relay-1 goes to first and
// relay-2 to other.
func (k *caseRun) steps(first, other string) []Observation {
	c := check{kind: "k01-ready"}
	if _, err := k.c.kubectl("apply", "-f", k.c.manifests); err != nil {
		k.t.Fatal(err)
	}
	took, ok := waitFor(120*time.Second, k.published)
	k.snapshot("1-inventory")
	if !ok {
		c.fail("the workers did not each publish one device without a taint in 120 s")
		return []Observation{c.done()}
	}
	if took > 10*time.Second {
		c.fail("the workers published their devices %d ms after the inventory, over 10 s", took.Milliseconds())
	}
	for _, ns := range []string{"voip-ns1", "voip-ns2"} {
		if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", ns); err != nil {
			k.t.Fatal(err)
		}
	}
	for _, rl := range []struct{ ns, name, input, node string }{{"voip-ns1", "relay-1", first, first}, {"voip-ns2", "relay-2", "", other}} {
		k.add(rl.ns, rl.name, rl.input)
		var r Relay
		took, ok := waitFor(300*time.Second, func() bool { r, _ = k.relay(rl.ns, rl.name); return ready(r.Pod) })
		if !ok {
			c.fail("%s was not Ready in 300 s", rl.name)
			return []Observation{c.done()}
		}
		if took > 60*time.Second {
			c.fail("%s was Ready %d ms after its input, over 60 s", rl.name, took.Milliseconds())
		}
		if r.Pod.Spec.NodeName != rl.node {
			c.fail("%s runs on %s, not on %s", rl.name, r.Pod.Spec.NodeName, rl.node)
		}
		for _, s := range r.Pod.Status.ContainerStatuses {
			id, _ := strings.CutPrefix(s.ContainerID, "containerd://")
			b, err := command(k.c.root, "podman", "exec", r.Pod.Spec.NodeName, "crictl", "inspect", id)
			if err != nil || s.Started == nil || !*s.Started {
				c.voidf("observation-requirement", "container %s of %s: started %v, crictl inspect: %v", s.Name, rl.name, s.Started, err)
				continue
			}
			k.save(runjson.ID(rl.name+"-"+s.Name), "container-state", "containers/"+rl.name+"-"+s.Name+".json", b)
		}
		// The relay's mount of its claim's directory; no one execs into a relay.
		b, err := command(k.c.root, "podman", "exec", rl.node, "cat", path.Join(files.ClaimsDir, string(r.Claim.UID), files.EndpointName))
		if err != nil {
			k.t.Fatal(err)
		}
		k.save(runjson.ID(rl.name+"-endpoint"), "container-state", "containers/"+rl.name+"-endpoint.json", b)
		e, err := files.DecodeEndpointJSON(b)
		if err != nil {
			k.t.Fatal(err)
		}
		k.bound = append(k.bound, Bound{Relay: r, Endpoint: e})
	}
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	k.slices = list.Items
	k.snapshot("2-running")
	running := c.done()
	pre, pending := k.wait(first)
	obs := append([]Observation{pre, pending, running}, k.del(first)...)
	for i := range k.bound {
		k.bound[i].Record = k.records[k.bound[i].Pod.Spec.NodeName]
	}
	return append(obs, Consistency(k.bound, k.slices), NoDupTuple(k.bound))
}

// wait adds relay-3 under watches of voip-ns1 and judges, 60 s later,
// why it waits and what K01 started from.
func (k *caseRun) wait(first string) (pre, pending Observation) {
	pods, claims := filepath.Join(k.dir, "watches", "pods.json"), filepath.Join(k.dir, "watches", "claims.json")
	pw, err := k.c.watch(pods, "pods", "-n", "voip-ns1")
	if err != nil {
		k.t.Fatal(err)
	}
	cw, err := k.c.watch(claims, "resourceclaims", "-n", "voip-ns1")
	if err != nil {
		k.t.Fatal(err)
	}
	k.add("voip-ns1", "relay-3", "")
	time.Sleep(60 * time.Second)
	podsWhole, claimsWhole := pw.stop(), cw.stop()
	k.snapshot("3-pending")
	w := Waiter{Whole: podsWhole && claimsWhole}
	allPods, err := objects[corev1.Pod](pods)
	if err != nil {
		k.t.Fatal(err)
	}
	for _, p := range allPods {
		if p.Name == "relay-3" {
			w.Pods = append(w.Pods, p)
		}
	}
	allClaims, err := objects[resourceapi.ResourceClaim](claims)
	if err != nil {
		k.t.Fatal(err)
	}
	for _, cl := range allClaims {
		if len(w.Pods) > 0 && len(cl.OwnerReferences) > 0 && cl.OwnerReferences[0].UID == w.Pods[0].UID {
			w.Claims = append(w.Claims, cl)
		}
	}
	for i, f := range []string{pods, claims} {
		b, err := os.ReadFile(f)
		if err != nil {
			k.t.Fatal(err)
		}
		k.save(runjson.ID([]string{"watch-pods", "watch-claims"}[i]), "api-snapshot", "watches/"+filepath.Base(f), b)
	}
	s := Setup{Want: map[string]string{"relay-1": first, "relay-2": "", "relay-3": ""}, Input: map[string]string{}}
	controlPlanes := k.state(&s)
	for _, rl := range []struct{ ns, name string }{{"voip-ns1", "relay-1"}, {"voip-ns2", "relay-2"}, {"voip-ns1", "relay-3"}} {
		var cm corev1.ConfigMap
		if err := k.get(&cm, "-n", rl.ns, "configmap", "voip-relays"); err != nil {
			k.t.Fatal(err)
		}
		if v, ok := cm.Data[rl.name]; ok {
			s.Input[rl.name] = v
		}
		r, ok := k.relay(rl.ns, rl.name)
		if !ok {
			k.t.Fatalf("%s or its claim is missing", rl.name)
		}
		s.Relays = append(s.Relays, r)
	}
	return Precondition(s), PendingReason(w, s.Relays[:2], len(k.c.workers), controlPlanes)
}

// state fills s with the inventory, the workers and every Pod, and
// returns the number of nodes that are not workers.
func (k *caseRun) state(s *Setup) int {
	var eos v1alpha1.EndpointOwnershipList
	var nodes corev1.NodeList
	var all corev1.PodList
	if err := errors.Join(k.get(&eos, "endpointownerships"), k.get(&nodes, "nodes"), k.get(&all, "pods", "-A")); err != nil {
		k.t.Fatal(err)
	}
	s.Records, s.Pods = eos.Items, all.Items
	for _, n := range nodes.Items {
		if slices.Contains(k.c.workers, n.Name) {
			s.Workers = append(s.Workers, n)
		}
	}
	return len(nodes.Items) - len(s.Workers)
}

// del deletes relay-1 and judges how relay-3 takes its block on first:
// k01-del, k01-del-order and k01-no-recreate.
func (k *caseRun) del(first string) []Observation {
	del, norec := check{kind: "k01-del"}, check{kind: "k01-no-recreate"}
	old, ok1 := k.relay("voip-ns1", "relay-1")
	waiter, ok3 := k.relay("voip-ns1", "relay-3")
	if !ok1 || !ok3 || old.Claim.Status.Allocation == nil {
		k.t.Fatal("relay-1, relay-3 or a claim of theirs is missing")
	}
	device := old.Claim.Status.Allocation.Devices.Results[0].Device
	if _, err := k.c.kubectl("delete", "-n", "voip-ns1", "pod/relay-1", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	var r Relay
	if _, ok := waitFor(300*time.Second, func() bool { r, _ = k.relay("voip-ns1", "relay-3"); return ready(r.Pod) }); !ok {
		del.fail("relay-3 was not Ready within 300 s of relay-1's delete")
	} else if got := r.Claim.Status.Allocation.Devices.Results[0].Device; r.Pod.Spec.NodeName != first || got != device {
		del.fail("relay-3 runs on %s with %s, not on %s with relay-1's %s", r.Pod.Spec.NodeName, got, first, device)
	}
	if r.Claim.UID != waiter.Claim.UID || r.Claim.UID == old.Claim.UID {
		norec.fail("relay-3's claim is %s, was %s before relay-1's delete and relay-1's is %s", r.Claim.UID, waiter.Claim.UID, old.Claim.UID)
	}
	// voip-controller's ledger keeps relay-1, so it never comes back.
	for range 15 {
		var p corev1.Pod
		if k.get(&p, "-n", "voip-ns1", "pod", "relay-1") == nil && p.UID != old.Pod.UID {
			norec.fail("relay-1 was created again as %s", p.UID)
			break
		}
		time.Sleep(2 * time.Second)
	}
	k.snapshot("4-deleted")
	k.records = k.logs()
	record := k.records[first]
	for _, e := range record {
		var d struct{ Block, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == device && d.To == "Quarantined" {
			del.fail("%s was Quarantined in event %d", device, e.Seq)
		}
	}
	return []Observation{del.done(), DelOrder(record, device, string(waiter.Claim.UID)), norec.done()}
}

// logs saves the logs of voip-controller, of dra-voip-node and kubelet on
// each worker, and returns the event records of dra-voip-node by node.
func (k *caseRun) logs() map[string][]events.Event {
	var pods corev1.PodList
	if err := k.get(&pods, "-n", "dra-voip-system", "pods"); err != nil {
		k.t.Fatal(err)
	}
	records := map[string][]events.Event{}
	for _, p := range pods.Items {
		b, err := k.c.kubectl("logs", "-n", "dra-voip-system", p.Name, "--all-containers")
		if err != nil {
			k.t.Fatal(err)
		}
		name := p.Labels["app.kubernetes.io/name"] + "-" + p.Spec.NodeName
		k.save(runjson.ID(name), "component-log", "logs/"+name+".log", b)
		if p.Labels["app.kubernetes.io/name"] == "dra-voip-node" {
			if records[p.Spec.NodeName], err = ReadEvents(bytes.NewReader(b)); err != nil {
				k.t.Fatal(err)
			}
		}
	}
	for _, w := range k.c.workers {
		b, err := command(k.c.root, "podman", "exec", w, "journalctl", "-u", "kubelet", "--no-pager", "-o", "short-precise")
		if err != nil {
			k.t.Fatal(err)
		}
		k.save(runjson.ID("kubelet-"+w), "component-log", "logs/kubelet-"+w+".log", b)
	}
	return records
}
