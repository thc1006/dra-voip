//go:build linux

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

package node

import (
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestOwnedLastOwner(t *testing.T) {
	ours := v1alpha1.Owner{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 1}
	other := v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2}
	mk := func(name string, owners ...v1alpha1.Owner) v1alpha1.EndpointOwnership {
		var eo v1alpha1.EndpointOwnership
		eo.Name, eo.Spec.Owners = name, owners
		return eo
	}
	for _, c := range []struct {
		name string
		eos  []v1alpha1.EndpointOwnership
		want string
	}{
		{"none", nil, ""},
		{"transferred away", []v1alpha1.EndpointOwnership{mk("a", ours, other)}, ""},
		{"ours after a transfer", []v1alpha1.EndpointOwnership{mk("a", ours, other), mk("b", other, ours)}, "b"},
		{"two", []v1alpha1.EndpointOwnership{mk("a", ours), mk("b", ours)}, "error"},
	} {
		got, err := owned(c.eos, "worker-a")
		name := "error"
		switch {
		case err == nil && got == nil:
			name = ""
		case err == nil:
			name = got.Name
		}
		if name != c.want {
			t.Errorf("%s: owned = %v, %v; want %q", c.name, got, err, c.want)
		}
	}
}
