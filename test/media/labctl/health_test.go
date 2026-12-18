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

package labctl

import (
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const kubectlCP = "cp sudo -n kubectl --kubeconfig /etc/kubernetes/admin.conf --request-timeout=1m "

// health gives cp's cluster the dra.voip API and the objects of list, a
// kubectl get -o json; an empty list is a cluster without that API.
func (h *snapHost) health(list string) {
	if list == "" {
		h.run[kubectlCP+"api-resources --api-group dra.voip -o name"] = ""
		h.run[kubectlCP+"get resourceslices -o json"] = `{"items":[]}`
		return
	}
	h.run[kubectlCP+"api-resources --api-group dra.voip -o name"] = "blockquarantines.dra.voip\nendpointownerships.dra.voip\nholderreleases.dra.voip\nrelayepochs.dra.voip\n"
	h.run[kubectlCP+"get resourceslices,blockquarantines.dra.voip,endpointownerships.dra.voip -o json"] = list
}

// dravoipObjects has one of each object Health reads, a conflict and a
// Starting block, and a tainted device of another driver.
const dravoipObjects = `{"items":[
{"kind":"EndpointOwnership","metadata":{"name":"eo-1"},"status":{"conflicts":[{"reason":"x"},{"reason":"y"}]}},
{"kind":"EndpointOwnership","metadata":{"name":"eo-2"},"status":{}},
{"kind":"BlockQuarantine","metadata":{"name":"bq-1"}},
{"kind":"ResourceSlice","metadata":{"name":"s-1"},"spec":{"driver":"dra.voip","nodeName":"worker-a","devices":[{"name":"b1"},{"name":"b2","taints":[{"key":"dra.voip/state","value":"Starting"}]}]}},
{"kind":"ResourceSlice","metadata":{"name":"s-2"},"spec":{"driver":"gpu.example.com","nodeName":"worker-a","devices":[{"name":"g1","taints":[{"key":"dra.voip/state"}]}]}}]}`

func TestSnapshotRecordsHealth(t *testing.T) {
	for _, c := range []struct {
		name, list string
		want       Health
	}{
		{"no dra.voip API", "", Health{Conflicts: map[string]int{}, Devices: map[string]string{}}},
		{"dra-voip installed", dravoipObjects, Health{Conflicts: map[string]int{"eo-1": 2, "eo-2": 0}, Quarantines: []string{"bq-1"},
			Devices: map[string]string{"worker-a/b1": "Available", "worker-a/b2": "Starting"}}},
	} {
		h, e := runningLab(t)
		h.health(c.list)
		if err := Snapshot(t.Context(), e, testBuild, lab.SnapshotName); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := progress(t, e, OpCreate).Health; got == nil || !reflect.DeepEqual(*got, c.want) {
			t.Errorf("%s: health %+v, want %+v", c.name, got, c.want)
		}
	}
}

// healthyObjects is what TestRevertChecksHealth records with the snapshot.
const healthyObjects = `{"items":[
{"kind":"EndpointOwnership","metadata":{"name":"eo-1"},"status":{"conflicts":[{},{}]}},
{"kind":"BlockQuarantine","metadata":{"name":"bq-1"}},
{"kind":"ResourceSlice","metadata":{"name":"s-1"},"spec":{"driver":"dra.voip","nodeName":"worker-a","devices":[{"name":"b1"}]}}]}`

func TestRevertChecksHealth(t *testing.T) {
	recorded := &Health{Conflicts: map[string]int{"eo-1": 2}, Quarantines: []string{"bq-1"}, Devices: map[string]string{"worker-a/b1": "Available"}}
	for _, c := range []struct {
		name     string
		recorded *Health
		list     string
		want     string
	}{
		{"as at the snapshot", recorded, healthyObjects, ""},
		{"a new conflict", recorded, strings.Replace(healthyObjects, "[{},{}]", "[{},{},{}]", 1), "EndpointOwnership conflicts map[eo-1:3]"},
		{"a new BlockQuarantine", recorded, strings.Replace(healthyObjects, `"bq-1"}},`, `"bq-1"}},{"kind":"BlockQuarantine","metadata":{"name":"bq-2"}},`, 1), "BlockQuarantine bq-2 is new"},
		{"a block not Available", recorded, strings.Replace(healthyObjects, `{"name":"b1"}`, `{"name":"b1","taints":[{"key":"dra.voip/state","value":"Cooling"}]}`, 1), "blocks not Available: worker-a/b1 Cooling"},
		{"no devices", recorded, strings.Replace(healthyObjects, `[{"name":"b1"}]`, `[]`, 1), "dra.voip devices map[], at the snapshot map[worker-a/b1:Available]"},
		{"no record", nil, healthyObjects, "EndpointOwnership conflicts map[eo-1:2], at the snapshot map[]"},
	} {
		h, e := baseLab(t)
		p := progress(t, e, OpCreate)
		p.Health = c.recorded
		if err := writeProgress(e.StateDir, p); err != nil {
			t.Fatal(err)
		}
		h.health(c.list)
		err := Revert(t.Context(), e, testBuild, lab.SnapshotName)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err %v, want %q", c.name, err, c.want)
		}
		if n, _ := ReadNeedsRevert(e.StateDir, testBuild); (n == nil) != (c.want == "") {
			t.Errorf("%s: needs-revert %+v after err %v", c.name, n, err)
		}
	}
}
