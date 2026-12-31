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
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// d04Variants are D04's variants, each on a fault build.
var d04Variants = []string{"cdi-write", "config-write", "readback"}

// d04 runs a variant of D04 on the first worker: the variant's fault
// point fails once with EIO, or changes a byte read back, and
// prepare/before-commit pauses the Prepare after it until the test has
// measured the node, while relay-1 is listed there.
func (k *caseRun) d04(variant string) []Observation {
	worker := k.c.Workers[0]
	k.inventory()
	k.faultImage()
	record := k.record(worker).Name
	f := Faulted{Point: "prepare/" + variant, Action: "error"}
	entry := fmt.Sprintf(`{"point":%q,"action":"error","errno":5,"count":1}`, f.Point)
	if variant == "readback" {
		f.Action = "corrupt"
		entry = fmt.Sprintf(`{"point":%q,"action":"corrupt","count":1}`, f.Point)
	}
	const release = "/var/lib/dra-voip/release"
	k.faults(worker, fmt.Sprintf(`[%s,{"point":%q,"action":"pause","file":%q,"count":1}]`, entry, fault.PrepareBeforeCommit, release))
	k.add("voip-ns1", "relay-1", worker)
	var rl Relay
	// grep fails until the pause is logged.
	paused := func() bool {
		var ok bool
		rl, ok = k.relay("voip-ns1", "relay-1")
		_, err := k.c.Exec(worker, "grep", "-qx", fault.PrepareBeforeCommit+" pause", "/var/lib/dra-voip/fault-hits.log")
		return ok && err == nil
	}
	if _, ok := kind.WaitFor(180*time.Second, paused); !ok {
		k.snapshot("1-not-paused")
		k.logs()
		k.t.Fatalf("relay-1's Prepare did not pause at %s in 180 s", fault.PrepareBeforeCommit)
	}
	f.UID = string(rl.Claim.UID)
	f.Paused = k.measure(worker, record, "paused", []string{f.UID})
	ids, err := k.c.Exec(worker, "crictl", "ps", "-a", "-q", "--label", "io.kubernetes.pod.namespace=voip-ns1", "--label", "io.kubernetes.pod.name=relay-1")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("containers-paused", "component-log", "containers-paused.txt", ids)
	f.Containers = len(strings.Fields(string(ids)))
	if _, err := k.c.Exec(worker, "touch", release); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := kind.WaitFor(300*time.Second, func() bool { rl, _ = k.relay("voip-ns1", "relay-1"); return ready(rl.Pod) }); !ok {
		k.snapshot("1-not-ready")
		k.logs()
		k.t.Fatal("relay-1 was not Ready in 300 s")
	}
	f.After = k.measure(worker, record, "after", []string{f.UID})
	b, err := k.c.Exec(worker, "cat", "/var/lib/kubelet/dra_manager_state")
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("kubelet-dra-checkpoint", "component-log", "kubelet-dra-checkpoint.json", b)
	var whole bool
	f.Checkpoint, whole = checkpointCDI(b, f.UID)
	f.Unread = !whole
	f.Last = time.Now()
	f.Hits, f.Pauses = k.faultHits(worker, f.Point, f.Action), k.faultHits(worker, fault.PrepareBeforeCommit, "pause")
	var failed corev1.EventList
	if err := k.get(&failed, "-n", "voip-ns1", "events", "--field-selector", "involvedObject.name=relay-1,reason=FailedPrepareDynamicResources"); err != nil {
		k.t.Fatal(err)
	}
	f.Failed = len(failed.Items)
	k.snapshot("2-prepared")
	if !k.seen(worker, "prepare-result", f.UID, false) {
		k.waitRecord(worker, f.Last)
	}
	f.Record = k.logs()[worker]
	return FilesFirst(f)
}
