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
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
)

// k02 runs K02. relay-b, listed with an affinity to the second worker B
// while the relay occupant holds B's block, waits until the occupant is
// deleted. relay-a, listed with an affinity to the first worker A, whose
// block is free, runs there.
func (k *caseRun) k02(string) []Observation {
	a, b := k.c.workers[0], k.c.workers[1]
	k.inventory()
	if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", "voip-ns1"); err != nil {
		k.t.Fatal(err)
	}
	// The occupant also lets the watches of voip-ns1 start on an object.
	k.add("voip-ns1", "occupant", b)
	waitFor(300*time.Second, func() bool { r, _ := k.relay("voip-ns1", "occupant"); return ready(r.Pod) })
	k.snapshot("1-occupied")
	var nodes corev1.NodeList
	if err := k.get(&nodes, "nodes"); err != nil {
		k.t.Fatal(err)
	}
	start := k.holding()
	pw, cw := k.watchRelays("voip-ns1")
	mb := k.list("voip-ns1", "relay-b", b, map[string]string{"occupant": b, "relay-b": b})
	time.Sleep(60 * time.Second) //nolint:forbidigo // the case judges the wait at 60 s
	w := k.waited(pw, cw, "relay-b")
	var events corev1.EventList
	if mb.Pod != nil {
		if err := k.get(&events, "-n", "voip-ns1", "events", "--field-selector", "reason=FailedScheduling,involvedObject.uid="+string(mb.Pod.UID)); err != nil {
			k.t.Fatal(err)
		}
	}
	k.snapshot("2-waiting")
	wrong := WrongNode(mb, w, events.Items, start, a, b, len(nodes.Items))

	if _, err := k.c.kubectl("delete", "-n", "voip-ns1", "pod/occupant", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	pb := Placed{Name: "relay-b", Node: b}
	_, pb.Ready = waitFor(300*time.Second, func() bool { pb.Relay, _ = k.relay("voip-ns1", "relay-b"); return ready(pb.Pod) })
	k.snapshot("3-relay-b")
	free := k.holding()
	ma := k.list("voip-ns1", "relay-a", a, map[string]string{"occupant": b, "relay-b": b, "relay-a": a})
	pa := Placed{Name: "relay-a", Node: a}
	_, pa.Ready = waitFor(300*time.Second, func() bool { pa.Relay, _ = k.relay("voip-ns1", "relay-a"); return ready(pa.Pod) })
	var list resourceapi.ResourceSliceList
	if err := k.get(&list, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	k.snapshot("4-relay-a")
	k.logs()
	return []Observation{wrong, NodeBinding(ma, free, a, []Placed{pb, pa}, list.Items)}
}

// holding counts, by node, the claims allocated a device of that node.
func (k *caseRun) holding() map[string]int {
	var published resourceapi.ResourceSliceList
	var claims resourceapi.ResourceClaimList
	if err := k.get(&published, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	if err := k.get(&claims, "-A", "resourceclaims"); err != nil {
		k.t.Fatal(err)
	}
	return holders(published.Items, claims.Items)
}

// list writes relay name with nodes to voip-relays in ns, which then
// should read want, and waits up to 60 s for the Pod voip-controller
// makes of it.
func (k *caseRun) list(ns, name, nodes string, want map[string]string) Made {
	m := Made{Name: name, Want: want}
	wrote := time.Now().Truncate(time.Second)
	b, err := k.c.kubectl("patch", "-n", ns, "configmap", "voip-relays", "--type", "merge", "-o", "json",
		"-p", fmt.Sprintf(`{"data": {%q: %q}}`, name, nodes))
	var reply, read corev1.ConfigMap
	if err == nil && json.Unmarshal(b, &reply) == nil {
		m.RV = reply.ResourceVersion
	}
	if k.get(&read, "-n", ns, "configmap", "voip-relays") == nil {
		m.Got = read.Data
	}
	waitFor(60*time.Second, func() bool {
		var p corev1.Pod
		if k.get(&p, "-n", ns, "pod", name) != nil {
			return false
		}
		m.Pod, m.After = &p, p.CreationTimestamp.Sub(wrote)
		return true
	})
	return m
}
