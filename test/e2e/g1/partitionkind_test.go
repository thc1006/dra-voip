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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	planner "github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// sharedIP is the public address that both nodes' new blocks have.
const sharedIP = "192.0.2.10"

// partitionRun is a cluster whose two records each have a plan for one more
// block, on the same ports of sharedIP.
type partitionRun struct {
	*testing.T
	c     *kind.Cluster
	bin   string // dra-voip-plan
	eos   []v1alpha1.EndpointOwnership
	next  []v1alpha1.BlockEntry
	plans []string
}

// TestAddressPartitions gives the same ports of one public address to the
// records of two nodes at the same time: one add-block succeeds, and only
// its node publishes the block. A block written past add-block is published
// only while node.addressPartitions is off, and the AddressPartitions stay.
func TestAddressPartitions(t *testing.T) {
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	p := &partitionRun{T: t, c: kind.NewCluster(t, root, t.TempDir(), images(t, root), *inventorySeed), bin: filepath.Join(t.TempDir(), "dra-voip-plan")}
	if out, err := kind.Command(root, "go", "build", "-o", p.bin, "./cmd/dra-voip-plan"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := p.c.Kubectl("apply", "-f", p.c.Manifests); err != nil {
		t.Fatal(err)
	}
	p.plan()
	first := make([]map[string]bool, 2)
	for i, eo := range p.eos {
		first[i] = map[string]bool{}
		for _, b := range eo.Spec.Blocks {
			first[i][b.Name] = false
		}
		p.published(i, first[i])
		// Each record's blocks get their ranges before the option is on.
		if out, err := p.addBlock(i, "present"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	p.option(true)
	for i := range p.eos {
		p.published(i, first[i])
	}

	var wg sync.WaitGroup
	outs, errs := make([]string, 2), make([]error, 2)
	for i := range p.eos {
		wg.Go(func() { outs[i], errs[i] = p.addBlock(i, "next") })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("two add-blocks of the same ports: %v and %v, want one error\n%s\n%s", errs[0], errs[1], outs[0], outs[1])
	}
	won := 0
	if errs[0] != nil {
		won = 1
	}
	lost := 1 - won
	if want := "of " + p.eos[won].Name; !strings.Contains(fmt.Sprint(errs[lost], outs[lost]), want) {
		t.Errorf("the refused add-block: %v %s, want the range %s", errs[lost], outs[lost], want)
	}
	both := maps.Clone(first[won])
	both[p.next[won].Name] = false
	p.published(won, both)
	p.published(lost, first[lost])

	patch, err := json.Marshal([]map[string]any{{"op": "add", "path": "/spec/blocks/-", "value": p.next[lost]}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.Kubectl("patch", "endpointownership", p.eos[lost].Name, "--type=json", "-p", string(patch)); err != nil {
		t.Fatal(err)
	}
	if _, ok := kind.WaitFor(60*time.Second, func() bool {
		out, err := p.c.Kubectl("get", "events", "--field-selector", "reason=BlockNotPublished", "-o", "jsonpath={.items[*].message}")
		return err == nil && strings.Contains(string(out), p.next[lost].Name)
	}); !ok {
		t.Error("no BlockNotPublished Event names the block without a range after 60 s")
	}
	p.published(lost, first[lost])

	all := maps.Clone(first[lost])
	all[p.next[lost].Name] = false
	p.option(false)
	p.published(lost, all)
	if out, err := p.c.Kubectl("get", "addresspartitions", "-o", "name"); err != nil || len(strings.Fields(string(out))) != 3 {
		t.Errorf("AddressPartitions with the option off: %q, %v; want those of two nodes' addresses and %s", out, err, sharedIP)
	}
	p.option(true)
	p.published(lost, first[lost])
	p.published(won, both)
}

// plan reads the records and writes two plans for each: its present blocks,
// and one more.
func (p *partitionRun) plan() {
	p.Helper()
	var l v1alpha1.EndpointOwnershipList
	if err := p.c.Get(&l, "endpointownerships"); err != nil || len(l.Items) != 2 {
		p.Fatalf("%d records, %v; want 2", len(l.Items), err)
	}
	p.eos = l.Items
	for i, eo := range p.eos {
		next, err := NextBlock(eo, l.Items)
		if err != nil {
			p.Fatal(err)
		}
		// Both on the ports of the first record's, in sets of their own.
		next.AdvertisedIP, next.KamailioSetID = sharedIP, next.KamailioSetID+int32(i)
		if i > 0 {
			next.MediaFirst, next.MediaLast = p.next[0].MediaFirst, p.next[0].MediaLast
		}
		if next, err = withDeviceName(eo, next); err != nil {
			p.Fatal(err)
		}
		p.next = append(p.next, next)
		dir := p.TempDir()
		p.plans = append(p.plans, dir)
		for name, blocks := range map[string][]v1alpha1.BlockEntry{"present": eo.Spec.Blocks, "next": append(slices.Clone(eo.Spec.Blocks), next)} {
			b, err := json.Marshal(planner.Output{APIVersion: "plan.dra.voip/v1alpha1", Kind: "Plan", Records: []planner.OutputRecord{{Name: eo.Name,
				NodeName: eo.Spec.Owners[0].NodeName, Realm: eo.Spec.Realm, LocalIP: eo.Spec.LocalIP, IPFamily: eo.Spec.IPFamily, Blocks: blocks}}})
			if err != nil {
				p.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name+".json"), b, 0o644); err != nil {
				p.Fatal(err)
			}
		}
	}
}

// addBlock runs add-block -address-partitions with record i's plan name.
func (p *partitionRun) addBlock(i int, name string) (string, error) {
	out, err := kind.Command(p.c.Root, p.bin, "add-block", "-plan", filepath.Join(p.plans[i], name+".json"), "-record", p.eos[i].Name,
		"-witness-source", "none", "-address-partitions", "-kubeconfig", filepath.Join(p.c.Dir, "kubeconfig"))
	return string(out), err
}

// option sets node.addressPartitions and waits for the new Pods.
func (p *partitionRun) option(on bool) {
	p.Helper()
	if out, err := p.c.Helm("upgrade", "dra-voip", "deployments/helm/dra-voip", "--reuse-values",
		"--set", fmt.Sprint("node.addressPartitions=", on), "--wait", "--timeout", "5m"); err != nil {
		p.Fatalf("%v: %s", err, out)
	}
}

// published waits until the node of record i publishes exactly the devices
// of want, each tainted or not as want says, and for 10 s more, two rounds
// of the node, that it still does.
func (p *partitionRun) published(i int, want map[string]bool) {
	p.Helper()
	node := p.eos[i].Spec.Owners[0].NodeName
	var got map[string]bool
	is := func() bool {
		var l resourceapi.ResourceSliceList
		if err := p.c.Get(&l, "resourceslices"); err != nil {
			p.Fatal(err)
		}
		got = devices(l.Items, node)
		return maps.Equal(got, want)
	}
	if _, ok := kind.WaitFor(90*time.Second, is); !ok {
		p.Fatalf("%s publishes %v after 90 s, want %v", node, got, want)
	}
	if _, changed := kind.WaitFor(10*time.Second, func() bool { return !is() }); changed {
		p.Fatalf("%s publishes %v, want it to stay at %v", node, got, want)
	}
}
