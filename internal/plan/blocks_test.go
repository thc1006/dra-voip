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

package plan

import (
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const recA, recB = "lab.10.77.0.11", "lab.10.77.0.12"

// labCluster returns base-lab's plan and a cluster in which recA and recB
// are enrolled on worker-a and worker-b, without blocks.
func labCluster(t *testing.T) (*Output, *fakeClient) {
	t.Helper()
	out, err := planLab(t, func(_, _ map[string]any) {})
	if err != nil {
		t.Fatal(err)
	}
	f := newFake()
	for _, r := range out.Records {
		f.put(&Record{Name: r.Name, Realm: r.Realm, LocalIP: r.LocalIP, IPFamily: "IPv4",
			Owners: []Owner{{MachineUUID: uuidA, NodeName: r.NodeName, Incarnation: 1, Reason: "enroll"}}})
	}
	return out, f
}

func TestAddBlockAppends(t *testing.T) {
	out, f := labCluster(t)
	f.meddle = func(f *fakeClient) {
		f.put(f.records[recA]) // another writer, as a node writing status
		f.meddle = nil
	}
	added, err := AddBlock(t.Context(), f, out, recA)
	if err != nil {
		t.Fatal(err)
	}
	if want := out.Records[0].Blocks; !reflect.DeepEqual(added, want) || !reflect.DeepEqual(f.records[recA].Blocks, want) {
		t.Errorf("added %d blocks, the record has %d; want the plan's %d", len(added), len(f.records[recA].Blocks), len(want))
	}
	if f.updates != 2 {
		t.Errorf("%d updates, want 2: one refused for the conflict, one written", f.updates)
	}
	if added, err := AddBlock(t.Context(), f, out, recA); added != nil || err != nil || f.updates != 2 {
		t.Errorf("run again: added %v, %v, %d updates; want nothing written", added, err, f.updates)
	}
}

func TestAddBlockRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(out *Output, f *fakeClient)
		want string
	}{
		"collision": {func(out *Output, f *fakeClient) {
			// recB moved to worker-a: its backend shares 127.0.0.1:26001.
			b := f.records[recB]
			b.Owners[0].NodeName, b.Blocks = "worker-a", out.Records[1].Blocks[:1]
		}, "bindTuple: relayBackend: " + labA1},
		"unplanned block": {func(_ *Output, f *fakeClient) {
			f.records[recA].Blocks = []v1alpha1.BlockEntry{{Name: "ep-0"}}
		}, "its 1 blocks are not the first of the 4"},
		"other node": {func(_ *Output, f *fakeClient) { f.records[recA].Owners[0].NodeName = "worker-b" }, "not on node worker-a"},
		"no record":  {func(out *Output, _ *fakeClient) { out.Records[0].Name = "lab.10.77.0.99" }, "the plan has no record " + recA},
	} {
		out, f := labCluster(t)
		tc.edit(out, f)
		added, err := AddBlock(t.Context(), f, out, recA)
		if err == nil || !strings.Contains(err.Error(), tc.want) || added != nil || f.updates != 0 {
			t.Errorf("%s: added %d, %d updates, %v; want nothing written and an error with %q", name, len(added), f.updates, err, tc.want)
		}
	}
}
