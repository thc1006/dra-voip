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
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const kubectlCP = "cp sudo -n kubectl --kubeconfig /etc/kubernetes/admin.conf "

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
// tainted block, and a tainted device of another driver.
const dravoipObjects = `{"items":[
{"kind":"EndpointOwnership","metadata":{"name":"eo-1"},"status":{"conflicts":[{"reason":"x"},{"reason":"y"}]}},
{"kind":"EndpointOwnership","metadata":{"name":"eo-2"},"status":{}},
{"kind":"BlockQuarantine","metadata":{"name":"bq-1"}},
{"kind":"ResourceSlice","metadata":{"name":"s-1"},"spec":{"driver":"dra.voip","devices":[{"name":"b1"},{"name":"b2","taints":[{"key":"dra.voip/state","value":"Starting"}]}]}},
{"kind":"ResourceSlice","metadata":{"name":"s-2"},"spec":{"driver":"gpu.example.com","devices":[{"name":"g1","taints":[{"key":"dra.voip/state"}]}]}}]}`

func TestSnapshotRecordsHealth(t *testing.T) {
	for _, c := range []struct {
		name, list string
		want       Health
	}{
		{"no dra.voip API", "", Health{Conflicts: map[string]int{}}},
		{"dra-voip installed", dravoipObjects, Health{Conflicts: map[string]int{"eo-1": 2, "eo-2": 0}, Quarantines: []string{"bq-1"}, Tainted: []string{"s-1/b2"}}},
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
