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
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d06Variants are D06's variants.
var d06Variants = []string{"healthy", "revoke-write-fails"}

// revokeFault makes the next revocation's write fail with EIO.
const revokeFault = `[{"point":"unprepare/revoke-write","action":"error","errno":5,"count":1}]`

// d06 runs a variant of D06: relay-1 runs on the first worker, and an
// Unprepare of a new claim UID goes to dra-voip-node's plugin socket
// there, as kubelet sends it. In revoke-write-fails dra-voip-node is
// built with fault points, and the revocation's write fails.
func (k *caseRun) d06(variant string) []Observation {
	worker := k.c.workers[0]
	k.inventory()
	faults := variant == "revoke-write-fails"
	if faults {
		k.faultImage()
	}
	block := k.relayOn(worker).Claim.Status.Allocation.Devices.Results[0].Device
	// Decision 11 gives a new taint 10 s to reach the slice, and a round
	// between relay-1's Prepare and AuthorizeStart publishes Prepared;
	// read before Starting, the slices would change by relay-1's own
	// taint.
	waitFor(15*time.Second, func() bool { return k.taint(worker, block) == "Starting" })
	k.snapshot("1-running")
	k.installPrepare(worker)
	u := Unknown{UID: uuid.NewString(), Block: block}
	var claims resourceapi.ResourceClaimList
	if err := k.get(&claims, "resourceclaims", "-A"); err != nil {
		k.t.Fatal(err)
	}
	for _, c := range claims.Items {
		u.Known = u.Known || string(c.UID) == u.UID
	}
	u.State[0], u.Files[0], u.Record[0], u.Slices[0] = k.nodeState(worker, "before")
	if faults {
		if _, err := k.c.exec(worker, "sh", "-c", `printf %s "$1" > /var/lib/dra-voip/faults.json`, "fault", revokeFault); err != nil {
			k.t.Fatal(err)
		}
	}
	b, err := k.c.exec(worker, "timeout", "60", "dravoip-prepare", "-unprepare",
		"-namespace", "voip-ns1", "-name", "d06-unknown", "-uid", u.UID)
	if err != nil {
		k.t.Log(err)
	}
	k.save("unprepare", "component-log", "unprepare.json", b)
	u.Reply = b
	u.State[1], u.Files[1], u.Record[1], u.Slices[1] = k.nodeState(worker, "after")
	k.snapshot("2-unprepared")
	k.logs()
	if !faults {
		return []Observation{NoopUnprepare(u)}
	}
	u.Hits = k.faultHits(worker, "unprepare/revoke-write", "error")
	return []Observation{RetryableUnprepare(u)}
}

// faultImage runs dra-voip-node built with fault points and waits up to
// 180 s for its DaemonSet to roll out.
func (k *caseRun) faultImage() {
	k.setNodeImage(k.nodeImage("e2e-faults", "-tags", "dravoip_faults"))
	if out, err := k.c.kubectl("rollout", "status", "-n", "dra-voip-system", "daemonset/dra-voip-node", "--timeout=180s"); err != nil {
		k.t.Fatalf("%s: %v", out, err)
	}
}

// faultHits saves fault-hits.log of node, notes its faults in the run, and
// returns how often the fault at point did action.
func (k *caseRun) faultHits(node, point, action string) int {
	hits, err := k.c.exec(node, "sh", "-c", "cat /var/lib/dra-voip/fault-hits.log 2>/dev/null || true")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("fault-hits", "fault-hits", "fault-hits.log", hits)
	k.r.NoteFaults(node, hits)
	return strings.Count(string(hits), point+" "+action+"\n")
}

// relayOn runs relay-1 in voip-ns1 on node.
func (k *caseRun) relayOn(node string) Relay {
	if _, err := k.c.kubectl("create", "configmap", "voip-relays", "-n", "voip-ns1"); err != nil {
		k.t.Fatal(err)
	}
	k.add("voip-ns1", "relay-1", node)
	var rl Relay
	if _, ok := waitFor(300*time.Second, func() bool { rl, _ = k.relay("voip-ns1", "relay-1"); return ready(rl.Pod) }); !ok {
		k.snapshot("1-not-ready")
		k.logs()
		k.t.Fatal("relay-1 was not Ready in 300 s")
	}
	return rl
}

// nodeState saves and returns, at step, node's state.db values, the
// SHA-256 of each file under its CDI and claims directories, its record
// and the specs of its slices.
func (k *caseRun) nodeState(node, step string) (map[string][]byte, map[string]string, *v1alpha1.EndpointOwnership, []resourceapi.ResourceSliceSpec) {
	values, err := stateValues(k.stateFile(node, step))
	if err != nil {
		k.t.Fatal(err)
	}
	sums := k.sums(node, "claim-files-"+step, files.CDIDir, files.ClaimsDir)
	var eos v1alpha1.EndpointOwnershipList
	var slices resourceapi.ResourceSliceList
	if err := errors.Join(k.get(&eos, "endpointownerships"), k.get(&slices, "resourceslices")); err != nil {
		k.t.Fatal(err)
	}
	var record *v1alpha1.EndpointOwnership
	for i, eo := range eos.Items {
		if o := eo.Spec.Owners; len(o) > 0 && o[len(o)-1].NodeName == node {
			record = &eos.Items[i]
		}
	}
	var specs []resourceapi.ResourceSliceSpec
	for _, s := range slices.Items {
		if s.Spec.Driver == "dra.voip" && s.Spec.NodeName != nil && *s.Spec.NodeName == node {
			specs = append(specs, s.Spec)
		}
	}
	return values, sums, record, specs
}

// sums saves as NAME.txt and returns the SHA-256 of each file under
// dirs on node by path; a directory that is not there has none.
func (k *caseRun) sums(node, name string, dirs ...string) map[string]string {
	script := `for d; do if [ -d "$d" ]; then find "$d" -type f -print0; fi; done | xargs -0r sha256sum`
	out, err := k.c.exec(node, append([]string{"sh", "-c", script, "sums"}, dirs...)...)
	if err != nil {
		k.t.Fatal(err)
	}
	k.save(runjson.ID(name), "cdi-spec", name+".txt", out)
	sums := map[string]string{}
	for l := range strings.Lines(string(out)) {
		if sum, p, ok := strings.Cut(strings.TrimSpace(l), "  "); ok {
			sums[p] = sum
		}
	}
	return sums
}
