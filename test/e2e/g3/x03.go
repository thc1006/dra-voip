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
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// managed are the relays' namespaces in the demo's cluster.
var managed = []string{"voip-ns1", "voip-ns2"}

// Cluster is what X03 reads of the cluster before or after the restart:
// voip-controller's Pods, and the Pods and relay ledgers of the managed
// namespaces.
type Cluster struct {
	Controllers []corev1.Pod
	Relays      []corev1.Pod
	Ledgers     []corev1.ConfigMap
}

// Restart is what X03's run saw: the variant, sigterm or sigkill, the
// call through relay-1, the script's marks, and the cluster before and
// after the restart of voip-controller.
type Restart struct {
	Variant       string
	Call          runjson.Run
	Marks         map[string]time.Time
	Before, After Cluster
}

// X03Precondition judges x03-precondition: voip-controller was restarted
// and Ready again within the call, as a new Pod after sigterm and as a
// restarted container of the same Pod after sigkill.
func X03Precondition(r Restart) g1.Observation {
	voids := duringCall(r.Call, r.Marks, "restart", "controller-ready")
	if len(r.Before.Controllers) != 1 || len(r.After.Controllers) != 1 {
		return observation("x03-precondition", nil, append(voids, fmt.Sprintf("%d voip-controller Pods before, %d after, not one each",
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
	return observation("x03-precondition", nil, voids)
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
	var fails, voids []string
	before, after := r.Before.relays(), r.After.relays()
	if len(before) == 0 {
		voids = append(voids, "no relay Pod before the restart")
	}
	if !maps.Equal(before, after) {
		fails = append(fails, fmt.Sprintf("relay Pods %v before the restart, %v after", before, after))
	}
	if d, ok := after["voip-ns1/relay-3"]; !ok || !strings.Contains(d, `node ""`) {
		fails = append(fails, fmt.Sprintf("relay-3 after the restart: %q, want it Pending on no node", d))
	}
	ledgers := func(c Cluster) map[string]string {
		out := map[string]string{}
		for _, l := range c.Ledgers {
			out[l.Namespace] = fmt.Sprint(l.Data)
		}
		return out
	}
	if b, a := ledgers(r.Before), ledgers(r.After); len(b) != len(managed) || !maps.Equal(b, a) {
		fails = append(fails, fmt.Sprintf("relay ledgers %v before the restart, %v after", b, a))
	}
	return observation("x03-relays-kept", fails, voids)
}
