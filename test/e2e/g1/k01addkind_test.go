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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/files"
	planner "github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// grow adds a block to the record of first with dra-voip-plan add-block,
// installs its nft counter, and judges how relay-3 takes it: k01-add.
func (k *caseRun) grow(first string) []Observation {
	a := Added{Node: first}
	var before resourceapi.ResourceSliceList
	var eos v1alpha1.EndpointOwnershipList
	if err := errors.Join(k.get(&before, "resourceslices"), k.get(&eos, "endpointownerships")); err != nil {
		k.t.Fatal(err)
	}
	i := slices.IndexFunc(eos.Items, func(eo v1alpha1.EndpointOwnership) bool {
		o := eo.Spec.Owners
		return len(o) > 0 && o[len(o)-1].NodeName == first
	})
	if i < 0 {
		k.t.Fatalf("no record is owned by %s", first)
	}
	eo := eos.Items[i]
	a.SlicesBefore = before.Items
	a.Before, a.Endpoints[0] = k.running()
	next, err := NextBlock(eo, eos.Items)
	if err != nil {
		k.t.Fatal(err)
	}
	b, err := json.Marshal(planner.Output{APIVersion: "plan.dra.voip/v1alpha1", Kind: "Plan", Records: []planner.OutputRecord{{Name: eo.Name,
		NodeName: first, Realm: eo.Spec.Realm, LocalIP: eo.Spec.LocalIP, IPFamily: eo.Spec.IPFamily, Blocks: append(eo.Spec.Blocks, next)}}})
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("plan", "harness-log", "plan.json", b)
	file := filepath.Join(k.dir, "watches", "slices.json")
	w, err := k.c.Watch(file, "resourceslices")
	if err != nil {
		k.t.Fatal(err)
	}
	out, err := kind.Command(k.c.Root, "go", "run", "./cmd/dra-voip-plan", "add-block", "-plan", filepath.Join(k.dir, "plan.json"),
		"-record", eo.Name, "-witness-source", "none", "-kubeconfig", filepath.Join(k.c.Dir, "kubeconfig"))
	if err != nil {
		k.t.Fatal(err)
	}
	k.save("add-block", "harness-log", "add-block.txt", out)
	if b, err = k.c.Kubectl("get", "endpointownership", eo.Name, "-o", "json"); err != nil {
		k.t.Fatal(err)
	}
	k.save("record-added", "api-snapshot", "record-added.json", b)
	if _, err := kind.Command(k.c.Root, "hack/kind/nft.sh", first, filepath.Join(k.dir, "record-added.json")); err != nil {
		k.t.Fatal(err)
	}
	kind.WaitFor(300*time.Second, func() bool { a.Waiter, _ = k.relay("voip-ns1", "relay-3"); return ready(a.Waiter.Pod) })
	a.Whole = w.Stop()
	if b, err = os.ReadFile(file); err != nil {
		k.t.Fatal(err)
	}
	k.save("watch-slices", "api-snapshot", "watches/slices.json", b)
	if a.Watched, err = kind.Objects[resourceapi.ResourceSlice](file); err != nil {
		k.t.Fatal(err)
	}
	var after resourceapi.ResourceSliceList
	if err := k.get(&after, "resourceslices"); err != nil {
		k.t.Fatal(err)
	}
	a.SlicesAfter = after.Items
	a.After, a.Endpoints[1] = k.running()
	k.snapshot("4-added")
	k.records = k.logs()
	a.Record = k.records[first]
	return []Observation{Add(judged(k, "added", a))}
}

// running returns relay-1 and relay-2 and the SHA-256 of the
// endpoint.json each reads, by name; a relay not found is left out.
func (k *caseRun) running() ([]Relay, map[string]string) {
	var relays []Relay
	sums := map[string]string{}
	for _, rl := range []struct{ ns, name string }{{"voip-ns1", "relay-1"}, {"voip-ns2", "relay-2"}} {
		r, ok := k.relay(rl.ns, rl.name)
		if !ok {
			continue
		}
		b, err := k.c.Exec(r.Pod.Spec.NodeName, "cat", path.Join(files.ClaimsDir, string(r.Claim.UID), files.EndpointName))
		if err != nil {
			continue
		}
		relays, sums[rl.name] = append(relays, r), fmt.Sprintf("%x", sha256.Sum256(b))
	}
	return relays, sums
}
