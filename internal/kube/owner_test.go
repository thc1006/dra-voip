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

package kube

import (
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestEpochOwned(t *testing.T) {
	const block = "ep-0123456789abcdef01234567"
	for _, c := range []struct {
		name string
		edit func(*v1alpha1.EndpointOwnership, *v1alpha1.RelayEpoch)
		want string
	}{
		{name: "owned"},
		{"first owner, not written yet", func(eo *v1alpha1.EndpointOwnership, _ *v1alpha1.RelayEpoch) {
			eo.Status = v1alpha1.EndpointOwnershipStatus{}
		}, ""},
		{"taken over", func(eo *v1alpha1.EndpointOwnership, re *v1alpha1.RelayEpoch) {
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{NodeName: "worker-b", Incarnation: 2})
			eo.Status.WriterIncarnation = 2
			re.Spec.Node, re.Spec.Incarnation = "worker-b", 2
		}, ""},
		{"not taken over yet", func(eo *v1alpha1.EndpointOwnership, re *v1alpha1.RelayEpoch) {
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{NodeName: "worker-b", Incarnation: 2})
			re.Spec.Node, re.Spec.Incarnation = "worker-b", 2
		}, "node worker-b has not taken over block " + block + " yet"},
		{"former owner", func(eo *v1alpha1.EndpointOwnership, _ *v1alpha1.RelayEpoch) {
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{NodeName: "worker-b", Incarnation: 2})
		}, "block " + block + " is owned by node worker-b at incarnation 2, not by worker-a at 1"},
		{"another node at the owner's incarnation", func(_ *v1alpha1.EndpointOwnership, re *v1alpha1.RelayEpoch) { re.Spec.Node = "worker-b" }, "block " + block + " is owned by node worker-a at incarnation 1, not by worker-b at 1"},
		{"new machine of the node's name", func(eo *v1alpha1.EndpointOwnership, _ *v1alpha1.RelayEpoch) {
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{NodeName: "worker-a", Incarnation: 2})
			eo.Status.WriterIncarnation = 2
		}, "block " + block + " is owned by node worker-a at incarnation 2, not by worker-a at 1"},
		{"another set", func(_ *v1alpha1.EndpointOwnership, re *v1alpha1.RelayEpoch) { re.Spec.SetID = 8 }, "block " + block + " has set 7, not 8"},
		{"another block", func(_ *v1alpha1.EndpointOwnership, re *v1alpha1.RelayEpoch) { re.Spec.Block = "ep-1" }, "no EndpointOwnership has block ep-1"},
		{"no owner", func(eo *v1alpha1.EndpointOwnership, _ *v1alpha1.RelayEpoch) { eo.Spec.Owners = nil }, "block " + block + " has no owner"},
	} {
		eo := v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{{Name: "ep-0", KamailioSetID: 6}, {Name: block, KamailioSetID: 7}},
			Owners: []v1alpha1.Owner{{NodeName: "worker-a", Incarnation: 1}}}, Status: v1alpha1.EndpointOwnershipStatus{WriterIncarnation: 1}}
		re := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: block, SetID: 7, Incarnation: 1}}
		if c.edit != nil {
			c.edit(&eo, &re)
		}
		got := ""
		if err := EpochOwned([]v1alpha1.EndpointOwnership{{}, eo}, &re); err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
