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

package v1alpha1

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

// required lists the fields the schema requires, as <Go type>.<json name>.
var required = []string{
	"EndpointOwnership.spec",
	"EndpointOwnershipSpec.realm", "EndpointOwnershipSpec.localIP",
	"EndpointOwnershipSpec.ipFamily", "EndpointOwnershipSpec.blocks",
	"EndpointOwnershipSpec.owners",
	"BlockEntry.name", "BlockEntry.advertisedIP", "BlockEntry.mediaFirst",
	"BlockEntry.mediaLast", "BlockEntry.gateIngress", "BlockEntry.relayBackend",
	"BlockEntry.kamailioSetID", "BlockEntry.authority",
	"ListenerSpec.transport", "ListenerSpec.bindIP", "ListenerSpec.port",
	"Owner.machineUUID", "Owner.nodeName", "Owner.incarnation", "Owner.reason", "Owner.at",
	"WitnessRequest.nonce",
	"Witness.nonce", "Witness.source", "Witness.readTime", "Witness.unattributed",
	"WitnessCount.setID", "WitnessCount.claimUID", "WitnessCount.epoch", "WitnessCount.dialogs",
	"RetiredBlock.name", "RetiredBlock.clean",
	"Conflict.nodeName", "Conflict.machineUUID", "Conflict.bootNonce",
	"Conflict.reason", "Conflict.at",
}

var camel = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)

// jsonFields calls f for every field of t and of the struct types under it,
// except the embedded object and list metadata.
func jsonFields(t reflect.Type, f func(owner string, sf reflect.StructField)) {
	for sf := range t.Fields() {
		if sf.Name == "TypeMeta" || sf.Name == "ObjectMeta" || sf.Name == "ListMeta" {
			continue
		}
		f(t.Name(), sf)
		ft := sf.Type
		for ft.Kind() == reflect.Slice || ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct {
			jsonFields(ft, f)
		}
	}
}

func TestTypesJSONTags(t *testing.T) {
	seen := map[string]bool{}
	jsonFields(reflect.TypeFor[EndpointOwnership](), func(owner string, sf reflect.StructField) {
		name, opts, _ := strings.Cut(sf.Tag.Get("json"), ",")
		key := owner + "." + name
		seen[key] = true
		if !camel.MatchString(name) {
			t.Errorf("%s.%s: json name %q is not lower camel case", owner, sf.Name, name)
		}
		omit := slices.ContainsFunc(strings.Split(opts, ","), func(o string) bool {
			return o == "omitempty" || o == "omitzero"
		})
		if req := slices.Contains(required, key); req == omit {
			t.Errorf("%s: required %v but omitted when empty %v", key, req, omit)
		}
	})
	for _, k := range required {
		if !seen[k] {
			t.Errorf("required field %s does not exist", k)
		}
	}
}

func TestDeepCopyIndependent(t *testing.T) {
	var _ runtime.Object = &EndpointOwnership{}
	var _ runtime.Object = &EndpointOwnershipList{}
	eo := &EndpointOwnership{
		Spec: EndpointOwnershipSpec{
			Blocks: []BlockEntry{{Name: "ep-0cb72c033ccec166614dd336"}},
			Owners: []Owner{{MachineUUID: "a", RetiredClaimUIDs: []string{"uid-1"}}},
		},
		Status: EndpointOwnershipStatus{
			Witness:   Witness{Counts: []WitnessCount{{SetID: 1}}},
			Conflicts: []Conflict{{NodeName: "worker"}},
		},
	}
	c := eo.DeepCopy()
	c.Spec.Owners[0].RetiredClaimUIDs[0] = "uid-2"
	c.Spec.Blocks[0].Name = "changed"
	c.Status.Witness.Counts[0].SetID = 2
	c.Status.Conflicts[0].NodeName = "other"
	if got := eo.Spec.Owners[0].RetiredClaimUIDs[0]; got != "uid-1" {
		t.Errorf("original retiredClaimUIDs[0] = %q after changing the copy", got)
	}
	if eo.Spec.Blocks[0].Name != "ep-0cb72c033ccec166614dd336" ||
		eo.Status.Witness.Counts[0].SetID != 1 || eo.Status.Conflicts[0].NodeName != "worker" {
		t.Errorf("original changed with the copy: %+v", eo)
	}
}
