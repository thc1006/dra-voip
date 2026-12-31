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

package soak

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// leaks checks that nothing of a relay is left once every relay has ended:
// a claim, a Pod, a process, a socket on a block's ports, a file of a
// claim, or a block that is neither free nor taken out of service.
func leaks(dir string, f *findings) {
	var claims resourceapi.ResourceClaimList
	var pods corev1.PodList
	var eos v1alpha1.EndpointOwnershipList
	var qs v1alpha1.BlockQuarantineList
	if readList(dir, "end/claims.json", &claims, f) {
		for _, c := range claims.Items {
			f.failf("claim %s/%s is left", c.Namespace, c.Name)
		}
	}
	if readList(dir, "end/pods.json", &pods, f) {
		for _, p := range pods.Items {
			f.failf("Pod %s/%s is left", p.Namespace, p.Name)
		}
	}
	known := readList(dir, "end/endpointownerships.json", &eos, f) && readList(dir, "blockquarantines.json", &qs, f)
	records := nodeRecords(dir, f)
	seen := map[string]bool{}
	for _, eo := range eos.Items {
		if n := len(eo.Spec.Owners); n > 0 {
			node := eo.Spec.Owners[n-1].NodeName
			seen[node] = true
			nodeLeaks(dir, node, eo.Spec.Blocks, f)
			if known && !records[node].cut {
				stuckBlocks(node, eo.Spec.Blocks, records[node].events, qs.Items, f)
			}
		}
	}
	epochs, err := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "epochs-watch.json"))
	if err != nil || len(seen) == 0 {
		f.voidf("%d nodes with an EndpointOwnership at the end, and the watch of the RelayEpochs: %v", len(seen), err)
	}
	for _, re := range epochs {
		if !seen[re.Spec.Node] {
			seen[re.Spec.Node] = true
			f.voidf("%s had a relay, but no EndpointOwnership at the end", re.Spec.Node)
		}
	}
}

// nodeLeaks checks the end/WHAT-NODE.txt files: processes and claim files,
// one a line, and sockets as ss -H -a -n -u -t prints them.
func nodeLeaks(dir, node string, blocks []v1alpha1.BlockEntry, f *findings) {
	read := func(what string) []string {
		b, err := os.ReadFile(filepath.Join(dir, "end", what+"-"+node+".txt"))
		if err != nil {
			f.voidf("%v", err)
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	for _, what := range []string{"processes", "files"} {
		for _, l := range read(what) {
			if l != "" {
				f.failf("%s has %q left of its relays' %s", node, l, what)
			}
		}
	}
	sockets := read("sockets")
	if sockets[0] == "" {
		f.voidf("no socket of %s was read, not even its own", node)
	}
	for _, l := range sockets {
		col := strings.Fields(l)
		if len(col) < 5 {
			continue
		}
		port, _ := strconv.ParseInt(col[4][strings.LastIndexByte(col[4], ':')+1:], 10, 64)
		for _, b := range blocks {
			if port >= b.MediaFirst && port <= b.MediaLast || port == int64(b.GateIngress.Port) || port == int64(b.RelayBackend.Port) {
				f.failf("%s has a socket left on block %s: %s", node, b.Name, l)
			}
		}
	}
}

// stuckBlocks checks that record left each of blocks Available, Retired
// or Quarantined with a BlockQuarantine. A block that never changed is
// Available if its device was published with no taint.
func stuckBlocks(node string, blocks []v1alpha1.BlockEntry, record []events.Event, qs []v1alpha1.BlockQuarantine, f *findings) {
	state := map[string]string{}
	for _, e := range record {
		var d blockEvent
		var published struct {
			Devices map[string]string `json:"devices"` // the taint by block
		}
		switch {
		case e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil:
			state[d.Block] = d.To
		case e.Kind == "publish-resources" && json.Unmarshal(e.Data, &published) == nil:
			for b, taint := range published.Devices {
				if state[b] == "" && taint == "" {
					state[b] = "Available"
				}
			}
		}
	}
	for _, b := range blocks {
		held := slices.ContainsFunc(qs, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Node == node && q.Spec.Block == b.Name })
		switch s := state[b.Name]; {
		case s == "Available" || s == "Retired" || s == "Quarantined" && held:
		case s == "":
			f.voidf("the record of %s has no state of block %s", node, b.Name)
		default:
			f.failf("block %s of %s is %s after the last relay ended", b.Name, node, s)
		}
	}
}

// readList reads dir's file name into v, or voids f.
func readList(dir, name string, v any, f *findings) bool {
	err := g2.ReadJSON(dir, name, v)
	if err != nil {
		f.voidf("%v", err)
	}
	return err == nil
}
